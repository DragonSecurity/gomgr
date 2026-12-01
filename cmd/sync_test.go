package cmd

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/spf13/cobra"

	"github.com/DragonSecurity/gomgr/internal/util"
)

func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	fn()
	_ = w.Close()
	os.Stdout = old
	var buf bytes.Buffer
	_, _ = io.Copy(&buf, r)
	return buf.String()
}

var warnedPlan = util.Plan{
	Changes:  []util.Change{{Scope: "repo", Target: "legacy", Action: "archive"}},
	Warnings: []string{"Found 1 unmanaged repositories: [legacy]"},
}

// A sync without --dry is the one nobody reviewed a dry run for first, so it
// must show the warnings before applying, not drop them.
func TestReportAndApplyShowsWarningsBeforeApplying(t *testing.T) {
	const marker = "<apply ran>"
	var applyErr error
	out := captureStdout(t, func() {
		applyErr = reportAndApply(&cobra.Command{}, warnedPlan, false, false, func() error {
			fmt.Println(marker)
			return nil
		})
	})
	if applyErr != nil {
		t.Fatalf("apply path returned %v", applyErr)
	}
	warn := strings.Index(out, "unmanaged repositories: [legacy]")
	applied := strings.Index(out, marker)
	if applied < 0 {
		t.Fatalf("apply was not called on a non-dry run:\n%s", out)
	}
	if warn < 0 || warn > applied {
		t.Errorf("a non-dry run must print the plan's warnings before applying:\n%s", out)
	}
}

func TestReportAndApplyReturnsTheApplyError(t *testing.T) {
	want := errors.New("boom")
	var got error
	captureStdout(t, func() {
		got = reportAndApply(&cobra.Command{}, warnedPlan, false, false, func() error { return want })
	})
	if !errors.Is(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestReportAndApplyDryRunNeverApplies(t *testing.T) {
	var got error
	out := captureStdout(t, func() {
		got = reportAndApply(&cobra.Command{}, warnedPlan, true, true, func() error {
			t.Fatal("a dry run must not apply")
			return nil
		})
	})
	if !errors.Is(got, ErrPendingChanges) {
		t.Errorf("--dry --detailed-exitcode with changes: got %v, want ErrPendingChanges", got)
	}
	if !strings.Contains(out, "unmanaged repositories: [legacy]") {
		t.Errorf("a dry run still prints the warnings:\n%s", out)
	}
}
