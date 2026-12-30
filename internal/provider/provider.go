// Package provider is the seam between gomgr and the forge it manages.
//
// It holds the operations a sync needs, in gomgr's own types, so that planning
// and applying do not depend on any one forge's client library. internal/gh
// implements it for GitHub.
//
// Two conventions hold for every implementation:
//
//   - Errors that callers act on are classified: errors.Is against ErrNotFound,
//     ErrAlreadyExists and ErrRepositoryEmpty works on whatever a method
//     returns, and the forge's own error stays in the chain.
//   - Listing methods return every page. When one fails part way, what was
//     read before the failure comes back alongside the error.
//
// Features only one forge has are deliberately not here. Organization and
// repository rulesets, custom repository roles and immutable releases are
// GitHub's, and internal/sync asks for the GitHub client by name when it needs
// them.
package provider

import (
	"context"
	"errors"
	"strings"
)

// Classified failures. See Classify.
var (
	// ErrNotFound means the thing named does not exist, or is not visible to
	// the credential in use.
	ErrNotFound = errors.New("not found")
	// ErrAlreadyExists means a create found the thing already there.
	ErrAlreadyExists = errors.New("already exists")
	// ErrRepositoryEmpty means the repository has no commits, so it has no
	// branches to read or to branch from.
	ErrRepositoryEmpty = errors.New("repository is empty")
)

// classified adds a kind to an error without changing what it says.
type classified struct {
	kind error
	err  error
}

func (e *classified) Error() string   { return e.err.Error() }
func (e *classified) Unwrap() []error { return []error{e.kind, e.err} }

// Classify marks err as being of kind, one of the Err values above. The message
// is unchanged and the original error stays reachable through errors.As.
func Classify(kind, err error) error {
	if err == nil {
		return nil
	}
	return &classified{kind: kind, err: err}
}

// Repository permission levels, in GitHub's vocabulary because that is what
// gomgr's configuration is written in. A provider translates to and from its
// own. Values outside this set are custom role names.
const (
	PermPull     = "pull"
	PermTriage   = "triage"
	PermPush     = "push"
	PermMaintain = "maintain"
	PermAdmin    = "admin"
	// PermRead and PermWrite are other names for PermPull and PermPush, and
	// are also the levels an organization's default permission is stated in.
	PermRead  = "read"
	PermWrite = "write"
	// PermNone is an organization default that grants nothing.
	PermNone = "none"
)

// NormalizePermission maps the several names for one level onto the name gomgr
// uses. Anything unrecognized is a custom role and is returned as given.
func NormalizePermission(p string) string {
	switch strings.ToLower(p) {
	case PermRead, PermPull:
		return PermPull
	case PermTriage:
		return PermTriage
	case PermWrite, PermPush:
		return PermPush
	case PermMaintain:
		return PermMaintain
	case PermAdmin:
		return PermAdmin
	default:
		return p
	}
}

// Roles within a team.
const (
	TeamRoleMaintainer = "maintainer"
	TeamRoleMember     = "member"
	// RoleAll selects every role when listing team or organization members.
	RoleAll = "all"
)

// Roles within an organization.
const (
	OrgRoleAdmin  = "admin"
	OrgRoleMember = "member"
)

// Repository settings, named as the configuration names them.
const (
	SettingAllowAutoMerge               = "allow_auto_merge"
	SettingAllowSquashMerge             = "allow_squash_merge"
	SettingAllowMergeCommit             = "allow_merge_commit"
	SettingAllowRebaseMerge             = "allow_rebase_merge"
	SettingDeleteBranchOnMerge          = "delete_branch_on_merge"
	SettingAllowUpdateBranch            = "allow_update_branch"
	SettingSecretScanning               = "secret_scanning"
	SettingSecretScanningPushProtection = "secret_scanning_push_protection"
	SettingSecretScanningValidityChecks = "secret_scanning_validity_checks"
	SettingDependabotSecurityUpdates    = "dependabot_security_updates"
)

// Team is a team as the forge reports it.
type Team struct {
	ID                  int64
	Slug                string
	Name                string
	Description         string
	Privacy             string
	NotificationSetting string
	// Parent is the slug of the team this one is nested under, or "".
	Parent string
}

// TeamSpec describes a team to create. Empty fields are left to the forge.
type TeamSpec struct {
	Name                string
	Description         string
	Privacy             string
	NotificationSetting string
	// Parent is the slug of an existing team to nest under.
	Parent string
}

// TeamPatch describes changes to a team. Name is always sent.
type TeamPatch struct {
	Name string
	// Description is nil to leave it alone, and points at "" to clear it.
	Description *string
	// Privacy and NotificationSetting are left alone when empty.
	Privacy             string
	NotificationSetting string
	// Parent nests the team under the one with this slug. RemoveParent
	// un-nests it, and wins when both are set. With neither, nesting is left
	// alone.
	Parent       string
	RemoveParent bool
}

// Grant is a permission held on something or by someone: a repository when
// listing what a team reaches, a login when listing a repository's
// collaborators.
type Grant struct {
	Name       string
	Permission string
}

// Repo is a repository as the forge reports it.
type Repo struct {
	ID            int64
	Name          string
	DefaultBranch string
	Visibility    string
	Archived      bool
	Fork          bool
	Template      bool
	Topics        []string
	// Settings holds the settings the forge reported, keyed by the Setting
	// constants. A missing key means it did not say, which is not the same as
	// saying the setting is off. Listings commonly omit settings that GetRepo
	// includes.
	Settings map[string]bool
}

// RepoSpec describes a repository to create.
type RepoSpec struct {
	Name     string
	Private  bool
	Template bool
	// Visibility overrides Private when set.
	Visibility string
	// HashAlgorithm is the Git object format, or "" for the forge's default.
	HashAlgorithm string
	Settings      map[string]bool
}

// RepoPatch describes changes to a repository. Nil and missing entries are left
// alone.
type RepoPatch struct {
	Archived   *bool
	Template   *bool
	Visibility *string
	Settings   map[string]bool
}

// File is a file read from a branch.
type File struct {
	// SHA identifies this version, for WriteFile and DeleteFile.
	SHA string

	content string
	err     error
}

// NewFile returns a File. err is a failure to decode the content, reported only
// to a caller that asks for the content: one that needs to know the file is
// there, or to delete it, has no use for what is in it.
func NewFile(sha, content string, err error) *File {
	return &File{SHA: sha, content: content, err: err}
}

// Content returns what the file holds.
func (f *File) Content() (string, error) { return f.content, f.err }

// FileChange is one commit to one file on one branch.
type FileChange struct {
	Path    string
	Branch  string
	Message string
	Content []byte
	// SHA is the version being replaced or deleted. Empty creates the file.
	SHA string
}

// PullRequestSpec describes the pull request a branch should have.
type PullRequestSpec struct {
	Base  string
	Head  string
	Title string
	Body  string
}

// PullRequest is an open pull request.
type PullRequest struct {
	Number int
	URL    string
	// NodeID is the forge's opaque identifier, where it has one.
	NodeID string
}

// Provider is everything a sync asks of a forge.
type Provider interface {
	Teams
	Members
	Repos
	Files

	// RespectRate blocks while the forge's rate limit is close to exhausted.
	RespectRate(ctx context.Context) error
}

// Teams manages teams, who is in them, and what they can reach.
type Teams interface {
	ListTeams(ctx context.Context, org string) ([]*Team, error)
	CreateTeam(ctx context.Context, org string, spec TeamSpec) error
	UpdateTeam(ctx context.Context, org, slug string, patch TeamPatch) error
	DeleteTeam(ctx context.Context, org, slug string) error

	// ListTeamMembers returns logins holding role, which may be RoleAll.
	ListTeamMembers(ctx context.Context, org, slug, role string) ([]string, error)
	// ListPendingTeamMembers returns logins invited but not yet members. A
	// forge that adds people without inviting them returns none.
	ListPendingTeamMembers(ctx context.Context, org, slug string) ([]string, error)
	EnsureTeamMember(ctx context.Context, org, slug, user, role string) error

	// ListTeamRepos returns the repositories a team reaches. Permission is ""
	// when the forge did not report one.
	ListTeamRepos(ctx context.Context, org, slug string) ([]Grant, error)
	GrantTeamRepo(ctx context.Context, org, slug, repo, permission string) error
}

// Members manages who belongs to the organization, and as what.
type Members interface {
	// CheckUser returns an error unless the account exists.
	CheckUser(ctx context.Context, login string) error
	// AuthenticatedLogin returns the account this run acts as, or "" when the
	// credential has no account behind it.
	AuthenticatedLogin(ctx context.Context) string

	// ListOrgMembers returns logins holding role, which may be RoleAll.
	ListOrgMembers(ctx context.Context, org, role string) ([]string, error)
	SetOrgRole(ctx context.Context, org, user, role string) error
	RemoveOrgMember(ctx context.Context, org, user string) error
	// DefaultRepoPermission returns what every member holds on every
	// repository: PermNone, PermRead, PermWrite or PermAdmin.
	DefaultRepoPermission(ctx context.Context, org string) (string, error)
}

// Repos manages repositories and the grants made on them directly.
type Repos interface {
	ListRepos(ctx context.Context, org string) ([]*Repo, error)
	GetRepo(ctx context.Context, org, repo string) (*Repo, error)
	// CreateRepo returns ErrAlreadyExists when the name is taken.
	CreateRepo(ctx context.Context, org string, spec RepoSpec) error
	// CreateRepoFromTemplate uses only spec's Name and Private.
	CreateRepoFromTemplate(ctx context.Context, org, templateOrg, template string, spec RepoSpec) error
	// UpdateRepo returns the repository as the forge says it now is, so a
	// caller can tell an accepted change from an applied one. It may be nil.
	UpdateRepo(ctx context.Context, org, repo string, patch RepoPatch) (*Repo, error)
	DeleteRepo(ctx context.Context, org, repo string) error
	SetTopics(ctx context.Context, org, repo string, topics []string) error
	// RepoHashAlgorithm returns a repository's Git object format.
	RepoHashAlgorithm(ctx context.Context, org, repo string) (string, error)

	// ListDirectCollaborators returns grants made to people on the repository
	// itself, leaving out access that arrives through a team or membership.
	ListDirectCollaborators(ctx context.Context, org, repo string) ([]Grant, error)
	RemoveCollaborator(ctx context.Context, org, repo, user string) error
}

// Files reads and commits files, directly or through a pull request.
type Files interface {
	// ReadFile returns nil, with no error, when the branch has no such file.
	ReadFile(ctx context.Context, org, repo, path, branch string) (*File, error)
	// WriteFile returns ErrAlreadyExists when a create finds a file in place.
	WriteFile(ctx context.Context, org, repo string, change FileChange) error
	DeleteFile(ctx context.Context, org, repo string, change FileChange) error

	// EnsureBranch creates head from base unless head is already there. It
	// returns ErrRepositoryEmpty when there is nothing to branch from.
	EnsureBranch(ctx context.Context, org, repo, base, head string) error
	// EnsurePullRequest returns the open pull request from head into base,
	// opening one when there is none.
	EnsurePullRequest(ctx context.Context, org, repo string, spec PullRequestSpec) (*PullRequest, error)
	// EnableAutoMerge asks the forge to squash-merge the pull request once its
	// requirements are met.
	EnableAutoMerge(ctx context.Context, org, repo string, pr *PullRequest) error
}
