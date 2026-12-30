package gh

import (
	"context"
	"fmt"
	"net/http"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

func (c *Client) ListRepos(ctx context.Context, org string) ([]*provider.Repo, error) {
	return collect(func(opts *github.ListOptions) ([]*github.Repository, *github.Response, error) {
		return c.REST.Repositories.ListByOrg(ctx, org,
			&github.RepositoryListByOrgOptions{Type: "all", ListOptions: *opts})
	}, repoFromGitHub)
}

func (c *Client) GetRepo(ctx context.Context, org, repo string) (*provider.Repo, error) {
	r, _, err := c.REST.Repositories.Get(ctx, org, repo)
	if err != nil {
		return nil, classifyNotFound(err)
	}
	return repoFromGitHub(r), nil
}

func (c *Client) CreateRepo(ctx context.Context, org string, spec provider.RepoSpec) error {
	req := github.CreateRepositoryRequest{
		Name:       spec.Name,
		Private:    new(spec.Private),
		IsTemplate: new(spec.Template),
		HasIssues:  new(true),
		Visibility: optionalString(spec.Visibility),
	}
	for name, on := range spec.Settings {
		switch name {
		case provider.SettingAllowAutoMerge:
			req.AllowAutoMerge = new(on)
		case provider.SettingAllowMergeCommit:
			req.AllowMergeCommit = new(on)
		case provider.SettingDeleteBranchOnMerge:
			req.DeleteBranchOnMerge = new(on)
		default:
			return fmt.Errorf("setting %s cannot be given when creating a repository", name)
		}
	}
	err := c.createOrgRepo(ctx, org, req, spec.HashAlgorithm)
	if isRepoAlreadyExists(err) {
		return provider.Classify(provider.ErrAlreadyExists, err)
	}
	return classifyNotFound(err)
}

func (c *Client) CreateRepoFromTemplate(ctx context.Context, org, templateOrg, template string, spec provider.RepoSpec) error {
	_, _, err := c.REST.Repositories.CreateFromTemplate(ctx, templateOrg, template, github.TemplateRepoRequest{
		Name:    spec.Name,
		Owner:   new(org),
		Private: new(spec.Private),
	})
	if isRepoAlreadyExists(err) {
		return provider.Classify(provider.ErrAlreadyExists, err)
	}
	return classifyNotFound(err)
}

func (c *Client) UpdateRepo(ctx context.Context, org, repo string, patch provider.RepoPatch) (*provider.Repo, error) {
	edit := &github.Repository{
		Archived:   patch.Archived,
		IsTemplate: patch.Template,
		Visibility: patch.Visibility,
	}
	for name, on := range patch.Settings {
		f, ok := repoSettings[name]
		if !ok {
			return nil, fmt.Errorf("unknown repository setting %q", name)
		}
		f.set(edit, on)
	}
	updated, _, err := c.REST.Repositories.Edit(ctx, org, repo, edit)
	if err != nil {
		return nil, classifyNotFound(err)
	}
	return repoFromGitHub(updated), nil
}

func (c *Client) DeleteRepo(ctx context.Context, org, repo string) error {
	_, err := c.REST.Repositories.Delete(ctx, org, repo)
	return classifyNotFound(err)
}

func (c *Client) SetTopics(ctx context.Context, org, repo string, topics []string) error {
	_, _, err := c.REST.Repositories.ReplaceAllTopics(ctx, org, repo, topics)
	return classifyNotFound(err)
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
func (c *Client) createOrgRepo(ctx context.Context, org string, repo github.CreateRepositoryRequest, hash string) error {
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

func (c *Client) RepoHashAlgorithm(ctx context.Context, org, repo string) (string, error) {
	req, err := c.REST.NewRequest(ctx, http.MethodGet, fmt.Sprintf("repos/%v/%v/hash-algorithm", org, repo), nil)
	if err != nil {
		return "", err
	}
	var out struct {
		HashAlgorithm string `json:"hash_algorithm"`
	}
	if _, err := c.REST.Do(req, &out); err != nil {
		return "", classifyNotFound(err)
	}
	return out.HashAlgorithm, nil
}

// affiliationDirect asks GitHub for only the grants made against a repository
// itself, excluding access that arrives through a team or through organization
// membership.
const affiliationDirect = "direct"

func (c *Client) ListDirectCollaborators(ctx context.Context, org, repo string) ([]provider.Grant, error) {
	return collect(func(opts *github.ListOptions) ([]*github.User, *github.Response, error) {
		return c.REST.Repositories.ListCollaborators(ctx, org, repo,
			&github.ListCollaboratorsOptions{Affiliation: affiliationDirect, ListOptions: *opts})
	}, func(u *github.User) provider.Grant {
		return provider.Grant{Name: u.GetLogin(), Permission: collaboratorPermission(u)}
	})
}

// collaboratorPermission reads the permission off a collaborator entry.
// role_name is the precise answer and names custom roles too; the boolean
// permissions block is the fallback for responses that omit it.
func collaboratorPermission(u *github.User) string {
	if role := u.GetRoleName(); role != "" {
		return provider.NormalizePermission(role)
	}
	return highestPermission(u.Permissions)
}

func (c *Client) RemoveCollaborator(ctx context.Context, org, repo, user string) error {
	_, err := c.REST.Repositories.RemoveCollaborator(ctx, org, repo, user)
	return classifyNotFound(err)
}

func repoFromGitHub(r *github.Repository) *provider.Repo {
	if r == nil {
		return nil
	}
	out := &provider.Repo{
		ID:            r.GetID(),
		Name:          r.GetName(),
		DefaultBranch: r.GetDefaultBranch(),
		Visibility:    r.GetVisibility(),
		Archived:      r.GetArchived(),
		Fork:          r.GetFork(),
		Template:      r.GetIsTemplate(),
		Topics:        r.Topics,
		Settings:      map[string]bool{},
	}
	for name, f := range repoSettings {
		if on, reported := f.get(r); reported {
			out.Settings[name] = on
		}
	}
	return out
}

// repoSetting is where GitHub keeps one repository setting.
type repoSetting struct {
	// get reads the setting. The second result is false when GitHub did not
	// report the field at all, which is not the same as reporting it off.
	get func(*github.Repository) (bool, bool)
	set func(*github.Repository, bool)
}

// repoSettings maps the settings gomgr reconciles onto GitHub's repository.
var repoSettings = map[string]repoSetting{
	provider.SettingAllowAutoMerge:      flag(func(r *github.Repository) **bool { return &r.AllowAutoMerge }),
	provider.SettingAllowSquashMerge:    flag(func(r *github.Repository) **bool { return &r.AllowSquashMerge }),
	provider.SettingAllowMergeCommit:    flag(func(r *github.Repository) **bool { return &r.AllowMergeCommit }),
	provider.SettingAllowRebaseMerge:    flag(func(r *github.Repository) **bool { return &r.AllowRebaseMerge }),
	provider.SettingDeleteBranchOnMerge: flag(func(r *github.Repository) **bool { return &r.DeleteBranchOnMerge }),
	provider.SettingAllowUpdateBranch:   flag(func(r *github.Repository) **bool { return &r.AllowUpdateBranch }),
	provider.SettingSecretScanning: {
		get: func(r *github.Repository) (bool, bool) {
			return statusKnown(r.GetSecurityAndAnalysis().GetSecretScanning().GetStatus())
		},
		set: func(r *github.Repository, v bool) {
			security(r).SecretScanning = &github.SecretScanning{Status: statusOf(v)}
		},
	},
	provider.SettingSecretScanningPushProtection: {
		get: func(r *github.Repository) (bool, bool) {
			return statusKnown(r.GetSecurityAndAnalysis().GetSecretScanningPushProtection().GetStatus())
		},
		set: func(r *github.Repository, v bool) {
			security(r).SecretScanningPushProtection = &github.SecretScanningPushProtection{Status: statusOf(v)}
		},
	},
	provider.SettingSecretScanningValidityChecks: {
		get: func(r *github.Repository) (bool, bool) {
			return statusKnown(r.GetSecurityAndAnalysis().GetSecretScanningValidityChecks().GetStatus())
		},
		set: func(r *github.Repository, v bool) {
			security(r).SecretScanningValidityChecks = &github.SecretScanningValidityChecks{Status: statusOf(v)}
		},
	},
	provider.SettingDependabotSecurityUpdates: {
		get: func(r *github.Repository) (bool, bool) {
			return statusKnown(r.GetSecurityAndAnalysis().GetDependabotSecurityUpdates().GetStatus())
		},
		set: func(r *github.Repository, v bool) {
			security(r).DependabotSecurityUpdates = &github.DependabotSecurityUpdates{Status: statusOf(v)}
		},
	},
}

// flag is a setting GitHub keeps as a plain field on the repository.
func flag(field func(*github.Repository) **bool) repoSetting {
	return repoSetting{
		get: func(r *github.Repository) (bool, bool) {
			p := *field(r)
			if p == nil {
				return false, false
			}
			return *p, true
		},
		set: func(r *github.Repository, v bool) { *field(r) = &v },
	}
}

// The two values GitHub reports and accepts for every security_and_analysis
// feature. It is a status string rather than a flag because the object is
// shared with features that have more than two states.
const (
	statusEnabled  = "enabled"
	statusDisabled = "disabled"
)

// statusKnown adapts a security_and_analysis status into a (value, reported)
// pair. GitHub reports one of exactly two strings, so an empty one means it
// said nothing — an absent security_and_analysis object, or a feature missing
// from it. That is not the same as saying the feature is off, and reading it as
// off would plan a change on every repository GitHub declines to describe.
func statusKnown(status string) (bool, bool) {
	switch status {
	case statusEnabled:
		return true, true
	case statusDisabled:
		return false, true
	default:
		return false, false
	}
}

func statusOf(v bool) *string {
	if v {
		return new(statusEnabled)
	}
	return new(statusDisabled)
}

// security returns the edit's security_and_analysis object, creating it on
// first use. Several features can be set in one edit, so they have to write
// into the same object rather than each replacing it.
func security(r *github.Repository) *github.SecurityAndAnalysis {
	if r.SecurityAndAnalysis == nil {
		r.SecurityAndAnalysis = &github.SecurityAndAnalysis{}
	}
	return r.SecurityAndAnalysis
}
