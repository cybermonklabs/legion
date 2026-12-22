package main

import (
	"os"
	"testing"
)

// skipOutsideCI skips a row that cannot make its state here, as for root, for a process in one
// group alone, or for a system with no /dev/full or no bash on PATH, with its reason, and fails it
// with the reason in a CI job (GITHUB_ACTIONS is "true"), where each row makes its state: so the
// job passes only when each row ran, and a job whose runner loses a tool or a right fails.
func skipOutsideCI(t *testing.T, reason string) {
	t.Helper()
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("the CI job runs each row, and this one cannot make its state here: %s", reason)
		return
	}
	t.Skip(reason)
}
