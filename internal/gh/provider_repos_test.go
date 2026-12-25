package gh

import (
	"testing"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

func TestCollaboratorPermissionPrefersRoleName(t *testing.T) {
	u := &github.User{
		RoleName:    new("write"),
		Permissions: &github.RepositoryPermissions{Pull: new(true)},
	}
	if got := collaboratorPermission(u); got != provider.PermPush {
		t.Errorf("role_name should win and normalize to push, got %q", got)
	}
}

func TestCollaboratorPermissionFallsBackToPermissionBlock(t *testing.T) {
	u := &github.User{Permissions: &github.RepositoryPermissions{
		Pull: new(true), Push: new(true), Maintain: new(true),
	}}
	if got := collaboratorPermission(u); got != provider.PermMaintain {
		t.Errorf("want maintain, got %q", got)
	}
	if got := collaboratorPermission(&github.User{}); got != "" {
		t.Errorf("no permission information means no permission, got %q", got)
	}
}

// Listings leave out most settings. Reading an absent one as off would plan a
// change on every repository in the organization.
func TestRepoFromGitHubKeepsUnreportedApartFromOff(t *testing.T) {
	got := repoFromGitHub(&github.Repository{
		Name:           new("ward"),
		AllowAutoMerge: new(false),
		SecurityAndAnalysis: &github.SecurityAndAnalysis{
			SecretScanning: &github.SecretScanning{Status: new("disabled")},
		},
	})
	for _, name := range []string{provider.SettingAllowAutoMerge, provider.SettingSecretScanning} {
		if on, reported := got.Settings[name]; on || !reported {
			t.Errorf("%s = (%v, %v), want reported off", name, on, reported)
		}
	}
	if len(got.Settings) != 2 {
		t.Errorf("settings = %v, want only the two GitHub reported", got.Settings)
	}
}
