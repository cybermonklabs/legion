package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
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
}

// A start of the phase a hold is from is not the work of the place its issue stands at: the hold
// holds the step that runs there (Issue.HoldsStep), whether that step is the one step of a run
// with no plan rows, the step of a plan's one task whose row still runs at that place under a hold
// the release before wrote on the issue alone (workflow's heldBefore), or a task's own retro or
// merge, held at it, while another task's retro or merge stands the issue in that phase. So the
// outbox finishes a start of that retro or merge unrun, and the supervisor drops its task, while
// the task waits for its owner's retry or escalation. A retro beside another task, which stands
// held at its implementer's step, is no step of the phase the hold is from, and its start holds;
// so does the start of the other task's merge beside a held one. The fault it catches is such a
// step read as unheld, which PhaseHolds then counts as a retro or merge beside another task (its
// control: the step's own Held alone, under which the first four rows fail), and a start of a
// held task read on the phase the issue stands in for another task (its control: PhaseHolds
// reading no plan task, under which the rows of a held merge and a held retro beside another
// task's fail).
func TestHoldsStartHoldsNoStartOfThePhaseAHoldIsFrom(t *testing.T) {
	t.Parallel()
	held := func(from phase.Phase, planned bool, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: "LEGION-208", Phase: phase.Held, Hold: &Hold{From: from}, Generation: 3}
		issue.Running = RunningOf(issue, planned, rows)
		return issue
	}
	standing := func(at phase.Phase, rows ...pods.RunningRow) Issue {
		issue := Issue{Key: "LEGION-208", Phase: at, Generation: 3}
		issue.Running = RunningOf(issue, true, rows)
		return issue
	}
	for _, tc := range []struct {
		name  string
		issue Issue
		start SuperviseRequest
		want  bool
	}{
		{name: "a run with no plan rows held from retro", issue: held(phase.Retro, false),
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, Generation: 3}},
		{name: "a run with no plan rows held from merging", issue: held(phase.Merging, false),
			start: SuperviseRequest{Op: "start", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 3}},
		{name: "a plan of one task held on the issue alone from retro while its task's row runs there",
			issue: held(phase.Retro, true, pods.RunningRow{Task: "a", Kind: PlaceRetro}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, Generation: 3}},
		{name: "a plan of one task held on the issue alone from merging while its task's row runs there",
			issue: held(phase.Merging, true, pods.RunningRow{Task: "a", Kind: PlaceMerge}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 3}},
		{name: "control: task b's retro beside task a held at its implementer's step",
			issue: held(phase.Implementing, true,
				pods.RunningRow{Task: "a", Held: true, Kind: PlaceStep, Position: 1, Role: "implementer", At: 1},
				pods.RunningRow{Task: "b", Kind: PlaceRetro}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, Generation: 3}, want: true},
		{name: "task a held at its merge beside task b at its merge",
			issue: standing(phase.Merging, pods.RunningRow{Task: "a", Held: true, Kind: PlaceMerge}, pods.RunningRow{Task: "b", Kind: PlaceMerge}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 3, PlanTask: "a"}},
		{name: "task a held at its retro beside task b at its retro",
			issue: standing(phase.Retro, pods.RunningRow{Task: "a", Held: true, Kind: PlaceRetro}, pods.RunningRow{Task: "b", Kind: PlaceRetro}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleImplementer, Phase: phase.Retro, Generation: 3, PlanTask: "a"}},
		{name: "control: task b's merge beside task a held at its merge",
			issue: standing(phase.Merging, pods.RunningRow{Task: "a", Held: true, Kind: PlaceMerge}, pods.RunningRow{Task: "b", Kind: PlaceMerge}),
			start: SuperviseRequest{Op: "start", Role: claim.RoleMerger, Phase: phase.Merging, Generation: 3, PlanTask: "b"}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.issue.HoldsStart(tc.start); got != tc.want {
				t.Errorf("HoldsStart of %s's start of %s for task %q, the issue at %s (hold %+v) with the running steps %+v = %t, want %t",
					tc.start.Role, tc.start.Phase, tc.start.PlanTask, tc.issue.Phase, tc.issue.Hold, tc.issue.Running, got, tc.want)
			}
			if task, named := TaskOf(tc.start.PlanTask); named {
				if got := PhaseHolds(&tc.issue, tc.start.Phase, task, tc.issue.Generation); got != tc.want {
					t.Errorf("PhaseHolds of %s for task %q on run %d = %t, want %t", tc.start.Phase, tc.start.PlanTask, tc.issue.Generation, got, tc.want)
				}
			} else if got := PhaseHoldsNamingNoTask(&tc.issue, tc.start.Phase, tc.issue.Generation); got != tc.want {
				t.Errorf("PhaseHoldsNamingNoTask of %s on run %d = %t, want %t", tc.start.Phase, tc.issue.Generation, got, tc.want)
			}
		})
	}
}
