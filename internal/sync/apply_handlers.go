package sync

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/gh"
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

func applyTeamCreate(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	name := detailString(d, "name")
	var privacyPtr, descPtr *string
	if pv := detailString(d, "privacy"); pv != "" {
		privacyPtr = new(pv)
	}
	if dv := detailString(d, "description"); dv != "" {
		descPtr = new(dv)
	}
	newTeam := github.CreateTeamRequest{Name: name, Privacy: privacyPtr, Description: descPtr}
	if nv := detailString(d, "notification_setting"); nv != "" {
		newTeam.NotificationSetting = new(nv)
	}
	// The plan names the parent by slug, because at plan time the parent may
	// not exist yet and so has no ID to name it by. hierarchyOrder guarantees
	// it has been created by the time this runs.
	if parent := detailString(d, "parent"); parent != "" {
		id, err := parentTeamID(ctx, c, org, parent)
		if err != nil {
			return fmt.Errorf("create team %q: %w", name, err)
		}
		newTeam.ParentTeamID = new(id)
	}
	_, _, err = c.REST.Teams.CreateTeam(ctx, org, newTeam)
	if err != nil {
		return fmt.Errorf("create team %q: %w", name, err)
	}
	return nil
}

// parentTeamID resolves a team slug to the numeric ID the team endpoints want
// for a parent.
func parentTeamID(ctx context.Context, c *gh.Client, org, slug string) (int64, error) {
	team, _, err := c.REST.Teams.GetTeamBySlug(ctx, org, slug)
	if err != nil {
		return 0, fmt.Errorf("resolve parent team %q: %w", slug, err)
	}
	if team.GetID() == 0 {
		return 0, fmt.Errorf("resolve parent team %q: GitHub returned no team ID", slug)
	}
	return team.GetID(), nil
}

func applyTeamUpdate(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	name := detailString(d, "name")
	newTeam := github.UpdateTeamRequest{Name: new(name)}
	// Presence of the key, not truthiness of the value. planTeams only includes
	// "description" when it differs, so an empty one means "clear it" — and
	// skipping it left the planner detecting a removal the apply never sent,
	// re-planning the same change on every run while the description stayed.
	if dv, ok := d["description"]; ok {
		newTeam.Description = new(fmt.Sprint(dv))
	}
	if pv := detailString(d, "privacy"); pv != "" {
		newTeam.Privacy = new(pv)
	}
	if nv := detailString(d, "notification_setting"); nv != "" {
		newTeam.NotificationSetting = new(nv)
	}
	// parent_team_id carries omitempty, so leaving it nil preserves whatever
	// nesting the team already has. Clearing one takes RemoveParentTeam, whose
	// marshaller sends an explicit null instead, which is why the planner
	// distinguishes the two.
	newTeam.RemoveParentTeam = detailBool(d, "remove_parent")
	if parent := detailString(d, "parent"); parent != "" && !newTeam.RemoveParentTeam {
		id, err := parentTeamID(ctx, c, org, parent)
		if err != nil {
			return fmt.Errorf("update team %q: %w", slug, err)
		}
		newTeam.ParentTeamID = new(id)
	}
	_, _, err = c.REST.Teams.UpdateTeamBySlug(ctx, org, slug, newTeam)
	if err != nil {
		return fmt.Errorf("update team %q: %w", slug, err)
	}
	return nil
}

func applyTeamDelete(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	_, err = c.REST.Teams.DeleteTeamBySlug(ctx, org, slug)
	if err != nil {
		return fmt.Errorf("delete team %q in org %q: %w", slug, org, err)
	}
	return nil
}

func applyTeamMemberEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, ok := ch.Details.(teamMemberChange)
	if !ok {
		return fmt.Errorf("invalid details for team-member:ensure: expected teamMemberChange, got %T", ch.Details)
	}
	_, _, err := c.REST.Teams.AddTeamMembershipBySlug(ctx, d.Org, d.Slug, d.User, github.AddTeamMembershipRequest{Role: optionalString(d.Role)})
	if err != nil {
		return fmt.Errorf("add %q as %q to %q in org %q: %w", d.User, d.Role, d.Slug, d.Org, err)
	}
	return nil
}

func applyRepoEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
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

		_, _, err := c.REST.Repositories.CreateFromTemplate(ctx, templateOrg, templateRepo, github.TemplateRepoRequest{
			Name:    name,
			Owner:   new(org),
			Private: new(private),
		})
		if err != nil {
			if !isRepoAlreadyExists(err) {
				return fmt.Errorf("create repo %s/%s from template %s/%s: %w", org, name, templateOrg, templateRepo, err)
			}
			// already exists race — ignore
		}
	} else {
		repo := github.CreateRepositoryRequest{
			Name:                name,
			Private:             new(private),
			IsTemplate:          new(isTemplate),
			AllowAutoMerge:      new(true),
			AllowMergeCommit:    new(false),
			DeleteBranchOnMerge: new(true),
			HasIssues:           new(true),
		}
		if visibility != "" {
			repo.Visibility = new(visibility)
		}
		err := createOrgRepo(ctx, c, org, repo, detailString(d, "hash_algorithm"))
		if err != nil {
			if !isRepoAlreadyExists(err) {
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

func applyTeamRepoGrant(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	slug := detailString(d, "slug")
	repo := detailString(d, "repo")
	perm := normalizePermission(detailString(d, "permission"))

	attempts := len(teamRepoGrantRetryDelays) + 1
	for attempt := 0; attempt < attempts; attempt++ {
		_, err = c.REST.Teams.AddTeamRepoBySlug(ctx, org, slug, org, repo, github.AddTeamRepoRequest{Permission: optionalString(perm)})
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

// isNotFound reports whether err is a GitHub 404 response.
func isNotFound(err error) bool {
	var ghErr *github.ErrorResponse
	return errors.As(err, &ghErr) && ghErr.Response != nil && ghErr.Response.StatusCode == http.StatusNotFound
}

// isRepoAlreadyExists reports whether err is a GitHub 422 indicating the
// repository name is already taken. GitHub returns 422 for many other create
// failures too (invalid name, org policy, disabled repo creation), so we must
// match on the message rather than swallowing every 422 — otherwise a genuine
// create failure is reported as success and later repo-scoped changes fail with
// a confusing 404 against a repo that was never created.
func isRepoAlreadyExists(err error) bool {
	var ghErr *github.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil || ghErr.Response.StatusCode != http.StatusUnprocessableEntity {
		return false
	}
	return containsErrorMessage(ghErr, errTermNameExists)
}

func applyRepoFileEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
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
	file, _, resp, err := c.REST.Repositories.GetContents(ctx, org, repo, path, &github.RepositoryContentGetOptions{Ref: branch})
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("check %s/%s:%s: %w", org, repo, path, err)
	}
	if file == nil {
		_, _, err := c.REST.Repositories.CreateFile(ctx, org, repo, path, &github.RepositoryContentFileOptions{
			Message: new(message),
			Content: content,
			Branch:  new(branch),
		})
		if err != nil {
			// Handle race condition: If repository was created from template,
			// files may exist even though GetContents returned nil.
			var ghErr *github.ErrorResponse
			if errors.As(err, &ghErr) && ghErr.Response != nil {
				isRaceCondition := (ghErr.Response.StatusCode == 422 && containsErrorMessage(ghErr, errTermSHA, errTermSHANotSupplied)) ||
					(ghErr.Response.StatusCode == 409 && containsErrorMessage(ghErr, errTermRefExists))

				if !isRaceCondition {
					return fmt.Errorf("create file %s in %s/%s: %w", path, org, repo, err)
				}
				// File already exists (likely from template), which is what we want - skip error
			} else {
				return fmt.Errorf("create file %s in %s/%s: %w", path, org, repo, err)
			}
		}
		return nil
	}
	if !reconcile {
		return nil
	}
	current, err := file.GetContent()
	if err != nil {
		return fmt.Errorf("decode existing %s in %s/%s: %w", path, org, repo, err)
	}
	if current == string(content) {
		return nil
	}
	_, _, err = c.REST.Repositories.UpdateFile(ctx, org, repo, path, &github.RepositoryContentFileOptions{
		Message: new(message),
		Content: content,
		Branch:  new(branch),
		SHA:     new(file.GetSHA()),
	})
	if err != nil {
		return fmt.Errorf("update file %s in %s/%s: %w", path, org, repo, err)
	}
	return nil
}

func applyRepoFileDelete(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	path := detailString(d, "path")
	message := detailString(d, "message")
	branch := detailString(d, "branch")
	file, _, resp, err := c.REST.Repositories.GetContents(ctx, org, repo, path, &github.RepositoryContentGetOptions{Ref: branch})
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return fmt.Errorf("check %s/%s:%s: %w", org, repo, path, err)
	}
	if file == nil {
		return nil
	}
	_, _, err = c.REST.Repositories.DeleteFile(ctx, org, repo, path, &github.RepositoryContentFileOptions{
		Message: new(message),
		Branch:  new(branch),
		SHA:     new(file.GetSHA()),
	})
	if err != nil {
		return fmt.Errorf("delete file %s in %s/%s: %w", path, org, repo, err)
	}
	return nil
}

func applyRepoTopicsEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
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

	_, _, err = c.REST.Repositories.ReplaceAllTopics(ctx, org, repo, topicsRaw)
	if err != nil {
		return fmt.Errorf("set topics on %s/%s: %w", org, repo, err)
	}
	return nil
}

func applyRepoTemplateEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	_, _, err = c.REST.Repositories.Edit(ctx, org, repo, &github.Repository{
		IsTemplate: new(true),
	})
	if err != nil {
		return fmt.Errorf("mark repo %s/%s as template: %w", org, repo, err)
	}
	return nil
}

func applyRepoPinEnsure(_ context.Context, _ *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")

	util.Warnf("Skipping pin for %s/%s: GitHub API does not support pinning to organization profiles", org, repo)
	return nil
}

func applyRepoDelete(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	_, err = c.REST.Repositories.Delete(ctx, org, repo)
	if err != nil {
		return fmt.Errorf("delete repo %q in org %q: %w", repo, org, err)
	}
	return nil
}

// applyOrgOwnerEnsure promotes a login to organization owner. The same endpoint
// invites someone who is not yet a member, which is what makes an owner list
// usable to bootstrap an org rather than only to describe one.
func applyOrgOwnerEnsure(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	_, _, err = c.REST.Organizations.EditOrgMembership(ctx, user, org, &github.Membership{
		Role: new(orgRoleAdmin),
	})
	if err != nil {
		return fmt.Errorf("make %q an owner of org %q: %w", user, org, err)
	}
	return nil
}

// applyOrgOwnerRemove drops an owner to plain member. It does not remove them
// from the organization: losing admin and losing the account's access are
// different decisions, and RemoveMembersWithoutTeam is where the second one is
// made.
func applyOrgOwnerRemove(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	_, _, err = c.REST.Organizations.EditOrgMembership(ctx, user, org, &github.Membership{
		Role: new(orgRoleMember),
	})
	if err != nil {
		return fmt.Errorf("demote owner %q of org %q to member: %w", user, org, err)
	}
	return nil
}

// applyRepoCollaboratorRemove revokes one direct grant on one repository. Team
// membership and the organization's default repository permission are unaffected
// — this removes only the grant that was attached to the person by hand.
func applyRepoCollaboratorRemove(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	user := detailString(d, "user")
	_, err = c.REST.Repositories.RemoveCollaborator(ctx, org, repo, user)
	if err != nil {
		return fmt.Errorf("revoke direct access of %q on %s/%s: %w", user, org, repo, err)
	}
	return nil
}

func applyOrgMemberRemove(ctx context.Context, c *gh.Client, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	user := detailString(d, "user")
	_, err = c.REST.Organizations.RemoveOrgMembership(ctx, user, org)
	if err != nil {
		return fmt.Errorf("remove member %q from org %q: %w", user, org, err)
	}
	return nil
}

func normalizePermission(p string) string {
	switch strings.ToLower(p) {
	case permRead, permPull:
		return permPull
	case permTriage:
		return permTriage
	case "write", permPush:
		return permPush
	case permMaintain:
		return permMaintain
	case permAdmin:
		return permAdmin
	default:
		return p
	}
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
