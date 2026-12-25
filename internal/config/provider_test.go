package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func forgejoRoot(teams ...TeamConfig) *Root {
	r := teamsRoot(teams...)
	r.App.Provider = ProviderForgejo
	return r
}

func TestValidateMixedPermissions(t *testing.T) {
	mixed := TeamConfig{Name: "Core", Repositories: map[string]any{
		"api": "push", "web": map[string]any{"permission": "admin"}, "docs": "write",
	}}

	t.Run("allowed on GitHub", func(t *testing.T) {
		for _, name := range []string{"", ProviderGitHub} {
			r := teamsRoot(mixed)
			r.App.Provider = name
			if err := r.Validate(); err != nil {
				t.Errorf("provider %q: %v", name, err)
			}
		}
	})

	t.Run("refused on Forgejo, naming what disagrees", func(t *testing.T) {
		err := forgejoRoot(mixed).Validate()
		if err == nil {
			t.Fatal("a Forgejo team has one level; a mixed one should be refused")
		}
		for _, want := range []string{`team "Core"`, "admin on web", "push on api, docs"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("error %q should contain %q", err, want)
			}
		}
	})
}

func TestValidateForgejoAcceptsOneLevelPerTeam(t *testing.T) {
	r := forgejoRoot(
		// Two spellings of one level, and an entry that grants nothing.
		TeamConfig{Name: "Writers", Repositories: map[string]any{
			"api": "push", "web": "Write", "docs": map[string]any{"topics": []any{"docs"}},
		}},
		TeamConfig{Name: "Readers", Repositories: map[string]any{"api": "read", "web": "pull"}},
		TeamConfig{Name: "Empty"},
	)
	if err := r.Validate(); err != nil {
		t.Fatalf("levels may differ between teams, not within one: %v", err)
	}
}

// A repository can take its permission from its template, which is a mix the
// team file does not show.
func TestValidateForgejoSeesInheritedPermissions(t *testing.T) {
	for _, from := range []string{"Base", "myorg/base"} {
		r := forgejoRoot(
			TeamConfig{Name: "Owners", Repositories: map[string]any{
				"base": map[string]any{"permission": "admin", "template": true},
			}},
			TeamConfig{Name: "Core", Repositories: map[string]any{
				"api": "push", "svc": map[string]any{"from": from},
			}},
		)
		err := r.Validate()
		if err == nil || !strings.Contains(err.Error(), "admin on svc") {
			t.Errorf("from %q: err = %v, want the inherited level named", from, err)
		}
	}
}

func TestLoadRejectsAnUnknownProvider(t *testing.T) {
	dir := t.TempDir()
	for name, body := range map[string]string{
		"app.yaml": "org: myorg\nprovider: gitlab\n", "org.yaml": "owners: []\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := Load(dir); err == nil || !strings.Contains(err.Error(), `invalid provider "gitlab"`) {
		t.Fatalf("err = %v, want the provider refused", err)
	}
}
