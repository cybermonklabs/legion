package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The silence repairs weigh whether a worker is owed a turn on the row of its standing step
// (record.StepRowOf), not another place of the same role. Task a's tester stands at planned step
// 2, whose row holds no completion, beside completed rows of steps 1 and 3. Those completions do
// not clear the standing step's owed turn. The planned reviewer step has no row, so its empty
// step row still owes a turn. A worker with no open run uses its role's own claim (StepWorker).
// Making StepRowOf return the first row of the role instead of matching the step is the control.
func TestThePhaseWorkerOwedTurnIsReadOffItsStepsRow(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	rows := []record.PhaseRow{
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 1, CompletedAt: done},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 3, CompletedAt: done},
	}
	for _, tc := range []struct {
		at       phase.Phase
		role     claim.Role
		position int
		// want is the row the worker is weighed on, given the step it works.
		want func(step record.RunningStep) record.PhaseRow
	}{
		{phase.Testing, claim.RoleTester, 2, func(record.RunningStep) record.PhaseRow { return rows[1] }},
		{phase.Reviewing, claim.RoleReviewer, 4, func(step record.RunningStep) record.PhaseRow {
			return record.PhaseRow{Role: claim.RoleReviewer, StepTask: step.Task, StepPlace: step.Place.Position}
		}},
	} {
		issue := record.Issue{Key: key, Project: "LEGION", Phase: tc.at, Generation: 1}
		issue.Running = record.RunningOf(record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold}, true,
			[]pods.RunningRow{{Task: "a", Kind: record.PlaceStep, Position: tc.position, Role: string(tc.role), Agent: string(tc.role), At: tc.position}})
		step, open := openStepIn(OpenStepsOf(issue), tc.role)
		if !open {
			t.Fatalf("the open steps of %s in %s = %+v; want the %s's", key, tc.at, OpenStepsOf(issue), tc.role)
		}
		own, err := claim.NewToken("legion", key, tc.role)
		if err != nil {
			t.Fatal(err)
		}
		if worker, err := StepWorker("legion", key, step, nil); err != nil || worker != own {
			t.Fatalf("the worker of the %s's step = %s, %v; want its own claim %s, no run of the step being open", tc.role, worker, err, own)
		}
		row, _ := record.StepRowOf(rows, step.Role, step.Task, step.Place.Position)
		owed, err := PhaseWorkerOwedTurn(context.Background(), nil, nil, issue, row)
		if want := tc.want(step); err != nil || !owed || !reflect.DeepEqual(row, want) {
			t.Fatalf("the %s's step's row = %+v, owed %t (%v); want %+v, owed its turn", tc.role, row, owed, err, want)
		}
	}
}
