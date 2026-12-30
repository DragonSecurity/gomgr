package gh

import (
	"context"
	"fmt"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

var _ provider.Provider = (*Client)(nil)

// DefaultPerPage is the page size gomgr asks GitHub for, the largest it allows.
const DefaultPerPage = 100

// Paginate calls fn repeatedly, advancing through pages until there are no more.
func Paginate(fn func(opts *github.ListOptions) (*github.Response, error)) error {
	opts := &github.ListOptions{PerPage: DefaultPerPage}
	for {
		resp, err := fn(opts)
		if err != nil {
			return err
		}
		if resp == nil || resp.NextPage == 0 {
			break
		}
		opts.Page = resp.NextPage
	}
	return nil
}

// collect reads every page of a listing, converting each entry. Entries read
// before a failure are returned with the error.
func collect[In, Out any](list func(opts *github.ListOptions) ([]In, *github.Response, error), convert func(In) Out) ([]Out, error) {
	var out []Out
	err := Paginate(func(opts *github.ListOptions) (*github.Response, error) {
		page, resp, err := list(opts)
		if err != nil {
			return nil, err
		}
		for _, item := range page {
			out = append(out, convert(item))
		}
		return resp, nil
	})
	return out, classifyNotFound(err)
}

func loginOf(u *github.User) string { return u.GetLogin() }

// RespectRate blocks while the REST rate limit is close to exhausted.
func (c *Client) RespectRate(ctx context.Context) error { return RespectRate(ctx, c.REST) }

func (c *Client) ListTeams(ctx context.Context, org string) ([]*provider.Team, error) {
	return collect(func(opts *github.ListOptions) ([]*github.Team, *github.Response, error) {
		return c.REST.Teams.ListTeams(ctx, org, opts)
	}, func(t *github.Team) *provider.Team {
		return &provider.Team{
			ID:                  t.GetID(),
			Slug:                t.GetSlug(),
			Name:                t.GetName(),
			Description:         t.GetDescription(),
			Privacy:             t.GetPrivacy(),
			NotificationSetting: t.GetNotificationSetting(),
			Parent:              t.GetParent().GetSlug(),
		}
	})
}

func (c *Client) CreateTeam(ctx context.Context, org string, spec provider.TeamSpec) error {
	req := github.CreateTeamRequest{
		Name:                spec.Name,
		Privacy:             optionalString(spec.Privacy),
		Description:         optionalString(spec.Description),
		NotificationSetting: optionalString(spec.NotificationSetting),
	}
	if spec.Parent != "" {
		id, err := c.parentTeamID(ctx, org, spec.Parent)
		if err != nil {
			return err
		}
		req.ParentTeamID = new(id)
	}
	_, _, err := c.REST.Teams.CreateTeam(ctx, org, req)
	return err
}

// parentTeamID resolves a team slug to the numeric ID the team endpoints want
// for a parent.
func (c *Client) parentTeamID(ctx context.Context, org, slug string) (int64, error) {
	team, _, err := c.REST.Teams.GetTeamBySlug(ctx, org, slug)
	if err != nil {
		return 0, fmt.Errorf("resolve parent team %q: %w", slug, classifyNotFound(err))
	}
	if team.GetID() == 0 {
		return 0, fmt.Errorf("resolve parent team %q: GitHub returned no team ID", slug)
	}
	return team.GetID(), nil
}

func (c *Client) UpdateTeam(ctx context.Context, org, slug string, patch provider.TeamPatch) error {
	req := github.UpdateTeamRequest{
		Name:                new(patch.Name),
		Description:         patch.Description,
		Privacy:             optionalString(patch.Privacy),
		NotificationSetting: optionalString(patch.NotificationSetting),
		// parent_team_id carries omitempty, so leaving it nil preserves
		// whatever nesting the team already has. Clearing one takes
		// RemoveParentTeam, whose marshaller sends an explicit null instead.
		RemoveParentTeam: patch.RemoveParent,
	}
	if patch.Parent != "" && !patch.RemoveParent {
		id, err := c.parentTeamID(ctx, org, patch.Parent)
		if err != nil {
			return err
		}
		req.ParentTeamID = new(id)
	}
	_, _, err := c.REST.Teams.UpdateTeamBySlug(ctx, org, slug, req)
	return classifyNotFound(err)
}

func (c *Client) DeleteTeam(ctx context.Context, org, slug string) error {
	_, err := c.REST.Teams.DeleteTeamBySlug(ctx, org, slug)
	return classifyNotFound(err)
}

func (c *Client) ListTeamMembers(ctx context.Context, org, slug, role string) ([]string, error) {
	return collect(func(opts *github.ListOptions) ([]*github.User, *github.Response, error) {
		return c.REST.Teams.ListTeamMembersBySlug(ctx, org, slug,
			&github.TeamListTeamMembersOptions{Role: role, ListOptions: *opts})
	}, loginOf)
}

func (c *Client) ListPendingTeamMembers(ctx context.Context, org, slug string) ([]string, error) {
	return collect(func(opts *github.ListOptions) ([]*github.Invitation, *github.Response, error) {
		return c.REST.Teams.ListPendingTeamInvitationsBySlug(ctx, org, slug, opts)
	}, func(i *github.Invitation) string { return i.GetLogin() })
}

func (c *Client) EnsureTeamMember(ctx context.Context, org, slug, user, role string) error {
	_, _, err := c.REST.Teams.AddTeamMembershipBySlug(ctx, org, slug, user,
		github.AddTeamMembershipRequest{Role: optionalString(role)})
	return classifyNotFound(err)
}

func (c *Client) ListTeamRepos(ctx context.Context, org, slug string) ([]provider.Grant, error) {
	return collect(func(opts *github.ListOptions) ([]*github.Repository, *github.Response, error) {
		return c.REST.Teams.ListTeamReposBySlug(ctx, org, slug, opts)
	}, func(r *github.Repository) provider.Grant {
		return provider.Grant{Name: r.GetName(), Permission: highestPermission(r.Permissions)}
	})
}

func (c *Client) GrantTeamRepo(ctx context.Context, org, slug, repo, permission string) error {
	_, err := c.REST.Teams.AddTeamRepoBySlug(ctx, org, slug, org, repo,
		github.AddTeamRepoRequest{Permission: optionalString(permission)})
	return classifyNotFound(err)
}

func (c *Client) CheckUser(ctx context.Context, login string) error {
	_, _, err := c.REST.Users.Get(ctx, login)
	return classifyNotFound(err)
}

// AuthenticatedLogin returns the login this run is acting as, or "" when there
// is not one. A GitHub App installation has no user behind it, and the endpoint
// answers with an error rather than a login — which is the answer, not a
// failure, so it is not reported as one.
func (c *Client) AuthenticatedLogin(ctx context.Context) string {
	user, _, err := c.REST.Users.Get(ctx, "")
	if err != nil {
		return ""
	}
	return user.GetLogin()
}

func (c *Client) ListOrgMembers(ctx context.Context, org, role string) ([]string, error) {
	return collect(func(opts *github.ListOptions) ([]*github.User, *github.Response, error) {
		return c.REST.Organizations.ListMembers(ctx, org,
			&github.ListMembersOptions{Role: role, ListOptions: *opts})
	}, loginOf)
}

// SetOrgRole sets a member's role. The same endpoint invites someone who is not
// yet a member, which is what makes an owner list usable to bootstrap an org
// rather than only to describe one.
func (c *Client) SetOrgRole(ctx context.Context, org, user, role string) error {
	_, _, err := c.REST.Organizations.EditOrgMembership(ctx, user, org, &github.Membership{Role: new(role)})
	return classifyNotFound(err)
}

func (c *Client) RemoveOrgMember(ctx context.Context, org, user string) error {
	_, err := c.REST.Organizations.RemoveOrgMembership(ctx, user, org)
	return classifyNotFound(err)
}

func (c *Client) DefaultRepoPermission(ctx context.Context, org string) (string, error) {
	o, _, err := c.REST.Organizations.Get(ctx, org)
	if err != nil {
		return "", classifyNotFound(err)
	}
	if perm := o.GetDefaultRepoPermission(); perm != "" {
		return perm, nil
	}
	return provider.PermNone, nil
}

// highestPermission reads the most a permissions block grants, or "" when
// GitHub sent none.
func highestPermission(p *github.RepositoryPermissions) string {
	switch {
	case p == nil:
		return ""
	case p.GetAdmin():
		return provider.PermAdmin
	case p.GetMaintain():
		return provider.PermMaintain
	case p.GetPush():
		return provider.PermPush
	case p.GetTriage():
		return provider.PermTriage
	case p.GetPull():
		return provider.PermPull
	}
	return ""
}

// optionalString is nil for "", so a value the configuration left unset is
// omitted from a go-github request rather than sent as an empty string — what
// the value-typed option fields before go-github v93 did through omitempty.
func optionalString(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
