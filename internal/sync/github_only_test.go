package sync

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

// otherForge answers like GitHub but is not the GitHub client, which is all
// that a second provider looks like from here.
type otherForge struct{ provider.Provider }

func TestGitHubOnlyFeaturesAreRefusedElsewhere(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode([]any{})
	}))
	defer server.Close()
	forge := otherForge{newTestClient(t, server)}
	ruleset := []config.RulesetConfig{{Name: "protect", Preset: config.PresetBranchProtection}}

	tests := []struct {
		name   string
		change func(*config.Root)
		want   string
	}{
		{"neither feature used", func(*config.Root) {}, ""},
		{"organization ruleset", func(c *config.Root) { c.Org.Rulesets = ruleset }, featureRulesets},
		{"custom role", func(c *config.Root) {
			c.Org.CustomRoles = []config.CustomRoleConfig{{Name: "runner-admin", BaseRole: "write"}}
		}, featureCustomRoles},
		{"repository ruleset", func(c *config.Root) {
			c.Team[0].Repositories = map[string]any{"api": map[string]any{
				"permission": "push",
				"rulesets":   []any{map[string]any{"name": "protect", "preset": config.PresetBranchProtection}},
			}}
		}, featureRulesets},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &config.Root{
				App:  config.AppConfig{Org: "myorg"},
				Team: []config.TeamConfig{{Name: "Core", Slug: "core", Repositories: map[string]any{"api": "push"}}},
			}
			tt.change(cfg)
			_, err := BuildPlan(context.Background(), forge, cfg)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("a configuration without them should plan on any provider: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want+" are only supported on GitHub") {
				t.Fatalf("err = %v, want it to name %s", err, tt.want)
			}
		})
	}
}

// Read only for a repository that exists and declares it, so a plan against an
// empty organization does not reach it.
func TestImmutableReleasesAreRefusedElsewhere(t *testing.T) {
	want := featureImmutableReleases + " are only supported on GitHub"

	_, err := newImmutableReleasesFetcher(otherForge{})(context.Background(), "myorg", "api")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("read: err = %v, want %q", err, want)
	}

	err = applyImmutableReleasesEnsure(context.Background(), otherForge{}, util.Change{
		Details: map[string]any{"org": "myorg", "repo": "api", settingImmutableReleases: true},
	})
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("apply: err = %v, want %q", err, want)
	}
}
