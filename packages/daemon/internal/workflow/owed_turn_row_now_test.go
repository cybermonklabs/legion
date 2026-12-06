package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// phaseRowsStore is a record.Store whose Phases answers rows for every issue, so a reader of an
// issue's phases rows can be handed several rows of one role in any order. Every other method is
// the embedded store's, nil here: a reader that calls one fails the test.
type phaseRowsStore struct {
	record.Store
	rows []record.PhaseRow
}

func (s phaseRowsStore) Phases(context.Context, pgx.Tx, string) ([]record.PhaseRow, error) {
	return s.rows, nil
}

// The silence repair reads whether a step's worker is owed a turn off that step's own row
// (record.StepRowOf, on its task and its place): a completion recorded on any other row of the
// role, another place of its task or another task's step that started since, is no completion of
// the step the worker serves. Here task a's tester's step at place 3 holds no completion on entry
// 3, between rows of a at places 1 and 2 that hold one, while task b's tester's step started since
// on entry 4 and completed: the step at a's place 3 is owed its turn and answered its own row,
// where a read of the role's latest row would answer b's completed row and owe nothing. b's step is
// owed nothing, its own row completed. A step whose role has no row is answered the empty row
// naming the issue, the role, the task and the place, and is owed its turn.
func TestThePhaseWorkerOwedTurnIsReadOffTheStepsOwnRow(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Phase: phase.Testing, Generation: 1}
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	store := phaseRowsStore{rows: []record.PhaseRow{
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 1, Entry: 1, CompletedAt: done},
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Entry: 4, CompletedAt: done},
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 3, Entry: 3},
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 2, CompletedAt: done},
	}}
	step := func(task string, place int, role claim.Role) record.RunningStep {
		return record.RunningStep{Task: task, Place: record.TaskPlace{Kind: record.PlaceStep, Position: place}, Role: role, Phase: phase.Testing}
	}
	row, owed, err := PhaseWorkerOwedTurn(context.Background(), store, nil, issue, step("a", 3, claim.RoleTester))
	if err != nil {
		t.Fatalf("PhaseWorkerOwedTurn(a's tester at 3): %v", err)
	}
	if !owed || row.Entry != 3 || row.StepTask != "a" || row.StepPlace != 3 {
		t.Fatalf("PhaseWorkerOwedTurn(a's tester at 3) = the row of task %q on entry %d at place %d, owed %t; want a's row on entry 3 at place 3, owed its turn",
			row.StepTask, row.Entry, row.StepPlace, owed)
	}
	row, owed, err = PhaseWorkerOwedTurn(context.Background(), store, nil, issue, step("b", 2, claim.RoleTester))
	if err != nil {
		t.Fatalf("PhaseWorkerOwedTurn(b's tester at 2): %v", err)
	}
	if owed || row.Entry != 4 || row.StepTask != "b" {
		t.Fatalf("PhaseWorkerOwedTurn(b's tester at 2) = the row of task %q on entry %d, owed %t; want b's completed row on entry 4, owed nothing",
			row.StepTask, row.Entry, owed)
	}
	row, owed, err = PhaseWorkerOwedTurn(context.Background(), store, nil, issue, step("a", 2, claim.RoleReviewer))
	if err != nil {
		t.Fatalf("PhaseWorkerOwedTurn(reviewer): %v", err)
	}
	if want := (record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2}); !owed || !reflect.DeepEqual(row, want) {
		t.Fatalf("PhaseWorkerOwedTurn(reviewer) = %+v, owed %t; want the empty row of %s's reviewer at a's place 2, owed its turn", row, owed, issue.Key)
	}
}
