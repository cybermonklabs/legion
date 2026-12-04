package workflow

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

// The silence repair reads whether a worker is owed a turn off its role's row now
// (record.PhaseRowOf), the row with the highest entry: a completion recorded on any other row of
// the role is no completion of the entry the worker serves. Here the tester's row on entry 3 holds
// no completion, between two rows on lower entries that hold one, so the worker is owed its turn,
// and the row answered is the one on entry 3. A role with no row is answered the empty row naming
// the issue and the role, and is owed its turn.
func TestThePhaseWorkerOwedTurnIsReadOffTheRolesRowNow(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Phase: phase.Testing, Generation: 1}
	done := time.Date(2026, 11, 22, 7, 0, 0, 0, time.UTC)
	store := phaseRowsStore{rows: []record.PhaseRow{
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 1, Entry: 1, CompletedAt: done},
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 3, Entry: 3},
		{Issue: issue.Key, Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 2, CompletedAt: done},
	}}
	row, owed, err := PhaseWorkerOwedTurn(context.Background(), store, ghrepo.Renames{}, nil, issue, claim.RoleTester)
	if err != nil {
		t.Fatalf("PhaseWorkerOwedTurn(tester): %v", err)
	}
	if !owed || row.Entry != 3 || row.StepPlace != 3 {
		t.Fatalf("PhaseWorkerOwedTurn(tester) = the row on entry %d at place %d, owed %t; want the row on entry 3 at place 3, owed its turn",
			row.Entry, row.StepPlace, owed)
	}
	row, owed, err = PhaseWorkerOwedTurn(context.Background(), store, ghrepo.Renames{}, nil, issue, claim.RoleReviewer)
	if err != nil {
		t.Fatalf("PhaseWorkerOwedTurn(reviewer): %v", err)
	}
	if !owed || !reflect.DeepEqual(row, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer}) {
		t.Fatalf("PhaseWorkerOwedTurn(reviewer) = %+v, owed %t; want the empty row of %s's reviewer, owed its turn", row, owed, issue.Key)
	}
}
