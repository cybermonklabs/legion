package store

import (
	"slices"
	"testing"
)

const cancelledCloseSeqVersion = 20261226170908

// cancelledCloseSeqKept is the line of the schema that the way back of cancelledCloseSeqVersion leaves
// on purpose: it keeps cancelled_close_seq and its values beside the release before, and the next upgrade
// keeps them (TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills). A comparison of the
// schema after a chain of ways back through it with the release before's takes this line off.
func cancelledCloseSeqKept(line string) bool {
	return line == "column dispatch_issues.cancelled_close_seq bigint NO 0"
}

// TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills: the way back of
// cancelledCloseSeqVersion keeps cancelled_close_seq and its values beside the release before and
// deletes the version row. The next upgrade keeps them and marks each project with rows for a refill,
// so that project's first boot writes each row again, status and value together. The control is the
// first upgrade over the same rows, which marks nothing.
func TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, cancelledCloseSeqVersion-1)
	execAll(t, st, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent)
		values ('ACME-1', 'ACME', 'done', '{}', 5, null), ('LOST-1', '', 'todo', '{}', 3, null)`)
	const marks = `select project || ' unstamped ' || (refilled_at is null)::text from dispatch_issue_refills order by project`
	const values = `select key || ' ' || cancelled_close_seq from dispatch_issues order by key`
	const version = `select version::text from schema_version where version = $1`
	migrateThrough(t, st, cancelledCloseSeqVersion)
	if got := rowsAsText(t, st, marks); len(got) != 0 {
		t.Fatalf("the refill marks after the first upgrade = %q; want none: the column is new, every row at 0", got)
	}
	execAll(t, st, `update dispatch_issues set cancelled_close_seq = 5 where key = 'ACME-1'`)
	execAll(t, st, wayBackOf(t, cancelledCloseSeqVersion, "the release before the cancelled close sequence"))
	want := []string{"ACME-1 5", "LOST-1 0"}
	if got := rowsAsText(t, st, version, cancelledCloseSeqVersion); len(got) != 0 {
		t.Fatalf("the version rows after the way back = %q; want none, so the next upgrade runs the file again", got)
	}
	if got := rowsAsText(t, st, values); !slices.Equal(got, want) {
		t.Fatalf("cancelled_close_seq after the way back = %q; want %q kept for the next upgrade", got, want)
	}
	migrateThrough(t, st, cancelledCloseSeqVersion)
	if got := rowsAsText(t, st, values); !slices.Equal(got, want) {
		t.Fatalf("cancelled_close_seq after the next upgrade = %q; want %q kept", got, want)
	}
	if got, wantMarks := rowsAsText(t, st, marks), []string{"ACME unstamped true"}; !slices.Equal(got, wantMarks) {
		t.Fatalf("the refill marks after the next upgrade = %q; want %q: each project with rows, none for the row of no project", got, wantMarks)
	}
}
