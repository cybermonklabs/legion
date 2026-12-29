package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestOnlyTheBackwardMovePostsAReasonOnTheIssue(t *testing.T) {
	t.Parallel()
	const given = "the review's whole body, which must not reach the issue a second time"
	for _, trigger := range allWorkflowTriggers {
		got := moveReason(trigger, phase.Testing, phase.Implementing, claim.RoleTester, given)
		if trigger == TriggerBackward {
			want := "Legion moved this issue from testing back to implementing at the tester's request: " + given + "."
			if got != want {
				t.Fatalf("the backward move posts %q, want %q", got, want)
			}
			continue
		}
		if got != "" {
			t.Fatalf("a %s move posts %q on the issue, want nothing: the act that makes it is already on Dispatch", trigger, got)
		}
	}
}

func TestABackwardMoveNamesWhoAskedAndGivesTheirWords(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		from, to phase.Phase
		by       claim.Role
		reason   string
		want     string
	}{
		{phase.Accepting, phase.Implementing, claim.RoleArchitect, "the evidence does not cover the migration",
			"Legion moved this issue from accepting back to implementing at the architect's request: the evidence does not cover the migration."},
		{phase.Reviewing, phase.Planning, claim.RoleReviewer, "the plan names the wrong table.",
			"Legion moved this issue from reviewing back to planning at the reviewer's request: the plan names the wrong table."},
		{phase.Merging, phase.Testing, claim.RoleMerger, "  \n",
			"Legion moved this issue from merging back to testing at the merger's request, which gave no reason."},
		{phase.Step, phase.Implementing, "checker", "the build is broken",
			"Legion moved this issue from step back to implementing at the checker's request: the build is broken."},
	} {
		if got := moveReason(TriggerBackward, tc.from, tc.to, tc.by, tc.reason); got != tc.want {
			t.Fatalf("%s to %s by the %s with %q posts %q, want %q", tc.from, tc.to, tc.by, tc.reason, got, tc.want)
		}
	}
}
