package sync

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

// extractDetails performs a safe type assertion on ch.Details to map[string]any.
func extractDetails(ch util.Change) (map[string]any, error) {
	d, ok := ch.Details.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("invalid details for %s:%s: expected map[string]any, got %T", ch.Scope, ch.Action, ch.Details)
	}
	return d, nil
}

func detailString(d map[string]any, key string) string {
	if v, ok := d[key]; ok {
		if s, ok := v.(string); ok {
			return s
		}
		return fmt.Sprint(v)
	}
	return ""
}

func detailBool(d map[string]any, key string) bool {
	if v, ok := d[key]; ok {
		if b, ok := v.(bool); ok {
			return b
		}
		return fmt.Sprint(v) == "true"
	}
	return false
}

func applyTeamCreate(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	name := detailString(d, "name")
	// The plan names the parent by slug, because at plan time the parent may
	// not exist yet and so has no ID to name it by. hierarchyOrder guarantees
	// it has been created by the time this runs.
	err = c.CreateTeam(ctx, org, provider.TeamSpec{
		Name:                name,
		Description:         detailString(d, "description"),
		Privacy:             detailString(d, "privacy"),
		NotificationSetting: detailString(d, "notification_setting"),
		Parent:              detailString(d, "parent"),
	})
	if err != nil {
		return fmt.Errorf("create team %q: %w", name, err)
	}
	return nil
}

func applyTeamUpdate(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	patch := provider.TeamPatch{
		Name:                detailString(d, "name"),
		Privacy:             detailString(d, "privacy"),
		NotificationSetting: detailString(d, "notification_setting"),
		Parent:              detailString(d, "parent"),
		RemoveParent:        detailBool(d, "remove_parent"),
	}
	// Presence of the key, not truthiness of the value. planTeams only includes
	// "description" when it differs, so an empty one means "clear it" — and
	// skipping it left the planner detecting a removal the apply never sent,
	// re-planning the same change on every run while the description stayed.
	if dv, ok := d["description"]; ok {
		patch.Description = new(fmt.Sprint(dv))
	}
	if err := c.UpdateTeam(ctx, org, slug, patch); err != nil {
		return fmt.Errorf("update team %q: %w", slug, err)
	}
	return nil
}

func applyTeamDelete(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	err = c.DeleteTeam(ctx, org, slug)
	if err != nil {
		return fmt.Errorf("delete team %q in org %q: %w", slug, org, err)
	}
	return nil
}

func applyTeamMemberEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, ok := ch.Details.(teamMemberChange)
	if !ok {
		return fmt.Errorf("invalid details for team-member:ensure: expected teamMemberChange, got %T", ch.Details)
	}
	err := c.EnsureTeamMember(ctx, d.Org, d.Slug, d.User, d.Role)
	if err != nil {
		return fmt.Errorf("add %q as %q to %q in org %q: %w", d.User, d.Role, d.Slug, d.Org, err)
	}
	return nil
}

func applyRepoEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	name := detailString(d, "name")
	visibility := detailString(d, "visibility")

	// visibility wins over the legacy private flag; falling back to
	// private=true if neither is set preserves the pre-Files behavior.
	private := true
	switch visibility {
	case visPublic, visInternal:
		private = false
	case visPrivate:
		private = true
	case "":
		if v, ok := d["private"]; ok {
			if b, isBool := v.(bool); isBool {
				private = b
			} else {
				private = fmt.Sprint(v) != "false"
			}
		}
	}
	isTemplate := detailBool(d, "template")

	// Check if this repo should be created from a template
	if templateRef := detailString(d, "from"); templateRef != "" {
		templateOrg, templateRepo := parseTemplateRef(templateRef, org)

		err := c.CreateRepoFromTemplate(ctx, org, templateOrg, templateRepo, provider.RepoSpec{
			Name:    name,
			Private: private,
		})
		if err != nil {
			if !errors.Is(err, provider.ErrAlreadyExists) {
				return fmt.Errorf("create repo %s/%s from template %s/%s: %w", org, name, templateOrg, templateRepo, err)
			}
			// already exists race — ignore
		}
	} else {
		err := c.CreateRepo(ctx, org, provider.RepoSpec{
			Name:          name,
			Private:       private,
			Template:      isTemplate,
			Visibility:    visibility,
			HashAlgorithm: detailString(d, "hash_algorithm"),
			Settings: map[string]bool{
				provider.SettingAllowAutoMerge:      true,
				provider.SettingAllowMergeCommit:    false,
				provider.SettingDeleteBranchOnMerge: true,
			},
		})
		if err != nil {
			if !errors.Is(err, provider.ErrAlreadyExists) {
				return fmt.Errorf("create repo %s/%s: %w", org, name, err)
			}
			// already exists race — ignore
		}
	}
	return nil
}

// teamRepoGrantRetryDelays controls the backoff between retries when granting a
// team access to a repository returns 404. A repo created earlier in the same
// sync run may not yet be visible to the team-grant endpoint because of GitHub's
// eventual consistency, so we retry a bounded number of times. The generic retry
// transport intentionally never retries 404s (they are usually real), so the
// retry has to live here where the "repo was just created" context is known.
// Declared as a var so tests can shorten or disable the waits.
var teamRepoGrantRetryDelays = []time.Duration{
	500 * time.Millisecond,
	1 * time.Second,
	2 * time.Second,
	4 * time.Second,
}

func applyTeamRepoGrant(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	repo := detailString(d, "repo")
	perm := provider.NormalizePermission(detailString(d, "permission"))

	attempts := len(teamRepoGrantRetryDelays) + 1
	for attempt := 0; attempt < attempts; attempt++ {
		err = c.GrantTeamRepo(ctx, org, slug, repo, perm)
		if err == nil {
			return nil
		}
		// Only a 404 is worth retrying, and only if attempts remain: it signals
		// the newly created repo (or team) has not propagated yet. Any other
		// error is surfaced immediately.
		if !isNotFound(err) || attempt == attempts-1 {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(teamRepoGrantRetryDelays[attempt]):
		}
	}
	return fmt.Errorf("grant %q on %s/%s to %q: %w", perm, org, repo, slug, err)
}

// isNotFound reports whether err says the thing asked for does not exist.
func isNotFound(err error) bool { return errors.Is(err, provider.ErrNotFound) }

func applyRepoFileEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	path := detailString(d, "path")
	content := []byte(detailString(d, "content"))
	message := detailString(d, "message")
	branch := detailString(d, "branch")
	reconcile := detailBool(d, "reconcile")
	file, err := c.ReadFile(ctx, org, repo, path, branch)
	if err != nil {
		return fmt.Errorf("check %s/%s:%s: %w", org, repo, path, err)
	}
	change := provider.FileChange{Path: path, Branch: branch, Message: message, Content: content}
	if file == nil {
		// A repository created from a template can already have the file even
		// though the read did not show it, which is what we want.
		err := c.WriteFile(ctx, org, repo, change)
		if err != nil && !errors.Is(err, provider.ErrAlreadyExists) {
			return fmt.Errorf("create file %s in %s/%s: %w", path, org, repo, err)
		}
		return nil
	}
	if !reconcile {
		return nil
	}
	current, err := file.Content()
	if err != nil {
		return fmt.Errorf("decode existing %s in %s/%s: %w", path, org, repo, err)
	}
	if current == string(content) {
		return nil
	}
	change.SHA = file.SHA
	if err := c.WriteFile(ctx, org, repo, change); err != nil {
		return fmt.Errorf("update file %s in %s/%s: %w", path, org, repo, err)
	}
	return nil
}

func applyRepoFileDelete(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	path := detailString(d, "path")
	message := detailString(d, "message")
	branch := detailString(d, "branch")
	file, err := c.ReadFile(ctx, org, repo, path, branch)
	if err != nil {
		return fmt.Errorf("check %s/%s:%s: %w", org, repo, path, err)
	}
	if file == nil {
		return nil
	}
	err = c.DeleteFile(ctx, org, repo, provider.FileChange{
		Path: path, Branch: branch, Message: message, SHA: file.SHA,
	})
	if err != nil {
		return fmt.Errorf("delete file %s in %s/%s: %w", path, org, repo, err)
	}
	return nil
}

func applyRepoTopicsEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	// Handle topics - may come as []string or []any from planning
	var topicsRaw []string
	if v, ok := d["topics"]; ok {
		switch topics := v.(type) {
		case []string:
			topicsRaw = topics
		case []any:
			for _, t := range topics {
				if tStr, ok := t.(string); ok {
					topicsRaw = append(topicsRaw, tStr)
				}
			}
		default:
			return fmt.Errorf("invalid type for topics for %s/%s: %T", org, repo, v)
		}
	}

	err = c.SetTopics(ctx, org, repo, topicsRaw)
	if err != nil {
		return fmt.Errorf("set topics on %s/%s: %w", org, repo, err)
	}
	return nil
}

func applyRepoTemplateEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	_, err = c.UpdateRepo(ctx, org, repo, provider.RepoPatch{Template: new(true)})
	if err != nil {
		return fmt.Errorf("mark repo %s/%s as template: %w", org, repo, err)
	}
	return nil
}

func applyRepoPinEnsure(_ context.Context, _ provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	util.Warnf("Skipping pin for %s/%s: GitHub API does not support pinning to organization profiles", org, repo)
	return nil
}

func applyRepoDelete(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	err = c.DeleteRepo(ctx, org, repo)
	if err != nil {
		return fmt.Errorf("delete repo %q in org %q: %w", repo, org, err)
	}
	return nil
}

// applyOrgOwnerEnsure promotes a login to organization owner. The same endpoint
// invites someone who is not yet a member, which is what makes an owner list
// usable to bootstrap an org rather than only to describe one.
func applyOrgOwnerEnsure(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	err = c.SetOrgRole(ctx, org, user, provider.OrgRoleAdmin)
	if err != nil {
		return fmt.Errorf("make %q an owner of org %q: %w", user, org, err)
	}
	return nil
}

// applyOrgOwnerRemove drops an owner to plain member. It does not remove them
// from the organization: losing admin and losing the account's access are
// different decisions, and RemoveMembersWithoutTeam is where the second one is
// made.
func applyOrgOwnerRemove(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	err = c.SetOrgRole(ctx, org, user, provider.OrgRoleMember)
	if err != nil {
		return fmt.Errorf("demote owner %q of org %q to member: %w", user, org, err)
	}
	return nil
}

// applyRepoCollaboratorRemove revokes one direct grant on one repository. Team
// membership and the organization's default repository permission are unaffected
// — this removes only the grant that was attached to the person by hand.
func applyRepoCollaboratorRemove(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	user := detailString(d, "user")
	err = c.RemoveCollaborator(ctx, org, repo, user)
	if err != nil {
		return fmt.Errorf("revoke direct access of %q on %s/%s: %w", user, org, repo, err)
	}
	return nil
}

func applyOrgMemberRemove(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	err = c.RemoveOrgMember(ctx, org, user)
	if err != nil {
		return fmt.Errorf("remove member %q from org %q: %w", user, org, err)
	}
	return nil
}
