package sync

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/DragonSecurity/gomgr/internal/provider"
	"github.com/DragonSecurity/gomgr/internal/util"
)

// scopeRepoFilePR is the change scope for a file that has to reach its branch
// through a pull request rather than a direct commit.
const scopeRepoFilePR = "repo-file-pr"

// applyRepoFilePullRequest lands one file change through a branch and a pull
// request, because a ruleset the configuration declares would reject a direct
// push to the target branch.
//
// One head branch is reused per repository, so several files in the same sync
// become several commits on one pull request rather than one pull request each.
// The change marked "final" is the one that turns auto-merge on, so GitHub
// cannot merge the pull request while gomgr is still adding commits to it.
//
// Auto-merge is always requested; it is not a setting. gomgr already decides
// merge behavior where it belongs — at repository creation, alongside
// visibility — and asking GitHub to merge is what keeps sync unattended without
// gomgr merging past a rule itself.
func applyRepoFilePullRequest(ctx context.Context, c provider.Provider, ch util.Change) error {
	d, err := extractDetails(ch)
	if err != nil {
		return err
	}
	org := detailString(d, "org")
	repo := detailString(d, "repo")
	path := detailString(d, "path")
	content := []byte(detailString(d, "content"))
	message := detailString(d, "message")
	base := detailString(d, "branch")
	head := detailString(d, "head_branch")

	switch err := c.EnsureBranch(ctx, org, repo, base, head); {
	case errors.Is(err, provider.ErrRepositoryEmpty):
		// A repository with no commits has no branch to open a pull request
		// against. The first write creates the default branch rather than
		// advancing it, so a rule about how that branch may be advanced has
		// nothing to say about it yet — and there is no other way to seed the
		// repository. Later syncs find a branch and take the usual route.
		util.Infof("%s/%s is empty; writing %s directly to create %s", org, repo, path, base)
		return applyRepoFileEnsure(ctx, c, ch)
	case err != nil:
		return err
	}
	if err := writeFileOnBranch(ctx, c, org, repo, path, head, message, content); err != nil {
		return err
	}

	title, body := splitCommitMessage(message)
	pr, err := c.EnsurePullRequest(ctx, org, repo, provider.PullRequestSpec{
		Base: base, Head: head, Title: title, Body: body,
	})
	if err != nil {
		return err
	}

	if detailBool(d, "final") {
		if err := c.EnableAutoMerge(ctx, org, repo, pr); err != nil {
			// Auto-merge is a repository setting and can also be refused when a
			// branch has no required checks to wait for. Neither is a reason to
			// fail the sync: the pull request exists and carries the change.
			util.Warnf("%s/%s PR #%d: could not enable auto-merge (%v); the pull request is open and waiting",
				org, repo, pr.Number, err)
		}
	}
	util.Infof("%s/%s PR #%d: %s", org, repo, pr.Number, pr.URL)
	return nil
}

// writeFileOnBranch creates or updates the file on the head branch, and does
// nothing when the branch already carries the wanted content — a sync that has
// already pushed this change should not add an empty commit on the next run.
func writeFileOnBranch(ctx context.Context, c provider.Provider, org, repo, path, branch, message string, content []byte) error {
	file, err := c.ReadFile(ctx, org, repo, path, branch)
	if err != nil {
		return fmt.Errorf("read %s/%s:%s on %s: %w", org, repo, path, branch, err)
	}

	change := provider.FileChange{Path: path, Branch: branch, Message: message, Content: content}
	if file == nil {
		if err := c.WriteFile(ctx, org, repo, change); err != nil {
			return fmt.Errorf("create %s on %s/%s@%s: %w", path, org, repo, branch, err)
		}
		return nil
	}

	current, err := file.Content()
	if err != nil {
		return fmt.Errorf("decode %s on %s/%s@%s: %w", path, org, repo, branch, err)
	}
	if current == string(content) {
		return nil
	}
	change.SHA = file.SHA
	if err := c.WriteFile(ctx, org, repo, change); err != nil {
		return fmt.Errorf("update %s on %s/%s@%s: %w", path, org, repo, branch, err)
	}
	return nil
}

// splitCommitMessage turns a commit message into a pull request title and body.
// The subject becomes the title; the rest, sign-off trailer included, becomes
// the body, so the merge commit still carries the trailer a DCO rule wants.
func splitCommitMessage(message string) (title, body string) {
	subject, rest, found := strings.Cut(message, "\n")
	title = strings.TrimSpace(subject)
	if title == "" {
		title = "chore: sync managed files"
	}
	if !found {
		return title, "Opened by gomgr to apply managed file content.\n"
	}
	return title, "Opened by gomgr to apply managed file content.\n\n" + strings.TrimSpace(rest) + "\n"
}
