package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

func Load(dir string) (*Root, error) {
	r := &Root{}
	// app.yaml
	if err := readYAML(filepath.Join(dir, "app.yaml"), &r.App); err != nil {
		return nil, err
	}
	// org.yaml
	if err := readYAML(filepath.Join(dir, "org.yaml"), &r.Org); err != nil {
		return nil, err
	}
	// repos.yaml, optional: a configuration that has not moved its repository
	// definitions out of its team files yet does not have one.
	reposPath := filepath.Join(dir, "repos.yaml")
	if _, statErr := os.Stat(reposPath); statErr == nil {
		var rf ReposFile
		if err := readYAML(reposPath, &rf); err != nil {
			return nil, err
		}
		r.Repos = rf.Repos
	} else if !os.IsNotExist(statErr) {
		return nil, fmt.Errorf("read config file %s: %w", reposPath, statErr)
	}

	// teams/*.yaml
	teamDir := filepath.Join(dir, "teams")
	entries, err := os.ReadDir(teamDir)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read teams directory %s: %w", teamDir, err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := e.Name()
		if !strings.HasSuffix(name, ".yaml") && !strings.HasSuffix(name, ".yml") {
			continue // ignore non-YAML files like .DS_Store, README, etc.
		}
		var t TeamConfig
		if err := readYAML(filepath.Join(teamDir, e.Name()), &t); err != nil {
			return nil, err
		}
		r.Team = append(r.Team, t)
	}
	if r.App.Org == "" {
		return nil, errors.New("app.org is required")
	}
	r.App.PrivateKey = resolvePrivateKeyPath(dir, r.App.PrivateKey)
	if err := r.Validate(); err != nil {
		return nil, err
	}
	return r, nil
}

// resolvePrivateKeyPath lets `private_key: ./key.pem` in an app.yaml mean "next
// to this app.yaml" rather than "next to wherever gomgr happens to be invoked
// from" — the two only coincide when you run from inside the config directory.
//
// The value is returned untouched unless it is a relative path that does not
// resolve from the working directory but does resolve against dir, so a setup
// that works today keeps working and only a previously broken one starts to.
func resolvePrivateKeyPath(dir, key string) string {
	if key == "" || strings.Contains(key, "BEGIN") || filepath.IsAbs(key) {
		return key
	}
	if _, err := os.Stat(key); err == nil {
		return key
	}
	candidate := filepath.Join(dir, key)
	if _, err := os.Stat(candidate); err == nil {
		return candidate
	}
	return key
}

func readYAML(path string, out any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read config file %s: %w", path, err)
	}
	if err := yaml.Unmarshal(b, out); err != nil {
		return fmt.Errorf("parse YAML in %s: %w", path, err)
	}
	return nil
}

// validateTeamHierarchy checks the `parents:` relationships across the whole
// team set: that a named parent exists, that nothing is its own ancestor, and
// that no team involved in a nesting is secret.
//
// All three are things GitHub would otherwise report one team at a time, at
// apply time, after some of the run has already landed. A cycle in particular
// never reaches GitHub at all — it deadlocks the ordering gomgr applies teams
// in — so it has to be caught here.
func (r *Root) validateTeamHierarchy() error {
	bySlug := make(map[string]TeamConfig, len(r.Team))
	for _, t := range r.Team {
		bySlug[t.ResolvedSlug()] = t
	}

	parentOf := map[string]string{}
	for _, t := range r.Team {
		parent := t.ParentSlug()
		if parent == "" {
			continue
		}
		slug := t.ResolvedSlug()
		if parent == slug {
			return fmt.Errorf("team %q lists itself as its parent", t.Name)
		}
		pt, ok := bySlug[parent]
		if !ok {
			return fmt.Errorf("team %q names parent %q, which no team file defines", t.Name, t.Parents[0])
		}
		// GitHub refuses to nest a secret team in either direction, so both
		// ends of the relationship are checked from the child, which is the
		// only place that knows the pair.
		if t.Privacy == privacySecret {
			return fmt.Errorf("team %q is secret and cannot be nested under %q; GitHub does not allow secret teams in a hierarchy", t.Name, pt.Name)
		}
		if pt.Privacy == privacySecret {
			return fmt.Errorf("team %q is nested under %q, which is secret; GitHub does not allow secret teams in a hierarchy", t.Name, pt.Name)
		}
		parentOf[slug] = parent
	}

	for slug := range parentOf {
		seen := map[string]bool{slug: true}
		chain := []string{slug}
		for cur := parentOf[slug]; cur != ""; cur = parentOf[cur] {
			if seen[cur] {
				return fmt.Errorf("team hierarchy has a cycle: %s -> %s", strings.Join(chain, " -> "), cur)
			}
			seen[cur] = true
			chain = append(chain, cur)
		}
	}
	return nil
}

// Validate checks that the loaded configuration is semantically correct.
func (r *Root) Validate() error {
	validPrivacy := map[string]bool{"": true, privacyClosed: true, privacySecret: true}
	validNotificationSetting := map[string]bool{
		"": true, NotificationsEnabled: true, NotificationsDisabled: true,
	}
	validBaseRole := map[string]bool{"read": true, "triage": true, "write": true, "maintain": true, "admin": true}

	for _, t := range r.Team {
		if t.Name == "" {
			return fmt.Errorf("team name must not be empty")
		}
		if !validPrivacy[t.Privacy] {
			return fmt.Errorf("team %q has invalid privacy %q (must be closed or secret)", t.Name, t.Privacy)
		}
		if !validNotificationSetting[t.NotificationSetting] {
			return fmt.Errorf("team %q has invalid notification_setting %q (must be %s or %s)",
				t.Name, t.NotificationSetting, NotificationsEnabled, NotificationsDisabled)
		}
		for repo, val := range t.Repositories {
			if err := validateRepoName(repo); err != nil {
				return fmt.Errorf("team %q: %w", t.Name, err)
			}
			if m, ok := asStringMap(val); ok {
				if err := RejectUnknownRepoKeys(m); err != nil {
					return fmt.Errorf("team %q, repo %q: %w", t.Name, repo, err)
				}
			}
			rulesets, err := repoRulesets(val)
			if err != nil {
				return fmt.Errorf("team %q, repo %q: %w", t.Name, repo, err)
			}
			where := fmt.Sprintf("team %q, repo %q", t.Name, repo)
			if err := ValidateRulesets(ScopeRepo, where, rulesets); err != nil {
				return err
			}
			if err := validateRepoSettings(where, val); err != nil {
				return err
			}
			if err := validateRepoFiles(where, val); err != nil {
				return err
			}
			if err := validateRepoHashAlgorithm(where, val); err != nil {
				return err
			}
		}
		for _, u := range t.Maintainers {
			if err := validateUsername(u); err != nil {
				return fmt.Errorf("team %q maintainer: %w", t.Name, err)
			}
		}
		for _, u := range t.Members {
			if err := validateUsername(u); err != nil {
				return fmt.Errorf("team %q member: %w", t.Name, err)
			}
		}
		if len(t.Parents) > 1 {
			return fmt.Errorf("team %q lists %d parents; GitHub allows at most one", t.Name, len(t.Parents))
		}
	}
	if err := r.validateTeamHierarchy(); err != nil {
		return err
	}
	for _, cr := range r.Org.CustomRoles {
		if cr.Name == "" {
			return fmt.Errorf("custom role name must not be empty")
		}
		if !validBaseRole[cr.BaseRole] {
			return fmt.Errorf("custom role %q has invalid base_role %q (must be read|triage|write|maintain|admin)", cr.Name, cr.BaseRole)
		}
	}
	for _, u := range r.Org.Owners {
		if err := validateUsername(u); err != nil {
			return fmt.Errorf("org owner: %w", err)
		}
	}
	if err := ValidateRulesets(ScopeOrg, "org.yaml", r.Org.Rulesets); err != nil {
		return err
	}
	if err := r.Org.RepoDefaults.Validate("org.yaml repo_defaults"); err != nil {
		return err
	}
	if !ValidHashAlgorithm(r.App.DefaultHashAlgorithm) {
		return fmt.Errorf("app.yaml: invalid default_hash_algorithm %q (must be %s or %s)",
			r.App.DefaultHashAlgorithm, HashSHA1, HashSHA256)
	}
	if err := r.App.FileChanges.Validate(); err != nil {
		return err
	}
	if err := validateFileSpecs("app.files", r.App.Files); err != nil {
		return err
	}
	if err := r.validateRepoDefinitions(); err != nil {
		return err
	}
	return r.validateProvider()
}

// validateRepoDefinitions checks repos.yaml. The entries take the same shape as
// an advanced team entry and are held to the same rules, with one addition:
// permission is refused, because repos.yaml has no team for it to belong to.
func (r *Root) validateRepoDefinitions() error {
	for _, repo := range sortedRepoKeys(r.Repos) {
		val := r.Repos[repo]
		if err := validateRepoName(repo); err != nil {
			return fmt.Errorf("repos.yaml: %w", err)
		}
		m, ok := asStringMap(val)
		if !ok {
			return fmt.Errorf("repos.yaml: repo %q must be a mapping of settings, got %T", repo, val)
		}
		if err := RejectUnknownRepoKeys(m); err != nil {
			return fmt.Errorf("repos.yaml, repo %q: %w", repo, err)
		}
		if _, has := m["permission"]; has {
			return fmt.Errorf("repos.yaml, repo %q: permission belongs to a team, not to the repository — "+
				"declare it under `repositories:` in teams/<team>.yaml", repo)
		}
		rulesets, err := repoRulesets(val)
		if err != nil {
			return fmt.Errorf("repos.yaml, repo %q: %w", repo, err)
		}
		where := fmt.Sprintf("repos.yaml, repo %q", repo)
		if err := ValidateRulesets(ScopeRepo, where, rulesets); err != nil {
			return err
		}
		if err := validateRepoSettings(where, val); err != nil {
			return err
		}
		if err := validateRepoFiles(where, val); err != nil {
			return err
		}
		if err := validateRepoHashAlgorithm(where, val); err != nil {
			return err
		}
	}
	return nil
}

// validateRepoSettings checks the `settings:` block on one repository entry.
// The block is parsed again here rather than threaded through, because these
// entries are held as untyped YAML until the sync collects them, and a
// contradiction is worth naming at load time either way.
func validateRepoSettings(where string, val any) error {
	m, ok := asStringMap(val)
	if !ok {
		return nil
	}
	settings, err := ParseRepoSettings(m["settings"])
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	return settings.Validate(where)
}

// validateRepoFiles checks a repository's own `files:` block. Beyond the rules
// every file list is held to, `only:` is refused here: the entry is already
// attached to one repository, so a filter on top of that is either redundant or
// says the opposite of where it is written, and there is no reading of the
// second that is worth keeping.
func validateRepoFiles(where string, val any) error {
	files, err := RepoFileSpecs(val)
	if err != nil {
		return fmt.Errorf("%s: %w", where, err)
	}
	for i, f := range files {
		if len(f.Only) > 0 {
			return fmt.Errorf("%s files[%d] (%s): `only:` does not belong on a repository's own file — "+
				"the entry already applies to just this repository", where, i, f.Path)
		}
	}
	return validateFileSpecs(where+" files", files)
}

// sortedRepoKeys keeps validation errors stable across runs, since a map is
// walked in whatever order Go feels like.
func sortedRepoKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// RepoFileSpecs reads the `files:` block off a repository entry.
func RepoFileSpecs(val any) ([]FileSpec, error) {
	m, ok := asStringMap(val)
	if !ok {
		return nil, nil
	}
	raw, has := m["files"]
	if !has {
		return nil, nil
	}
	// Round-trip through YAML rather than hand-walking the map: FileSpec is a
	// plain struct and this keeps one definition of how it decodes.
	b, err := yaml.Marshal(raw)
	if err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	var specs []FileSpec
	if err := yaml.Unmarshal(b, &specs); err != nil {
		return nil, fmt.Errorf("files: %w", err)
	}
	return specs, nil
}

// repoRulesets pulls the `rulesets:` block out of a repository entry in
// teams/*.yaml. Repository entries are held as untyped YAML because they accept
// either a bare permission string or a settings map, so the block has to be
// fished out and decoded rather than unmarshaled into a struct directly.
func repoRulesets(val any) ([]RulesetConfig, error) {
	m, ok := asStringMap(val)
	if !ok {
		return nil, nil
	}
	raw, has := m["rulesets"]
	if !has {
		return nil, nil
	}
	return ParseRulesets(raw)
}

// asStringMap normalizes the two map shapes yaml.v3 can produce into one.
func asStringMap(v any) (map[string]any, bool) {
	switch m := v.(type) {
	case map[string]any:
		return m, true
	case map[any]any:
		out := make(map[string]any, len(m))
		for k, val := range m {
			out[fmt.Sprint(k)] = val
		}
		return out, true
	default:
		return nil, false
	}
}

// validateFileSpecs ensures every templated file has a path and content and
// that no two specs target the same path (which would make apply order
// ambiguous).
func validateFileSpecs(where string, files []FileSpec) error {
	seen := map[string]bool{}
	for i, f := range files {
		if strings.TrimSpace(f.Path) == "" {
			return fmt.Errorf("%s[%d]: path must not be empty", where, i)
		}
		if strings.TrimSpace(f.Content) == "" {
			return fmt.Errorf("%s[%d] (%s): content must not be empty", where, i, f.Path)
		}
		if seen[f.Path] {
			return fmt.Errorf("%s[%d]: duplicate path %q", where, i, f.Path)
		}
		seen[f.Path] = true
	}
	return nil
}

var validRepoName = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

func validateRepoName(name string) error {
	if len(name) == 0 || len(name) > 100 {
		return fmt.Errorf("repo name must be 1-100 characters: %q", name)
	}
	if !validRepoName.MatchString(name) {
		return fmt.Errorf("repo name contains invalid characters: %q", name)
	}
	if name == "." || name == ".." {
		return fmt.Errorf("repo name cannot be %q", name)
	}
	return nil
}

var validUsername = regexp.MustCompile(`^[a-zA-Z0-9]([a-zA-Z0-9-]*[a-zA-Z0-9])?$`)

func validateUsername(name string) error {
	if len(name) == 0 || len(name) > 39 {
		return fmt.Errorf("username must be 1-39 characters: %q", name)
	}
	if !validUsername.MatchString(name) {
		return fmt.Errorf("username contains invalid characters: %q", name)
	}
	if strings.Contains(name, "--") {
		return fmt.Errorf("username cannot contain consecutive hyphens: %q", name)
	}
	return nil
}

var validTeamSlug = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// ValidateCodeOwner checks that a CODEOWNERS entry is well-formed. Accepts
// bare usernames (octocat), explicit user refs (@octocat), and team refs
// (@org/team-slug). Emails are not yet supported.
func ValidateCodeOwner(co string) error {
	if co == "" {
		return fmt.Errorf("codeowner must not be empty")
	}
	if strings.ContainsAny(co, " \t\n\r") {
		return fmt.Errorf("codeowner contains whitespace: %q", co)
	}
	name := strings.TrimPrefix(co, "@")
	if strings.Contains(name, "/") {
		parts := strings.SplitN(name, "/", 2)
		if err := validateUsername(parts[0]); err != nil {
			return fmt.Errorf("codeowner %q: org segment: %w", co, err)
		}
		if parts[1] == "" || len(parts[1]) > 100 {
			return fmt.Errorf("codeowner %q: team slug must be 1-100 characters", co)
		}
		if !validTeamSlug.MatchString(parts[1]) {
			return fmt.Errorf("codeowner %q: team slug contains invalid characters", co)
		}
		return nil
	}
	if err := validateUsername(name); err != nil {
		return fmt.Errorf("codeowner %q: %w", co, err)
	}
	return nil
}

func BootstrapTeamYAML(path string, name string) error {
	t := TeamConfig{
		Name:         name,
		Maintainers:  []string{},
		Members:      []string{},
		Repositories: map[string]any{},
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	b, err := yaml.Marshal(t)
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
