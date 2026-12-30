package config

import (
	"fmt"
	"sort"
	"strings"
)

// The forges a configuration can be written for.
const (
	ProviderGitHub  = "github"
	ProviderForgejo = "forgejo"
)

// ResolvedProvider returns the forge this configuration is for. Every
// configuration written before the key existed is for GitHub.
func (a AppConfig) ResolvedProvider() string {
	if a.Provider == "" {
		return ProviderGitHub
	}
	return a.Provider
}

func (r *Root) validateProvider() error {
	switch r.App.ResolvedProvider() {
	case ProviderGitHub:
		return nil
	case ProviderForgejo:
		return r.validateOneLevelPerTeam()
	default:
		return fmt.Errorf("app.yaml: invalid provider %q (must be %s or %s)",
			r.App.Provider, ProviderGitHub, ProviderForgejo)
	}
}

// validateOneLevelPerTeam refuses a team that holds different permissions on
// different repositories.
//
// A Forgejo team has one access level, and adding a repository to it takes no
// permission of its own. Applying a mixed team would mean picking a level for
// it: the highest grants access nobody wrote down, and the lowest quietly
// withholds access somebody did. Only the author can say which was meant.
func (r *Root) validateOneLevelPerTeam() error {
	templates := r.templatePermissions()
	for _, t := range r.Team {
		byLevel := map[string][]string{}
		for _, repo := range sortedRepoKeys(t.Repositories) {
			if level := repoPermission(t.Repositories[repo], templates); level != "" {
				byLevel[level] = append(byLevel[level], repo)
			}
		}
		if len(byLevel) < 2 {
			continue
		}
		levels := make([]string, 0, len(byLevel))
		for level := range byLevel {
			levels = append(levels, level)
		}
		sort.Strings(levels)
		for i, level := range levels {
			levels[i] = fmt.Sprintf("%s on %s", level, strings.Join(byLevel[level], ", "))
		}
		return fmt.Errorf("team %q has mixed permissions (%s); a Forgejo team has one access level "+
			"for all its repositories — split it into one team per level", t.Name, strings.Join(levels, "; "))
	}
	return nil
}

// repoPermission returns the level one team entry grants, or "" when it grants
// nothing. An entry without a permission takes the one of the template it names.
func repoPermission(val any, templates map[string]string) string {
	if s, ok := val.(string); ok {
		return canonicalPermission(s)
	}
	m, ok := asStringMap(val)
	if !ok {
		return ""
	}
	if s, _ := m["permission"].(string); s != "" {
		return canonicalPermission(s)
	}
	from, _ := m["from"].(string)
	if _, repo, qualified := strings.Cut(from, "/"); qualified {
		from = repo
	}
	return templates[strings.ToLower(from)]
}

// templatePermissions returns the permission each repository hands down to the
// ones created from it: the first a team file states.
func (r *Root) templatePermissions() map[string]string {
	out := map[string]string{}
	for _, t := range r.Team {
		for repo, val := range t.Repositories {
			key := strings.ToLower(repo)
			if out[key] == "" {
				out[key] = repoPermission(val, nil)
			}
		}
	}
	return out
}

// canonicalPermission gives the two names for one level a single spelling, so
// that a team written with both is not taken for a mixed one.
func canonicalPermission(p string) string {
	switch l := strings.ToLower(p); l {
	case "read":
		return "pull"
	case "write":
		return "push"
	case "pull", "triage", "push", "maintain", "admin":
		return l
	default:
		return p
	}
}
