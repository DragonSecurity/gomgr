package provider

import (
	"errors"
	"fmt"
	"testing"
)

type forgeError struct{ status int }

func (e *forgeError) Error() string { return fmt.Sprintf("status %d", e.status) }

func TestClassifyKeepsBothTheKindAndTheOriginal(t *testing.T) {
	err := fmt.Errorf("read team: %w", Classify(ErrNotFound, &forgeError{status: 404}))

	if !errors.Is(err, ErrNotFound) {
		t.Error("a classified error should match its kind")
	}
	if errors.Is(err, ErrAlreadyExists) {
		t.Error("a classified error should match only its own kind")
	}
	var fe *forgeError
	if !errors.As(err, &fe) || fe.status != 404 {
		t.Error("the forge's own error should stay reachable")
	}
	// Operators read these messages; classifying must not add to them.
	if err.Error() != "read team: status 404" {
		t.Errorf("message = %q", err)
	}
}

func TestClassifyNilIsNil(t *testing.T) {
	if err := Classify(ErrNotFound, nil); err != nil {
		t.Errorf("err = %v, want nil", err)
	}
}
