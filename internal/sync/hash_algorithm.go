package sync

import (
	"context"
	"fmt"
	"net/http"
	"sort"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/config"
	"github.com/DragonSecurity/gomgr/internal/gh"
)

// effectiveHashAlgorithm is the algorithm a repository gomgr creates should
// get: its own entry's, else the app-wide default, else "" for GitHub's own.
func effectiveHashAlgorithm(cfg *config.Root, s repoSettings) string {
	if s.hashAlgorithm != "" {
		return s.hashAlgorithm
	}
	return cfg.App.DefaultHashAlgorithm
}

// createRepoRequest is go-github's CreateRepositoryRequest plus
// hash_algorithm, which the REST API accepts on POST /orgs/{org}/repos but
// go-github (as of v93) does not model. Embedding keeps every field gomgr
// already sends marshaling exactly as Repositories.Create would.
type createRepoRequest struct {
	github.CreateRepositoryRequest
	HashAlgorithm string `json:"hash_algorithm,omitempty"`
}

// createOrgRepo creates org/repo. Without an algorithm it is the ordinary
// go-github call; with one it builds the same request by hand so the field
// rides along. Swap this for the typed field once go-github grows one.
func createOrgRepo(ctx context.Context, c *gh.Client, org string, repo github.CreateRepositoryRequest, hash string) error {
	if hash == "" {
		_, _, err := c.REST.Repositories.Create(ctx, org, repo)
		return err
	}
	req, err := c.REST.NewRequest(ctx, http.MethodPost, fmt.Sprintf("orgs/%v/repos", org),
		createRepoRequest{CreateRepositoryRequest: repo, HashAlgorithm: hash})
	if err != nil {
		return err
	}
	_, err = c.REST.Do(req, nil)
	return err
}

// hashAlgorithmFetcher reads a repository's Git object format.
type hashAlgorithmFetcher func(ctx context.Context, owner, repo string) (string, error)

func newHashAlgorithmFetcher(c *gh.Client) hashAlgorithmFetcher {
	return func(ctx context.Context, owner, repo string) (string, error) {
		req, err := c.REST.NewRequest(ctx, http.MethodGet, fmt.Sprintf("repos/%v/%v/hash-algorithm", owner, repo), nil)
		if err != nil {
			return "", err
		}
		var out struct {
			HashAlgorithm string `json:"hash_algorithm"`
		}
		if _, err := c.REST.Do(req, &out); err != nil {
			return "", err
		}
		return out.HashAlgorithm, nil
	}
}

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
	settings map[string]repoSettings, existing map[string]*github.Repository) []string {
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
		got, err := fetch(ctx, org, repo.GetName())
		if err != nil {
			warnings = append(warnings, fmt.Sprintf(
				"could not read the hash algorithm of %s to check hash_algorithm: %s: %v", repo.GetName(), want, err))
			continue
		}
		if got != want {
			warnings = append(warnings, fmt.Sprintf(
				"%s is %s but its entry says hash_algorithm: %s — GitHub cannot change this after creation; "+
					"recreate the repository or drop the key", repo.GetName(), got, want))
		}
	}
	return warnings
}
