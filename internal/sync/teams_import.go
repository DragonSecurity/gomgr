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

// ImportedTeam is a team that exists on GitHub, rendered as configuration.
type ImportedTeam struct {
	Config config.TeamConfig
	// Parent is the slug of the team this one is nested under, if any. It is
	// written into Config.Parents once the whole scan is in, because a parent
	// is only expressible when the file that defines it is also being written
	// — an import that adopts a child whose parent is already declared, or is
	// not being imported, has nowhere to point.
	Parent string
	// ParentUnwritable is set when Parent names a team this import will not
	// produce a file for, so the nesting is reported instead of recorded.
	ParentUnwritable bool
}

// SkippedTeam is a team that could not be turned into configuration.
type SkippedTeam struct {
	Slug   string
	Reason string
}

// TeamImportResult is what a team scan found.
type TeamImportResult struct {
	// Teams holds teams the configuration does not declare, sorted by slug.
	Teams []ImportedTeam
	// Skipped lists teams that exist but could not be represented.
	Skipped []SkippedTeam
	// AlreadyDeclared counts teams skipped because a team file declares them.
	AlreadyDeclared int
	// Ungranted lists repositories in the organization that no team — declared
	// or imported — grants access to. They have no home in the configuration.
	Ungranted []string
	// WouldDelete is the subset of Ungranted the next sync would actually
	// delete: not named by repos.yaml, and not already archived. Both of those
	// are spared by planRepoCleanups, so naming them here would be a threat
	// gomgr does not carry out.
	WouldDelete []string
	// DeletionRisk is true when WouldDelete is non-empty and the configuration
	// would act on it — delete_unmanaged_repos set, and archive_unmanaged_repos
	// not, since archiving wins over deleting.
	DeletionRisk bool
}

// Total returns how many teams are available to adopt.
func (r *TeamImportResult) Total() int { return len(r.Teams) }

// ImportTeams discovers the teams that exist on GitHub and renders them as
// configuration: name, privacy, description, maintainers, members, and the
// repositories each team can reach with the permission it holds.
//
// This is the command for bringing an organization under management that was
// never under management before. Teams the configuration already declares are
// left alone, on the same reasoning as the ruleset import: a declared team is
// gomgr's to define, and overwriting it from the live state is backwards.
func ImportTeams(ctx context.Context, c provider.Provider, cfg *config.Root) (*TeamImportResult, error) {
	org := cfg.App.Org
	result := &TeamImportResult{}

	declared := map[string]bool{}
	for _, t := range cfg.Team {
		declared[strings.ToLower(t.ResolvedSlug())] = true
	}

	actual, err := c.ListTeams(ctx, org)
	if err != nil {
		return nil, fmt.Errorf("list teams for %s: %w", org, err)
	}

	granted := map[string]bool{}
	for _, team := range actual {
		slug := team.Slug
		repos, err := teamRepoPermissions(ctx, c, org, slug)
		if err != nil {
			return nil, err
		}
		for repo := range repos {
			granted[repo] = true
		}

		if declared[strings.ToLower(slug)] {
			result.AlreadyDeclared++
			continue
		}

		imported, err := teamToConfig(ctx, c, org, team, repos)
		if err != nil {
			return nil, err
		}
		if err := validateTeamConfig(imported.Config); err != nil {
			result.Skipped = append(result.Skipped, SkippedTeam{Slug: slug, Reason: err.Error()})
			continue
		}
		result.Teams = append(result.Teams, imported)
	}

	sort.Slice(result.Teams, func(i, j int) bool {
		return result.Teams[i].Config.ResolvedSlug() < result.Teams[j].Config.ResolvedSlug()
	})

	resolveImportedParents(result, declared)

	// Repositories no team reaches have nowhere to live in the configuration,
	// and under delete_unmanaged_repos they are what the next sync deletes.
	ungranted, wouldDelete, err := ungrantedRepos(ctx, c, org, granted, declaredInReposFile(cfg))
	if err != nil {
		return nil, err
	}
	result.Ungranted = ungranted
	result.WouldDelete = wouldDelete
	result.DeletionRisk = len(wouldDelete) > 0 && cfg.App.DeleteUnmanagedRepos && !cfg.App.ArchiveUnmanagedRepos

	return result, nil
}

// teamToConfig assembles one team's configuration from the API.
func teamToConfig(ctx context.Context, c provider.Provider, org string, team *provider.Team, repos map[string]string) (ImportedTeam, error) {
	slug := team.Slug

	maintainers, err := teamMembers(ctx, c, org, slug, roleMaintainer)
	if err != nil {
		return ImportedTeam{}, err
	}
	members, err := teamMembers(ctx, c, org, slug, roleMember)
	if err != nil {
		return ImportedTeam{}, err
	}

	cfgTeam := config.TeamConfig{
		Name:        team.Name,
		Description: team.Description,
		Privacy:     team.Privacy,
		Maintainers: maintainers,
		Members:     members,
	}
	// Only record the slug when it is not what the name would derive to, so an
	// imported file carries the same amount of detail a hand-written one would.
	if slug != cfgTeam.ResolvedSlug() {
		cfgTeam.Slug = slug
	}
	if len(repos) > 0 {
		cfgTeam.Repositories = make(map[string]any, len(repos))
		for repo, perm := range repos {
			cfgTeam.Repositories[repo] = perm
		}
	}

	return ImportedTeam{Config: cfgTeam, Parent: team.Parent}, nil
}

// teamMembers lists the logins holding a role on a team, sorted so that
// re-importing produces the same file.
func teamMembers(ctx context.Context, c provider.Provider, org, slug, role string) ([]string, error) {
	out, err := c.ListTeamMembers(ctx, org, slug, role)
	if err != nil && !isNotFound(err) {
		return nil, fmt.Errorf("list %ss of team %s: %w", role, slug, err)
	}
	sort.Strings(out)
	return out, nil
}

// teamRepoPermissions maps repository name to the permission a team holds on it.
func teamRepoPermissions(ctx context.Context, c provider.Provider, org, slug string) (map[string]string, error) {
	grants, err := c.ListTeamRepos(ctx, org, slug)
	if err != nil && !isNotFound(err) {
		return nil, fmt.Errorf("list repositories for team %s: %w", slug, err)
	}
	out := map[string]string{}
	for _, g := range grants {
		if g.Permission != "" {
			out[g.Name] = g.Permission
		}
	}
	return out, nil
}

// ungrantedRepos returns the organization's repositories that no team reaches.
func ungrantedRepos(ctx context.Context, c provider.Provider, org string, granted, declared map[string]bool) ([]string, []string, error) {
	lowered := make(map[string]bool, len(granted))
	for repo := range granted {
		lowered[strings.ToLower(repo)] = true
	}

	repos, err := c.ListRepos(ctx, org)
	if err != nil {
		return nil, nil, fmt.Errorf("list repos for %s: %w", org, err)
	}
	var out []string
	var wouldDelete []string
	for _, r := range repos {
		key := strings.ToLower(r.Name)
		if lowered[key] {
			continue
		}
		out = append(out, r.Name)
		if !declared[key] && !r.Archived {
			wouldDelete = append(wouldDelete, r.Name)
		}
	}
	sort.Strings(out)
	sort.Strings(wouldDelete)
	return out, wouldDelete, nil
}

// resolveImportedParents turns each team's observed parent into a `parents:`
// line, but only where the resulting configuration would actually load.
//
// A `parents:` entry has to name a team the configuration defines. That holds
// when the parent is also being imported. It does not when the parent is a team
// some existing file already declares — the import does not touch those files,
// so writing the child's side of a relationship whose other side gomgr cannot
// see would produce a directory that fails validation on the next load. Those
// are reported instead, which is the same treatment nesting used to get
// unconditionally.
//
// GitHub will not nest a secret team at either end, so a secret team's nesting
// cannot be written either; it is reported for the same reason.
func resolveImportedParents(result *TeamImportResult, declared map[string]bool) {
	importable := make(map[string]bool, len(result.Teams))
	secret := map[string]bool{}
	for _, t := range result.Teams {
		slug := t.Config.ResolvedSlug()
		importable[slug] = true
		if t.Config.Privacy == "secret" {
			secret[slug] = true
		}
	}
	for i := range result.Teams {
		parent := result.Teams[i].Parent
		if parent == "" {
			continue
		}
		self := result.Teams[i].Config.ResolvedSlug()
		writable := importable[parent] && !declared[strings.ToLower(parent)] &&
			!secret[parent] && !secret[self]
		if !writable {
			result.Teams[i].ParentUnwritable = true
			continue
		}
		result.Teams[i].Config.Parents = []string{parent}
	}
}

// validateTeamConfig runs one imported team through the checks a hand-written
// team file gets, so anything gomgr's schema cannot express is reported rather
// than written out and rediscovered on the next load.
func validateTeamConfig(team config.TeamConfig) error {
	root := &config.Root{
		App:  config.AppConfig{Org: "placeholder"},
		Team: []config.TeamConfig{team},
	}
	return root.Validate()
}

// LogTeamImportWarnings emits the caveats a team import cannot encode in the
// files it writes.
func LogTeamImportWarnings(result *TeamImportResult) {
	for _, t := range result.Teams {
		if t.ParentUnwritable {
			util.Warnf("team %q is nested under %q, which this import does not write a file for; "+
				"the imported file does not record the nesting — add `parents: [%s]` by hand once %[2]q is in the config",
				t.Config.ResolvedSlug(), t.Parent, t.Parent)
		}
	}
}
