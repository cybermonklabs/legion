package cistore

import (
	"slices"
	"testing"
)

// A running, queued or waiting check, and a pending status, are no failed checks, so a pull
// request stays ready while its required checks run.
func TestFailedChecksLeavesOutRunningAndQueuedChecks(t *testing.T) {
	t.Parallel()
	s := State{
		Checks: map[string]Check{
			"ci-ok":    {Status: "in_progress"},
			"pr-title": {Status: "queued"},
			"CodeQL":   {Status: "waiting"},
			"lint":     {Status: "completed", Conclusion: "failure"},
		},
		Statuses: map[string]Status{"legacy": {State: "pending"}},
	}
	if got, want := SummaryOf(s, true).FailedChecks(), []string{"lint"}; !slices.Equal(got, want) {
		t.Fatalf("FailedChecks = %v, want %v: a running, queued or pending check is no failure", got, want)
	}
}
