package gh

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

func (c *Client) ReadFile(ctx context.Context, org, repo, path, branch string) (*provider.File, error) {
	file, _, resp, err := c.REST.Repositories.GetContents(ctx, org, repo, path,
		&github.RepositoryContentGetOptions{Ref: branch})
	if err != nil && (resp == nil || resp.StatusCode != http.StatusNotFound) {
		return nil, err
	}
	if file == nil {
		return nil, nil
	}
	content, err := file.GetContent()
	return provider.NewFile(file.GetSHA(), content, err), nil
}

func fileOptions(change provider.FileChange) *github.RepositoryContentFileOptions {
	return &github.RepositoryContentFileOptions{
		Message: new(change.Message),
		Content: change.Content,
		Branch:  new(change.Branch),
		SHA:     optionalString(change.SHA),
	}
}

func (c *Client) WriteFile(ctx context.Context, org, repo string, change provider.FileChange) error {
	if change.SHA != "" {
		_, _, err := c.REST.Repositories.UpdateFile(ctx, org, repo, change.Path, fileOptions(change))
		return classifyNotFound(err)
	}
	_, _, err := c.REST.Repositories.CreateFile(ctx, org, repo, change.Path, fileOptions(change))
	if isFileAlreadyExists(err) {
		return provider.Classify(provider.ErrAlreadyExists, err)
	}
	return classifyNotFound(err)
}

func (c *Client) DeleteFile(ctx context.Context, org, repo string, change provider.FileChange) error {
	_, _, err := c.REST.Repositories.DeleteFile(ctx, org, repo, change.Path, fileOptions(change))
	return classifyNotFound(err)
}

// EnsureBranch creates head from base when it is not already there. An existing
// branch is left alone: it usually carries an open pull request from an earlier
// run that this change should join.
func (c *Client) EnsureBranch(ctx context.Context, org, repo, base, head string) error {
	switch _, _, err := c.REST.Git.GetRef(ctx, org, repo, "refs/heads/"+head); {
	case err == nil:
		return nil
	case isRepositoryEmpty(err):
		return provider.Classify(provider.ErrRepositoryEmpty, err)
	case !IsNotFound(err):
		return fmt.Errorf("check branch %s on %s/%s: %w", head, org, repo, err)
	}

	baseRef, _, err := c.REST.Git.GetRef(ctx, org, repo, "refs/heads/"+base)
	switch {
	case isRepositoryEmpty(err):
		return provider.Classify(provider.ErrRepositoryEmpty, err)
	case err != nil:
		return fmt.Errorf("read branch %s on %s/%s: %w", base, org, repo, classifyNotFound(err))
	}
	_, _, err = c.REST.Git.CreateRef(ctx, org, repo, github.CreateRef{
		Ref: "refs/heads/" + head,
		SHA: baseRef.GetObject().GetSHA(),
	})
	if err != nil && !isRefAlreadyExists(err) {
		return fmt.Errorf("create branch %s on %s/%s: %w", head, org, repo, err)
	}
	return nil
}

func (c *Client) EnsurePullRequest(ctx context.Context, org, repo string, spec provider.PullRequestSpec) (*provider.PullRequest, error) {
	existing, _, err := c.REST.PullRequests.List(ctx, org, repo, &github.PullRequestListOptions{
		State: "open",
		Head:  org + ":" + spec.Head,
		Base:  spec.Base,
	})
	if err != nil {
		return nil, fmt.Errorf("list pull requests on %s/%s: %w", org, repo, err)
	}
	if len(existing) > 0 {
		return pullRequestFromGitHub(existing[0]), nil
	}

	pr, _, err := c.REST.PullRequests.Create(ctx, org, repo, github.CreatePullRequest{
		Title: new(spec.Title),
		Head:  spec.Head,
		Base:  spec.Base,
		Body:  new(spec.Body),
	})
	if err != nil {
		return nil, fmt.Errorf("open pull request on %s/%s: %w", org, repo, err)
	}
	return pullRequestFromGitHub(pr), nil
}

func pullRequestFromGitHub(pr *github.PullRequest) *provider.PullRequest {
	return &provider.PullRequest{Number: pr.GetNumber(), URL: pr.GetHTMLURL(), NodeID: pr.GetNodeID()}
}

// fileChangeMergeMethod is how gomgr's own pull requests merge.
//
// Not configurable, and squash rather than a merge commit because gomgr
// disables merge commits on the repositories it creates. Offering a choice here
// would let a configuration ask for a merge gomgr itself made impossible.
const fileChangeMergeMethod = "SQUASH"

// EnableAutoMerge asks GitHub to merge the pull request once its required
// checks pass. Auto-merge is only exposed through GraphQL.
func (c *Client) EnableAutoMerge(ctx context.Context, _, _ string, pr *provider.PullRequest) error {
	if pr.NodeID == "" {
		return errors.New("pull request has no node ID")
	}
	const mutation = `
mutation($pullRequestId: ID!, $mergeMethod: PullRequestMergeMethod!) {
  enablePullRequestAutoMerge(input: {pullRequestId: $pullRequestId, mergeMethod: $mergeMethod}) {
    clientMutationId
  }
}`
	return c.DoGraphQL(ctx, mutation, map[string]any{
		"pullRequestId": pr.NodeID,
		"mergeMethod":   fileChangeMergeMethod,
	}, nil)
}
