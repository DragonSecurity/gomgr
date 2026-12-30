package gh

import (
	"errors"
	"net/http"
	"strings"

	"github.com/google/go-github/v93/github"

	"github.com/DragonSecurity/gomgr/internal/provider"
)

const (
	errTermSHA            = "sha"
	errTermSHANotSupplied = "wasn't supplied"
	errTermRefExists      = "reference already exists"
	errTermNameExists     = "already exists"
)

// classifyNotFound marks a 404 as provider.ErrNotFound and returns anything
// else as it came.
func classifyNotFound(err error) error {
	if IsNotFound(err) {
		return provider.Classify(provider.ErrNotFound, err)
	}
	return err
}

// IsNotFound reports whether err is a GitHub 404 response.
func IsNotFound(err error) bool {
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

// isFileAlreadyExists reports whether a create was refused because the file is
// there. A repository created from a template can have files that a read a
// moment earlier did not show.
func isFileAlreadyExists(err error) bool {
	var ghErr *github.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	return (ghErr.Response.StatusCode == http.StatusUnprocessableEntity && containsErrorMessage(ghErr, errTermSHA, errTermSHANotSupplied)) ||
		(ghErr.Response.StatusCode == http.StatusConflict && containsErrorMessage(ghErr, errTermRefExists))
}

// isRepositoryEmpty reports whether err is GitHub saying the repository has no
// commits yet. A repository gomgr created moments earlier is exactly that. The
// git refs API reports it as 409 rather than 404 because the refs namespace
// does not exist at all, rather than the one ref being absent.
func isRepositoryEmpty(err error) bool {
	var ghErr *github.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	return ghErr.Response.StatusCode == http.StatusConflict &&
		strings.Contains(strings.ToLower(ghErr.Message), "empty")
}

// isRefAlreadyExists reports whether err is GitHub refusing to create a ref
// that another run created a moment ago.
func isRefAlreadyExists(err error) bool {
	var ghErr *github.ErrorResponse
	if !errors.As(err, &ghErr) || ghErr.Response == nil {
		return false
	}
	return containsErrorMessage(ghErr, errTermRefExists, errTermNameExists)
}

// containsErrorMessage checks if a GitHub ErrorResponse contains a specific error message
// in either the main Message field or in any of the individual Error messages in the Errors array.
func containsErrorMessage(ghErr *github.ErrorResponse, searchTerms ...string) bool {
	// Check main message (only if not empty)
	if ghErr.Message != "" {
		allFound := true
		for _, term := range searchTerms {
			if !strings.Contains(ghErr.Message, term) {
				allFound = false
				break
			}
		}
		if allFound {
			return true
		}
	}

	// Check individual errors in the Errors array
	for _, e := range ghErr.Errors {
		allFound := true
		for _, term := range searchTerms {
			if !strings.Contains(e.Message, term) {
				allFound = false
				break
			}
		}
		if allFound {
			return true
		}
	}

	return false
}
