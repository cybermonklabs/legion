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

// The silence repairs weigh whether a worker is owed a turn on its step's row (OpenStepWorkers,
// the row of the step's role where its task stands), which for a run with no plan rows is the
// role's row now (record.PhaseRowOf), the row with the highest entry: a completion recorded on any
// other row of the role is no completion of the entry the worker serves. Here the tester's row on
// entry 3 holds no completion, between two rows on lower entries that hold one, so the tester is
// owed its turn on the row on entry 3. A role with no row is answered the empty row naming the
// issue and the role, and is owed its turn.
func TestThePhaseWorkerOwedTurnIsReadOffItsStepsRow(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	rows := []record.PhaseRow{
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 1, Entry: 1, CompletedAt: done},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 3, Entry: 3},
		{Issue: key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 2, CompletedAt: done},
	}
	for _, tc := range []struct {
		at   phase.Phase
		role claim.Role
		want record.PhaseRow
	}{
		{phase.Testing, claim.RoleTester, rows[1]},
		{phase.Reviewing, claim.RoleReviewer, record.PhaseRow{Issue: key, Role: claim.RoleReviewer}},
	} {
		issue := record.Issue{Key: key, Project: "LEGION", Phase: tc.at, Generation: 1}
		issue.Running = record.RunningOf(issue, false, nil)
		workers, err := OpenStepWorkers(issue, nil, rows)
		if err != nil || len(workers) != 1 || workers[0].Step.Role != tc.role {
			t.Fatalf("the open step workers of %s in %s = %+v, %v; want the %s's one", key, tc.at, workers, err, tc.role)
		}
		row := workers[0].Row
		owed, err := PhaseWorkerOwedTurn(context.Background(), phaseRowsStore{rows: rows}, nil, issue, row)
		if err != nil || !owed || !reflect.DeepEqual(row, tc.want) {
			t.Fatalf("the %s's step's row = %+v, owed %t (%v); want %+v, owed its turn", tc.role, row, owed, err, tc.want)
		}
	}
}
