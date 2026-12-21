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
	// Each row this release writes keeps its list under the stamp of the report it holds
	// (PhaseRow.ReportStamp).
	stamped := func(row PhaseRow) PhaseRow {
		row.FailedTasksReport = row.ReportStamp()
		return row
	}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		records := NewStore()
		must(t, records.PutPhase(ctx, tx, stamped(PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer, StepTask: "c", StepPlace: 1, HandoffCommit: "h1",
			HandoffRecord: "rec", HandoffVersion: 1, Verdict: "fail", FailedTasks: []string{"a", "b"}})))
		must(t, records.PutPhase(ctx, tx, stamped(PhaseRow{Issue: issue.Key, Role: claim.RoleTester, StepTask: "c", StepPlace: 1, HandoffCommit: "h1",
			HandoffRecord: "rec", HandoffVersion: 1, Verdict: "pass", FailedTasks: []string{}})))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleImplementer, StepTask: "c", StepPlace: 1, HandoffCommit: "h1"}))
		// The release before names each column it writes, and failed_tasks is none of them.
		_, err := tx.Exec(ctx, `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place)
			values ($1, 'planner', '', 'h0', 'pass', 'c', 1)`, issue.Key)
		must(t, err)
	})
	for _, tc := range []struct {
		role  claim.Role
		want  []string
		keeps bool
	}{
		{role: claim.RoleReviewer, want: []string{"a", "b"}, keeps: true},
		{role: claim.RoleTester, want: []string{}, keeps: true},
		{role: claim.RoleImplementer},
		{role: claim.RolePlanner},
	} {
		row := rowOf(tc.role)
		if got := row.FailedTasks; !reflect.DeepEqual(got, tc.want) || (got == nil) != (tc.want == nil) {
			t.Fatalf("the %s's row reads the failed tasks %#v, want %#v", tc.role, got, tc.want)
		}
		named, keeps := row.NamedFailedTasks()
		if keeps != tc.keeps || tc.keeps && !reflect.DeepEqual(named, tc.want) {
			t.Fatalf("the %s's row names the failed tasks %#v, kept %t; want %#v, kept %t", tc.role, named, keeps, tc.want, tc.keeps)
		}
	}
	// A binary-only rollback: a daemon of the release before writes another report on the reviewer's
	// row and leaves the list and its stamp behind, so after the re-upgrade the stamp names no report
	// the row holds and the row reads as one of no record.
	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `update phases set handoff_commit = 'h2' where issue = $1 and role = 'reviewer'`, issue.Key)
		must(t, err)
	})
	rolled := rowOf(claim.RoleReviewer)
	if named, keeps := rolled.NamedFailedTasks(); keeps || named != nil {
		t.Fatalf("after a binary-only rollback the reviewer's row names the failed tasks %#v, kept %t; want none kept: its stamp %q names no report it holds (%q)",
			named, keeps, rolled.FailedTasksReport, rolled.ReportStamp())
	}
	if !reflect.DeepEqual(rolled.FailedTasks, []string{"a", "b"}) {
		t.Fatalf("after a binary-only rollback the reviewer's row holds the failed tasks %#v, want them as the store left them", rolled.FailedTasks)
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
