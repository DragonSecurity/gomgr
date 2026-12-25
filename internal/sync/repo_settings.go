package sync

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

const (
	scopeRepoSettings   = "repo-settings"
	scopeRepoVisibility = "repo-visibility"
)

// settingField is one repository setting gomgr can reconcile: its name, and
// where the configuration keeps it. How a forge stores it is the provider's
// business.
type settingField struct {
	name string
	want func(config.RepoSettingsConfig) *bool
}

// settingFields is the whole reconcilable set. A setting added here also needs
// an entry in each provider that supports it.
var settingFields = []settingField{
	{provider.SettingAllowAutoMerge, func(c config.RepoSettingsConfig) *bool { return c.AllowAutoMerge }},
	{provider.SettingAllowSquashMerge, func(c config.RepoSettingsConfig) *bool { return c.AllowSquashMerge }},
	{provider.SettingAllowMergeCommit, func(c config.RepoSettingsConfig) *bool { return c.AllowMergeCommit }},
	{provider.SettingAllowRebaseMerge, func(c config.RepoSettingsConfig) *bool { return c.AllowRebaseMerge }},
	{provider.SettingDeleteBranchOnMerge, func(c config.RepoSettingsConfig) *bool { return c.DeleteBranchOnMerge }},
	{provider.SettingAllowUpdateBranch, func(c config.RepoSettingsConfig) *bool { return c.AllowUpdateBranch }},
	{provider.SettingSecretScanning, func(c config.RepoSettingsConfig) *bool { return c.SecretScanning }},
	{provider.SettingSecretScanningPushProtection, func(c config.RepoSettingsConfig) *bool { return c.SecretScanningPushProtection }},
	{provider.SettingSecretScanningValidityChecks, func(c config.RepoSettingsConfig) *bool { return c.SecretScanningValidityChecks }},
	{provider.SettingDependabotSecurityUpdates, func(c config.RepoSettingsConfig) *bool { return c.DependabotSecurityUpdates }},
}

// repoDetailFetcher reads a repository's full representation.
//
// The organization listing does not carry these settings — allow_auto_merge,
// allow_merge_commit and delete_branch_on_merge all come back null there, and
// only the single-repository endpoint fills them in. Comparing against the
// listing would read every unset pointer as false and report every repository
// as drifted, which is a plan that lies in the same way the file planner used
// to. So each repository is read once, and only when settings are declared.
type repoDetailFetcher func(ctx context.Context, org, repo string) (*provider.Repo, error)

func newRepoDetailFetcher(c provider.Provider) repoDetailFetcher {
	cache := map[string]*provider.Repo{}
	return func(ctx context.Context, org, repo string) (*provider.Repo, error) {
		key := org + "/" + repo
		if hit, ok := cache[key]; ok {
			return hit, nil
		}
		full, err := c.GetRepo(ctx, org, repo)
		if err != nil {
			return nil, fmt.Errorf("read repository %s: %w", key, err)
		}
		cache[key] = full
		return full, nil
	}
}

// planRepoSettings emits a change for each managed repository whose settings
// differ from what the configuration asks for.
//
// gomgr sets these same settings when it creates a repository. Reconciling them
// is what extends that to the repositories it did not create, which are exactly
// the ones quietly missing them.
func planRepoSettings(ctx context.Context, fetch repoDetailFetcher, cfg *config.Root, bySettings map[string]repoSettings, existingRepos map[string]*provider.Repo) ([]util.Change, []string, error) {
	unarchiving := unarchivingThisRun(bySettings)
	var out []util.Change
	var warnings []string

	for _, repo := range sortedKeys(bySettings) {
		desired := bySettings[repo].settings.MergedWith(cfg.Org.RepoDefaults)
		if desired.IsEmpty() {
			continue
		}
		listed, ok := existingRepos[repo]
		if !ok {
			continue // being created this run; creation applies the settings
		}
		current := listed
		if fetch != nil {
			full, err := fetch(ctx, cfg.App.Org, listed.Name)
			if err != nil {
				return nil, nil, err
			}
			current = full
		}
		// A repository this run is about to un-archive is not skipped: the
		// un-archive is planned at a lower precedence, so it has already
		// happened by the time these settings apply.
		if current.Archived && !unarchiving[repo] {
			warnings = append(warnings, fmt.Sprintf("Skipping settings for archived repository %s", repo))
			continue
		}

		warnings = append(warnings, warnSecretScanningDependency(desired, current, repo)...)

		changed := map[string]any{}
		var names []string
		for _, f := range settingFields {
			want := f.want(desired)
			if want == nil {
				continue
			}
			have, reported := current.Settings[f.name]
			if !reported {
				// Not knowing the current value is not the same as knowing it
				// is wrong. Guessing here is what produced a plan claiming
				// every repository had drifted.
				warnings = append(warnings, fmt.Sprintf(
					"GitHub did not report %s for %s; leaving it alone", f.name, repo))
				continue
			}
			if have == *want {
				continue
			}
			changed[f.name] = *want
			names = append(names, f.name)
		}
		if len(changed) == 0 {
			continue
		}
		sort.Strings(names)

		details := map[string]any{"org": cfg.App.Org, "repo": current.Name}
		for k, v := range changed {
			details[k] = v
		}
		out = append(out, util.Change{
			Scope:   scopeRepoSettings,
			Target:  current.Name + " (" + strings.Join(names, ", ") + ")",
			Action:  util.ActionEnsure,
			Details: details,
		})
	}
	return out, warnings, nil
}

// warnSecretScanningDependency reports a secret scanning feature asked for on a
// repository where secret scanning itself is off and staying off. GitHub
// refuses the pair, and its 422 names neither setting.
//
// A configuration that switches secret scanning off in the same breath is
// refused by RepoSettingsConfig.Validate offline. This is the other half: the
// configuration says nothing about secret scanning, so only the live state can
// settle it.
func warnSecretScanningDependency(desired config.RepoSettingsConfig, current *provider.Repo, repo string) []string {
	wants := func(b *bool) bool { return b != nil && *b }
	if wants(desired.SecretScanning) {
		return nil // being enabled in this same edit
	}
	if on, reported := current.Settings[provider.SettingSecretScanning]; on || !reported {
		return nil // already on, or GitHub did not say and a guess would be noise
	}

	var warnings []string
	for _, dep := range []struct {
		name string
		want *bool
	}{
		{provider.SettingSecretScanningPushProtection, desired.SecretScanningPushProtection},
		{provider.SettingSecretScanningValidityChecks, desired.SecretScanningValidityChecks},
	} {
		if wants(dep.want) {
			warnings = append(warnings, fmt.Sprintf(
				"%s is enabled for %s but secret scanning is off there and this configuration does not turn it on; "+
					"GitHub will refuse the change. Add secret_scanning: true.", dep.name, repo))
		}
	}
	return warnings
}

// planRepoVisibility emits a change for a repository whose visibility differs
// from the one it explicitly declares.
//
// Two keys have to agree before gomgr will touch visibility: the repository
// must state one, and app.yaml must set reconcile_visibility. Neither an
// organization default nor a single edit can move a repository between public
// and private on its own. A deleted repository can be restored for ninety days;
// a disclosed one cannot be undisclosed, so this is the one setting that gets a
// second lock rather than a comment.
func planRepoVisibility(cfg *config.Root, bySettings map[string]repoSettings, existingRepos map[string]*provider.Repo) ([]util.Change, []string) {
	unarchiving := unarchivingThisRun(bySettings)
	var out []util.Change
	var warnings []string

	for _, repo := range sortedKeys(bySettings) {
		want := bySettings[repo].visibility
		if want == "" {
			continue
		}
		current, ok := existingRepos[repo]
		if !ok {
			continue // creation already honors the declared visibility
		}
		if current.Visibility == want {
			continue
		}

		if !cfg.App.ReconcileVisibility {
			warnings = append(warnings, fmt.Sprintf(
				"Repository %s is %s but declares %s; set reconcile_visibility to let gomgr change it",
				repo, current.Visibility, want))
			continue
		}
		// Same reasoning as settings: an un-archive planned this run runs first.
		if current.Archived && !unarchiving[repo] {
			warnings = append(warnings, fmt.Sprintf("Skipping visibility for archived repository %s", repo))
			continue
		}

		out = append(out, util.Change{
			Scope:  scopeRepoVisibility,
			Target: fmt.Sprintf("%s (%s -> %s)", current.Name, current.Visibility, want),
			Action: util.ActionEnsure,
			Details: map[string]any{
				"org":        cfg.App.Org,
				"repo":       current.Name,
				"visibility": want,
				"from":       current.Visibility,
			},
		})
	}
	return out, warnings
}

func applyRepoSettingsEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	edit := map[string]bool{}
	for _, f := range settingFields {
		raw, ok := d[f.name]
		if !ok {
			continue
		}
		v, ok := raw.(bool)
		if !ok {
			return fmt.Errorf("setting %s for %s/%s must be a bool, got %T", f.name, org, repo, raw)
		}
		edit[f.name] = v
	}
	if len(edit) == 0 {
		return nil
	}

	updated, err := c.UpdateRepo(ctx, org, repo, provider.RepoPatch{Settings: edit})
	if err != nil {
		return fmt.Errorf("update settings on %s/%s: %w", org, repo, err)
	}
	return verifyRepoSettingsApplied(updated, d, org, repo)
}

// verifyRepoSettingsApplied checks the repository GitHub returned against what
// was asked for, so a setting the API accepted but did not change is reported
// on the run that tried to change it rather than reappearing in every later
// plan.
func verifyRepoSettingsApplied(got *provider.Repo, want map[string]any, org, repo string) error {
	if got == nil {
		return nil
	}
	for _, f := range settingFields {
		raw, ok := want[f.name]
		if !ok {
			continue
		}
		v, _ := raw.(bool)
		have, reported := got.Settings[f.name]
		if reported && have != v {
			return fmt.Errorf("%s/%s: GitHub accepted the request but %s is still %v, so the change did not take effect",
				org, repo, f.name, have)
		}
	}
	return nil
}

func applyRepoVisibilityEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	want := detailString(d, "visibility")

	updated, err := c.UpdateRepo(ctx, org, repo, provider.RepoPatch{Visibility: new(want)})
	if err != nil {
		return fmt.Errorf("change visibility of %s/%s to %s: %w", org, repo, want, err)
	}
	if updated != nil && updated.Visibility != want {
		return fmt.Errorf("%s/%s: GitHub accepted the request but visibility is still %s",
			org, repo, updated.Visibility)
	}
	util.Warnf("%s/%s visibility is now %s", org, repo, want)
	return nil
}
