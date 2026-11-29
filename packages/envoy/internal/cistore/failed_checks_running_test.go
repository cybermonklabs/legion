package cistore

// From the acceptance of cybermonklabs/legion#6267. It pins a clause of c-ready that no test
// drove: a running or queued check, and a pending status, are no failed checks, so a pull request
// stays ready while its required checks run (spec R2).

import (
	"slices"
	"testing"
)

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
	if got, want := FailedChecks(s), []string{"lint"}; !slices.Equal(got, want) {
		t.Fatalf("FailedChecks = %v, want %v: a running, queued or pending check is no failure", got, want)
	}
}
