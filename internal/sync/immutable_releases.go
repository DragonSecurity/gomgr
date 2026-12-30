package sync

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

const (
	scopeRepoImmutableReleases = "repo-immutable-releases"
	settingImmutableReleases   = "immutable_releases"
)

// immutableReleasesFetcher reads whether a repository's releases are immutable.
//
// Not a settingField: GitHub keeps this one behind an endpoint of its own,
// neither reported by the repository nor accepted in an edit of it.
type immutableReleasesFetcher func(ctx context.Context, org, repo string) (*github.RepoImmutableReleasesStatus, error)

func newImmutableReleasesFetcher(p provider.Provider) immutableReleasesFetcher {
	return func(ctx context.Context, org, repo string) (*github.RepoImmutableReleasesStatus, error) {
		c, err := requireGitHub(p, featureImmutableReleases)
		if err != nil {
			return nil, err
		}
		status, resp, err := c.REST.Repositories.AreImmutableReleasesEnabled(ctx, org, repo)
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			// Documented as the answer for a repository that has it off.
			return &github.RepoImmutableReleasesStatus{Enabled: new(false)}, nil
		}
		if err != nil {
			return nil, fmt.Errorf("read immutable releases of %s/%s: %w", org, repo, err)
		}
		return status, nil
	}
}

// planImmutableReleases emits a change for each managed repository whose
// immutable releases setting differs from the one declared. A repository that
// declares none costs no request.
func planImmutableReleases(ctx context.Context, fetch immutableReleasesFetcher, cfg *config.Root, bySettings map[string]repoSettings, existingRepos map[string]*provider.Repo) ([]util.Change, []string, error) {
	unarchiving := unarchivingThisRun(bySettings)
	var out []util.Change
	var warnings []string

	for _, key := range sortedKeys(bySettings) {
		want := bySettings[key].settings.MergedWith(cfg.Org.RepoDefaults).ImmutableReleases
		if want == nil {
			continue
		}
		listed, ok := existingRepos[key]
		if !ok {
			continue // created this run, and picked up by the next
		}
		if listed.Archived && !unarchiving[key] {
			continue // planRepoSettings has already warned about it
		}
		repo := listed.Name
		status, err := fetch(ctx, cfg.App.Org, repo)
		if err != nil {
			return nil, nil, err
		}
		have, reported := known(status.Enabled)
		switch {
		case !reported:
			warnings = append(warnings, fmt.Sprintf(
				"GitHub did not report %s for %s; leaving it alone", settingImmutableReleases, repo))
			continue
		case have == *want:
			continue
		case status.GetEnforcedByOwner():
			warnings = append(warnings, fmt.Sprintf(
				"%s declares %s: %v, but the organization enforces it; leaving it alone", repo, settingImmutableReleases, *want))
			continue
		}
		out = append(out, util.Change{
			Scope:  scopeRepoImmutableReleases,
			Target: fmt.Sprintf("%s (%s: %v)", repo, settingImmutableReleases, *want),
			Action: util.ActionEnsure,
			Details: map[string]any{
				"org":                    cfg.App.Org,
				"repo":                   repo,
				settingImmutableReleases: *want,
			},
		})
	}
	return out, warnings, nil
}

func applyImmutableReleasesEnsure(ctx context.Context, p provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	want, ok := d[settingImmutableReleases].(bool)
	if !ok {
		return fmt.Errorf("setting %s for %s/%s must be a bool, got %T", settingImmutableReleases, org, repo, d[settingImmutableReleases])
	}

	c, err := requireGitHub(p, featureImmutableReleases)
	if err != nil {
		return err
	}
	set := c.REST.Repositories.DisableImmutableReleases
	if want {
		set = c.REST.Repositories.EnableImmutableReleases
	}
	if _, err := set(ctx, org, repo); err != nil {
		return fmt.Errorf("set %s to %v on %s/%s: %w", settingImmutableReleases, want, org, repo, err)
	}

	// Neither call says what the setting is now, so ask.
	status, err := newImmutableReleasesFetcher(c)(ctx, org, repo)
	if err != nil {
		return err
	}
	if have, reported := known(status.Enabled); reported && have != want {
		return fmt.Errorf("%s/%s: GitHub accepted the request but %s is still %v, so the change did not take effect",
			org, repo, settingImmutableReleases, have)
	}
	return nil
}

// known reads an optional flag. The second result is false when GitHub did not
// report it at all, which is not the same as reporting it off.
func known(ptr *bool) (bool, bool) {
	if ptr == nil {
		return false, false
	}
	return *ptr, true
}
