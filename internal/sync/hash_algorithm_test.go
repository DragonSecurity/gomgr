package sync

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/go-github/v91/github"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/util"
)

func TestApplyRepoEnsure_HashAlgorithm(t *testing.T) {
	for _, hash := range []string{"", config.HashSHA256} {
		t.Run("hash="+hash, func(t *testing.T) {
			var gotBody map[string]any
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPost && r.URL.Path == "/orgs/myorg/repos" {
					_ = json.NewDecoder(r.Body).Decode(&gotBody)
					w.WriteHeader(http.StatusCreated)
					_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "name": "api"})
					return
				}
				http.NotFound(w, r)
			}))
			defer server.Close()

			d := map[string]any{"org": "myorg", "name": "api", "visibility": "internal"}
			if hash != "" {
				d["hash_algorithm"] = hash
			}
			ch := util.Change{Scope: scopeRepo, Target: "api", Action: util.ActionEnsure, Details: d}
			if err := applyRepoEnsure(context.Background(), newTestClient(t, server), ch); err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			got, sent := gotBody["hash_algorithm"]
			if hash == "" && sent {
				t.Errorf("no algorithm configured, but hash_algorithm=%v was sent", got)
			}
			if hash != "" && got != hash {
				t.Errorf("hash_algorithm = %v, want %s", got, hash)
			}
			// The hand-built request must carry everything the go-github call did.
			for k, want := range map[string]any{
				"name": "api", "visibility": "internal", "private": false,
				"allow_auto_merge": true, "allow_merge_commit": false, "delete_branch_on_merge": true,
			} {
				if gotBody[k] != want {
					t.Errorf("%s = %v, want %v", k, gotBody[k], want)
				}
			}
		})
	}
}

func TestPlanRepoCreation_HashAlgorithm(t *testing.T) {
	tests := []struct {
		name     string
		dflt     string
		settings repoSettings
		want     string
	}{
		{"nothing stated", "", repoSettings{}, ""},
		{"default applies", config.HashSHA256, repoSettings{}, config.HashSHA256},
		{"entry overrides default", config.HashSHA256, repoSettings{hashAlgorithm: config.HashSHA1}, config.HashSHA1},
		{"entry without default", "", repoSettings{hashAlgorithm: config.HashSHA256}, config.HashSHA256},
		{"template ignores default", config.HashSHA256, repoSettings{from: "tmpl"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Root{}
			cfg.App.CreateRepo = true
			cfg.App.DefaultHashAlgorithm = tt.dflt
			p := &repoPlanner{cfg: cfg, org: "myorg", exists: map[string]bool{}}

			ch, ok := p.planRepoCreation("api", "api", tt.settings)
			if !ok {
				t.Fatal("expected a repo:ensure")
			}
			got, _ := ch.Details.(map[string]any)["hash_algorithm"].(string)
			if got != tt.want {
				t.Errorf("hash_algorithm = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestWarnHashAlgorithmMismatch(t *testing.T) {
	existing := map[string]*github.Repository{
		"match":    {Name: new("match")},
		"mismatch": {Name: new("mismatch")},
		"broken":   {Name: new("broken")},
		"silent":   {Name: new("silent")},
	}
	settings := map[string]repoSettings{
		"match":    {hashAlgorithm: config.HashSHA256},
		"mismatch": {hashAlgorithm: config.HashSHA256},
		"broken":   {hashAlgorithm: config.HashSHA1},
		"silent":   {},                                 // only the default would apply: never checked
		"new-repo": {hashAlgorithm: config.HashSHA256}, // created this run: nothing to read
	}
	var fetched []string
	fetch := func(_ context.Context, owner, repo string) (string, error) {
		if owner != "myorg" {
			t.Errorf("owner = %q, want myorg", owner)
		}
		fetched = append(fetched, repo)
		switch repo {
		case "match":
			return config.HashSHA256, nil
		case "mismatch":
			return config.HashSHA1, nil
		}
		return "", errors.New("boom")
	}

	warnings := warnHashAlgorithmMismatch(context.Background(), fetch, "myorg", settings, existing)

	if strings.Join(fetched, ",") != "broken,match,mismatch" {
		t.Errorf("fetched %v; only existing repos with an explicit hash_algorithm should be read, in order", fetched)
	}
	if len(warnings) != 2 {
		t.Fatalf("want 2 warnings, got %d: %v", len(warnings), warnings)
	}
	if !strings.Contains(warnings[0], "could not read") || !strings.Contains(warnings[0], "broken") {
		t.Errorf("first warning should report the failed read: %s", warnings[0])
	}
	if !strings.Contains(warnings[1], "mismatch is sha1") || !strings.Contains(warnings[1], "cannot change") {
		t.Errorf("second warning should report the mismatch: %s", warnings[1])
	}
}

func TestMergeRepoDefinition_HashAlgorithmConflict(t *testing.T) {
	_, err := mergeRepoDefinition(repoSettings{hashAlgorithm: config.HashSHA1},
		repoSettings{hashAlgorithm: config.HashSHA256}, "api", "a", "b")
	if err == nil || !strings.Contains(err.Error(), "hash_algorithm") {
		t.Fatalf("two teams disagreeing on hash_algorithm must be refused, got %v", err)
	}
	got, err := mergeRepoDefinition(repoSettings{}, repoSettings{hashAlgorithm: config.HashSHA256}, "api", "a", "b")
	if err != nil || got.hashAlgorithm != config.HashSHA256 {
		t.Fatalf("one team stating it should carry: %+v %v", got, err)
	}
}
