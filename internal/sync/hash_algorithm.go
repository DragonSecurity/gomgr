package sync

import (
	"context"
	"fmt"
	"sort"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/provider"
)

// effectiveHashAlgorithm is the algorithm a repository gomgr creates should
// get: its own entry's, else the app-wide default, else "" for GitHub's own.
func effectiveHashAlgorithm(cfg *config.Root, s repoSettings) string {
	if s.hashAlgorithm != "" {
		return s.hashAlgorithm
	}
	return cfg.App.DefaultHashAlgorithm
}

// hashAlgorithmFetcher reads a repository's Git object format.
type hashAlgorithmFetcher func(ctx context.Context, owner, repo string) (string, error)

// warnHashAlgorithmMismatch reports an existing repository whose own entry
// states a hash_algorithm it does not have. It only warns: GitHub fixes the
// algorithm at creation and has no endpoint that changes it, so the only
// remedy is a new repository, which is not gomgr's call to make.
//
// Only an explicit per-repository value is checked. The app-wide default is a
// rule for new repositories, and every repository that predates it would
// otherwise be reported on every run. Only repositories that carry the key cost
// an API call.
//
// A failed read is a warning too, not an error: the endpoint is in preview, and
// a check that cannot run should not stop a sync that has nothing to do with it.
func warnHashAlgorithmMismatch(ctx context.Context, fetch hashAlgorithmFetcher, org string,
	settings map[string]repoSettings, existing map[string]*provider.Repo) []string {
	keys := make([]string, 0, len(settings))
	for k, s := range settings {
		if s.hashAlgorithm != "" && existing[k] != nil {
			keys = append(keys, k)
		}
	}
	sort.Strings(keys)

	var warnings []string
	for _, k := range keys {
		repo := existing[k]
		want := settings[k].hashAlgorithm
		got, err := fetch(ctx, org, repo.Name)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf(
				"could not read the hash algorithm of %s to check hash_algorithm: %s: %v", repo.Name, want, err))
			continue
		}
		if got != want {
			warnings = append(warnings, fmt.Sprintf(
				"%s is %s but its entry says hash_algorithm: %s — GitHub cannot change this after creation; "+
					"recreate the repository or drop the key", repo.Name, got, want))
		}
	}
	return warnings
}
