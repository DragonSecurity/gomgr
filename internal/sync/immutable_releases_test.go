package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

// immutableServer stands in for GitHub's endpoint. The value is what it
// reports per repository; "404" is how it is documented to answer for off.
func immutableServer(t *testing.T, state map[string]string, ignoreWrites bool) (*httptest.Server, *[]string) {
	t.Helper()
	var asked []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		repo := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/myorg/"), "/immutable-releases")
		asked = append(asked, r.Method+" "+repo)
		switch r.Method {
		case http.MethodPut, http.MethodDelete:
			if !ignoreWrites {
				state[repo] = map[string]string{http.MethodPut: "on", http.MethodDelete: "off"}[r.Method]
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			switch state[repo] {
			case "404":
				http.NotFound(w, r)
			case "403":
				http.Error(w, "{}", http.StatusForbidden)
			case "silent":
				_, _ = w.Write([]byte("{}"))
			default:
				_ = json.NewEncoder(w).Encode(map[string]bool{
					"enabled": state[repo] != "off", "enforced_by_owner": state[repo] == "enforced",
				})
			}
		}
	}))
	t.Cleanup(server.Close)
	return server, &asked
}

func declares(v *bool) repoSettings {
	return repoSettings{settings: config.RepoSettingsConfig{ImmutableReleases: v}}
}

func TestPlanImmutableReleases(t *testing.T) {
	state := map[string]string{
		"off": "off", "missing": "404", "on": "on", "unwanted": "on", "enforced": "enforced", "silent": "silent", "unmentioned": "off", "frozen": "off",
	}
	server, asked := immutableServer(t, state, false)
	c := newTestClient(t, server)
	bySettings := map[string]repoSettings{
		"off": declares(ptrTo(true)), "missing": declares(ptrTo(true)), "on": declares(ptrTo(true)),
		"unwanted": declares(ptrTo(false)), "enforced": declares(ptrTo(false)), "silent": declares(ptrTo(true)),
		"unmentioned": {}, "frozen": declares(ptrTo(true)), "brand-new": declares(ptrTo(true)),
	}
	existing := map[string]*provider.Repo{}
	for name := range state {
		existing[name] = &provider.Repo{Name: name, Archived: name == "frozen"}
	}

	changes, warnings, err := planImmutableReleases(context.Background(), newImmutableReleasesFetcher(c), cfgWithDefaults(config.RepoSettingsConfig{}), bySettings, existing)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, ch := range changes {
		got = append(got, ch.Target)
	}
	if want := []string{"missing (immutable_releases: true)", "off (immutable_releases: true)", "unwanted (immutable_releases: false)"}; !slices.Equal(got, want) {
		t.Errorf("planned %v, want %v", got, want)
	}
	if len(warnings) != 2 || !strings.Contains(warnings[0], "organization enforces") || !strings.Contains(warnings[1], "did not report") {
		t.Errorf("warnings = %v", warnings)
	}
	for _, unasked := range []string{"GET unmentioned", "GET frozen", "GET brand-new"} {
		if slices.Contains(*asked, unasked) {
			t.Errorf("made a request it had no use for: %s", unasked)
		}
	}

	// Applying the plan settles it.
	for _, ch := range changes {
		h, ok := defaultRegistry.Lookup(ch.Scope, ch.Action)
		if !ok {
			t.Fatalf("no handler for %s", ch.Scope)
		}
		if err := h.Apply(context.Background(), c, ch); err != nil {
			t.Fatal(err)
		}
	}
	changes, _, err = planImmutableReleases(context.Background(), newImmutableReleasesFetcher(c), cfgWithDefaults(config.RepoSettingsConfig{}), bySettings, existing)
	if err != nil || len(changes) != 0 {
		t.Errorf("second run planned %+v, err %v", changes, err)
	}
}

func TestImmutableReleasesOrgDefaultAndOverride(t *testing.T) {
	server, _ := immutableServer(t, map[string]string{"plain": "off", "exempt": "off"}, false)
	existing := map[string]*provider.Repo{"plain": {Name: "plain"}, "exempt": {Name: "exempt"}}
	changes, _, err := planImmutableReleases(context.Background(), newImmutableReleasesFetcher(newTestClient(t, server)),
		cfgWithDefaults(config.RepoSettingsConfig{ImmutableReleases: ptrTo(true)}),
		map[string]repoSettings{"plain": {}, "exempt": declares(ptrTo(false))}, existing)
	if err != nil || len(changes) != 1 || !strings.HasPrefix(changes[0].Target, "plain ") {
		t.Errorf("planned %+v, err %v", changes, err)
	}
}

func TestImmutableReleasesFailuresAreReported(t *testing.T) {
	server, _ := immutableServer(t, map[string]string{"denied": "403", "stuck": "off"}, true)
	c := newTestClient(t, server)
	_, _, err := planImmutableReleases(context.Background(), newImmutableReleasesFetcher(c), cfgWithDefaults(config.RepoSettingsConfig{}),
		map[string]repoSettings{"denied": declares(ptrTo(true))}, map[string]*provider.Repo{"denied": {Name: "denied"}})
	if err == nil {
		t.Error("a setting that cannot be read must not look settled")
	}
	err = applyImmutableReleasesEnsure(context.Background(), c, util.Change{Details: map[string]any{"org": "myorg", "repo": "stuck", settingImmutableReleases: true}})
	if err == nil || !strings.Contains(err.Error(), "did not take effect") {
		t.Errorf("err = %v", err)
	}
}

// Two teams naming one repository have to agree on this setting too.
func TestImmutableReleasesConflictBetweenTeams(t *testing.T) {
	conflicted := false
	_, err := mergeRepoSettingsConfig(config.RepoSettingsConfig{ImmutableReleases: ptrTo(true)}, config.RepoSettingsConfig{ImmutableReleases: ptrTo(false)},
		func(string, any, any) error { conflicted = true; return http.ErrAbortHandler })
	if err == nil || !conflicted {
		t.Error("the disagreement was not reported")
	}
}

// A tag can be moved to a descendant commit without forcing, so the preset has
// to restrict updates, and GitHub's copy of it has to compare equal.
func TestTagProtectionStopsATagMovingForward(t *testing.T) {
	tags, err := config.RulesetConfig{Name: "tags", Preset: config.PresetTagProtection}.Resolve()
	if err != nil {
		t.Fatal(err)
	}
	if tags.Rules.Update == nil {
		t.Fatal("tag-protection does not restrict updates")
	}
	live, err := buildRuleset(context.Background(), tags, true, "", testLookup())
	if err != nil {
		t.Fatal(err)
	}
	args := rulesetScopeArgs{scope: scopeOrgRuleset, org: "myorg", orgLevel: true}
	changes, _, err := planRulesetSet(context.Background(), args, []config.RulesetConfig{tags}, []*github.RepositoryRuleset{roundTripThroughAPI(t, live, nil)}, testLookup())
	if err != nil || len(changes) != 0 {
		t.Errorf("an unchanged ruleset planned %+v, err %v", changes, err)
	}
}
