package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// HoldsStart is the outbox's own read of whether a start row is the work of the place its issue
// stands at: a start of the issue's phase holds, whichever role it starts and whether or not it
// hands that role a task, so the promotion's start of a mid-phase member's other roles comes back
// as the phase worker's start does; a start of a phase the issue has left, or of one it has not
// reached, holds no longer. The run is not its question: the outbox's fence before it finishes a
// row of an earlier generation, and the supervisor's judge reads the run again (PhaseHolds), so a
// start of the issue's phase on an earlier run holds here.
func TestHoldsStartHoldsAStartOfTheIssuesPhase(t *testing.T) {
	t.Parallel()
	atTesting := Issue{Key: "LEGION-208", Phase: phase.Testing, Generation: 3}
	for _, tc := range []struct {
		name  string
		start SuperviseRequest
		want  bool
	}{
		{name: "the phase worker's start of the issue's phase and run",
			start: SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 3, Task: "Test LEGION-208."}, want: true},
		{name: "a start that brings back a role of the issue's phase and hands it nothing",
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Testing, Generation: 3}, want: true},
		{name: "a start of a phase the issue has left",
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 3, Task: "Implement LEGION-208."}, want: false},
		{name: "a start of a phase the issue has not reached",
			start: SuperviseRequest{Op: "start", Role: claim.RoleReviewer, Phase: phase.Reviewing, Generation: 3, Task: "Review LEGION-208."}, want: false},
		{name: "a start of the issue's phase on an earlier run",
			start: SuperviseRequest{Op: "start", Role: claim.RoleTester, Phase: phase.Testing, Generation: 2, Task: "Test LEGION-208."}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := atTesting.HoldsStart(tc.start); got != tc.want {
				t.Fatalf("HoldsStart of %s's start of %s on run %d, the issue at %s on run %d = %t, want %t",
					tc.start.Role, tc.start.Phase, tc.start.Generation, atTesting.Phase, atTesting.Generation, got, tc.want)
			}
		})
	}
	t.Run("a fix's start is fenced by its actual running number", func(t *testing.T) {
		withFix := atTesting
		withFix.RunningFix = 3
		start := SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Implementing, Generation: 3, Fix: 3}
		if !withFix.HoldsStart(start) {
			t.Fatal("the current fix's start was dropped because the issue stands at testing")
		}
		start.Fix = 2
		if withFix.HoldsStart(start) {
			t.Fatal("an older fix's start still holds while fix 3 runs")
		}
	})
}
