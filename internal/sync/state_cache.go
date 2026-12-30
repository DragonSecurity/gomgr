package sync

import (
	"context"
	"fmt"
	"strings"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

// allTeamMembers returns every team in the organization and its members,
// keyed by team slug then by lowercased login. Maintainers are members here:
// the distinction matters when deciding someone's role in a team and not at
// all when deciding what a team entitles them to.
//
// The result is cached on State. It costs a request per team, and both member
// cleanup and collaborator enforcement want the same walk.
func (s *State) allTeamMembers(ctx context.Context, c provider.Provider) (map[string]map[string]bool, error) {
	if s.teamMembers != nil {
		return s.teamMembers, nil
	}
	out := make(map[string]map[string]bool, len(s.ActualTeams))
	for _, t := range s.ActualTeams {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slug := t.Slug
		users, err := c.ListTeamMembers(ctx, s.Org, slug, provider.RoleAll)
		if err != nil {
			return nil, fmt.Errorf("list members of team %q: %w", slug, err)
		}
		logins := map[string]bool{}
		for _, u := range users {
			logins[strings.ToLower(u)] = true
		}
		out[slug] = logins
	}
	s.teamMembers = out
	return out, nil
}

// allTeamRepos returns every team's repository permissions, keyed by team slug
// then by lowercased repository name.
//
// A team that has just been deleted out from under the run answers 404; that is
// not a reason to fail a plan, so it contributes nothing and the walk goes on.
func (s *State) allTeamRepos(ctx context.Context, c provider.Provider) (map[string]map[string]string, error) {
	if s.teamRepos != nil {
		return s.teamRepos, nil
	}
	out := make(map[string]map[string]string, len(s.ActualTeams))
	for _, t := range s.ActualTeams {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		slug := t.Slug
		grants, err := c.ListTeamRepos(ctx, s.Org, slug)
		if err != nil && !isNotFound(err) {
			return nil, fmt.Errorf("list repositories of team %q: %w", slug, err)
		}
		perms := map[string]string{}
		for _, g := range grants {
			perms[strings.ToLower(g.Name)] = g.Permission
		}
		out[slug] = perms
	}
	s.teamRepos = out
	return out, nil
}

// orgMembers returns every member of the organization, lowercased. Owners are
// included: they are members too, and a caller that needs to tell them apart
// has fetchOrgOwners for that.
func (s *State) orgMembers(ctx context.Context, c provider.Provider) (map[string]bool, error) {
	users, err := c.ListOrgMembers(ctx, s.Org, provider.RoleAll)
	if err != nil {
		return nil, fmt.Errorf("list members of org %q: %w", s.Org, err)
	}
	out := map[string]bool{}
	for _, u := range users {
		out[strings.ToLower(u)] = true
	}
	return out, nil
}

// orgDefaultRepoPermission returns the base permission every organization
// member holds on every repository: none, read, write or admin.
//
// Without it, a direct grant of push in an organization whose default is
// already write reads as excess access when it confers nothing at all.
func (s *State) orgDefaultRepoPermission(ctx context.Context, c provider.Provider) (string, error) {
	if s.defaultRepoPermission != "" {
		return s.defaultRepoPermission, nil
	}
	perm, err := c.DefaultRepoPermission(ctx, s.Org)
	if err != nil {
		return "", fmt.Errorf("read default repository permission of org %q: %w", s.Org, err)
	}
	s.defaultRepoPermission = perm
	return perm, nil
}
