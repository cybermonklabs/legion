package record

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A phases row keeps the tasks its accepted report named failed (PhaseRow.FailedTasks), and tells a
// report that named none (an empty list) from a row that keeps no record of them (nil): a row
// written with none, one the release before wrote, and one a new generation cleared. A write of a
// row read back keeps its list as it stands.
func TestAPhasesRowKeepsItsReportsFailedTasks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	issue := issueFixture("LEGION-290")
	rowOf := func(role claim.Role) PhaseRow {
		t.Helper()
		var row PhaseRow
		inTx(t, st, func(tx pgx.Tx) {
			rows, err := NewStore().Phases(ctx, tx, issue.Key)
			must(t, err)
			row, _ = StepRowOf(rows, role, "c", 1)
		})
		return row
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		records := NewStore()
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1, HandoffCommit: "h1",
			Verdict: "fail", FailedTasks: []string{"a", "b"}}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleTester, StepTask: "c", StepPlace: 1, HandoffCommit: "h1",
			Verdict: "pass", FailedTasks: []string{}}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "c", StepPlace: 1, HandoffCommit: "h1"}))
		// The release before names each column it writes, and failed_tasks is none of them.
		_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, 'planner', '', 'h0', 'pass', 'c', 1)`, issue.Key)
		must(t, err)
	})
	for _, tc := range []struct {
		role claim.Role
		want []string
	}{
		{claim.RoleReviewer, []string{"a", "b"}},
		{claim.RoleTester, []string{}},
		{claim.RoleImplementer, nil},
		{claim.RolePlanner, nil},
	} {
		if got := rowOf(tc.role).FailedTasks; !reflect.DeepEqual(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Fatalf("the %s's row reads the failed tasks %#v, want %#v", tc.role, got, tc.want)
		}
	}
	// A write of the row as read keeps its list; the tester's empty list stays a list.
	inTx(t, st, func(tx pgx.Tx) {
		row := rowOf(claim.RoleTester)
		row.Summary = "tested"
		must(t, NewStore().PutPhase(ctx, tx, row))
	})
	if got := rowOf(claim.RoleTester).FailedTasks; got == nil || len(got) != 0 {
		t.Fatalf("after a write of the tester's row as read, it reads the failed tasks %#v, want the empty list", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		_, err := NewStore().ClearGeneration(ctx, tx, issue, forgetNothing)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := NewStore().Phases(ctx, tx, issue.Key)
		must(t, err)
		for _, row := range rows {
			if row.FailedTasks != nil {
				t.Fatalf("after a new generation the %s's row reads the failed tasks %#v, want no record", row.Role, row.FailedTasks)
			}
		}
	})
}
