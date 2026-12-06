package record

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// A slot holder that stands held is stopped only where none of its steps takes work
// (Issue.FirstOpenStep): task a held or stopped at its tester's step, which holds the issue from
// testing, beside task b's retro, is a holder whose b's retro takes work, so it reads by its claims
// (idle with none in a turn, working with one in a turn), not stopped; an issue of one task held at
// its tester's step is stopped, its one step held, and so is a held issue whose one other step is
// the architect's at accepting, which takes no worker's work.
//
// The fault it catches is the holder judged on the issue's phase alone (its control: HolderStateOf
// reading every holder that stands in held with no claim at work as stopped, whatever step of it
// takes work, under which the holder of b's retro reads stopped).
func TestAHeldHolderWhoseStepTakesWorkIsNotStopped(t *testing.T) {
	admitted := time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)
	turn := admitted.Add(time.Hour)
	tester := func(held bool) RunningStep {
		return RunningStep{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: claim.RoleTester, Phase: phase.Testing,
			Agent: "tester", Held: held}
	}
	retro := RunningStep{Task: "b", Place: TaskPlace{Kind: PlaceRetro}, Role: claim.RoleImplementer, Phase: phase.Retro, Agent: "implementer"}
	accepting := RunningStep{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 3}, Role: claim.RoleArchitect, Phase: phase.Accepting}
	heldFrom := func(reason HoldReason, running ...RunningStep) Issue {
		return Issue{Key: "LEGION-208", Phase: phase.Held, Hold: &Hold{From: phase.Testing, Reason: reason}, Running: running}
	}
	for _, tc := range []struct {
		name   string
		issue  Issue
		inTurn []time.Time
		want   HolderState
	}{
		{"a held at its tester's step beside b's retro", heldFrom("", tester(true), retro), nil, HolderIdle},
		{"a held at its tester's step beside b's retro in a turn", heldFrom("", tester(true), retro), []time.Time{turn}, HolderWorking},
		{"a stopped at its tester's step beside b's retro", heldFrom(HoldTaskStopped, retro), nil, HolderIdle},
		{"an issue of one task held at its tester's step", heldFrom("", tester(false)), nil, HolderStopped},
		{"a held at its tester's step beside b's acceptance", heldFrom("", tester(true), accepting), nil, HolderStopped},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, _ := HolderStateOf(HolderFacts{Issue: tc.issue, AdmittedAt: admitted, InTurn: tc.inTurn}); got != tc.want {
				t.Errorf("the holder with the running steps %+v reads %s, want %s", tc.issue.Running, got, tc.want)
			}
		})
	}
}
