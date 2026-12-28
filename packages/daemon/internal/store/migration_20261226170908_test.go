package store

import (
	"slices"
	"testing"
)

const cancelledCloseSeqVersion = 20261226170908

// cancelledCloseSeqKept is what the way back of cancelledCloseSeqVersion leaves on purpose:
// dispatch_issues.cancelled_close_seq and its not-null constraint, beside the release before, with
// their values, for the next upgrade to keep (TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills).
// A comparison of the schema after a chain of ways back through it with the release before's takes
// these two lines, and only these, off.
func cancelledCloseSeqKept(line string) bool {
	return line == "column dispatch_issues.cancelled_close_seq bigint NO 0" ||
		line == "constraint dispatch_issues.dispatch_issues_cancelled_close_seq_not_null NOT NULL cancelled_close_seq"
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

// originalCancelledCloseSeqFile is the whole of 20261226170908_dispatch_cancelled_close_seq.up.sql as
// main published it (e5b76074): its way back drops cancelled_close_seq, and its statement adds the
// column with no "if not exists".
const originalCancelledCloseSeqFile = `-- 20261226170908_dispatch_cancelled_close_seq.up.sql — the Dispatch close that cancelled an issue.
--
-- dispatch_issues.cancelled_close_seq holds the Dispatch sequence of the close that cancelled the
-- issue, so admission and the blocker reads tell a cancelled close from a delivered one. The column
-- defaults to 0, which reads as no cancelled close, so no row is rewritten. A row a daemon of the
-- release before inserts reads 0, and a row it updates keeps the value it held.
--
-- The way back, the paragraph below, run with the daemon stopped, drops the column and deletes this
-- migration's version row, so a roll forward runs this file again. Each statement runs again with
-- no error. The release before reads every close as an ordinary one. After a roll forward every row
-- reads 0, so a close cancelled before the way back reads as an ordinary one until Dispatch sends a
-- newer status of its issue.
--
-- alter table if exists dispatch_issues drop column if exists cancelled_close_seq;
-- delete from schema_version where version = 20261226170908;
alter table dispatch_issues add column cancelled_close_seq bigint not null default 0;
`

// TestAStoreMigratedWithTheOriginalCancelledCloseSeqFileMigratesAgainAndRefills: a store that migrated
// with originalCancelledCloseSeqFile holds cancelled_close_seq and its values. With its version row
// deleted, as at the re-stamp of cancelledCloseSeqVersion, this binary's file of that version runs over
// the store with no error: it finds the column, keeps every value, and marks each project with rows for
// a refill, also a project whose mark a boot stamped before. The row of no project gets no mark. The
// control is the store after the original file, which holds the version row and marks nothing.
func TestAStoreMigratedWithTheOriginalCancelledCloseSeqFileMigratesAgainAndRefills(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	original := migrationsThrough(t, cancelledCloseSeqVersion)
	if len(original) == 0 || original[len(original)-1].Version != cancelledCloseSeqVersion {
		t.Fatalf("the embedded migrations hold no file of the version %d", cancelledCloseSeqVersion)
	}
	original[len(original)-1].SQL = originalCancelledCloseSeqFile
	if _, err := st.migrate(ctx, original); err != nil {
		t.Fatalf("migrate with the original file of %d: %v", cancelledCloseSeqVersion, err)
	}
	execAll(t, st, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent, cancelled_close_seq)
		values ('ACME-1', 'ACME', 'done', '{}', 7, null, 7), ('ACME-2', 'ACME', 'todo', '{}', 4, null, 0),
		       ('BETA-1', 'BETA', 'done', '{}', 9, null, 9), ('LOST-1', '', 'done', '{}', 3, null, 3)`,
		`insert into dispatch_issue_refills (project, refilled_at) values ('ACME', now())`)
	const marks = `select project || ' unstamped ' || (refilled_at is null)::text from dispatch_issue_refills order by project`
	const values = `select key || ' ' || cancelled_close_seq from dispatch_issues order by key`
	const recorded = `select count(*)::text from schema_version where version = $1`
	want := []string{"ACME-1 7", "ACME-2 0", "BETA-1 9", "LOST-1 3"}
	if got := rowsAsText(t, st, recorded, cancelledCloseSeqVersion); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("the version rows after the original file = %q; want one", got)
	}
	if got, wantMarks := rowsAsText(t, st, marks), []string{"ACME unstamped false"}; !slices.Equal(got, wantMarks) {
		t.Fatalf("the refill marks after the original file = %q; want %q: that file marks nothing", got, wantMarks)
	}
	if _, err := st.Pool().Exec(ctx, `delete from schema_version where version = $1`, cancelledCloseSeqVersion); err != nil {
		t.Fatalf("delete the version row of %d: %v", cancelledCloseSeqVersion, err)
	}
	if applied, err := st.migrate(ctx, migrationsThrough(t, cancelledCloseSeqVersion)); err != nil || applied != 1 {
		t.Fatalf("this binary's migrate over the original file's store with its version row deleted applied %d migrations, error %v; want its file of %d alone, with no error", applied, err, cancelledCloseSeqVersion)
	}
	if got := rowsAsText(t, st, values); !slices.Equal(got, want) {
		t.Fatalf("cancelled_close_seq after this binary's file = %q; want %q kept", got, want)
	}
	if got, wantMarks := rowsAsText(t, st, marks), []string{"ACME unstamped true", "BETA unstamped true"}; !slices.Equal(got, wantMarks) {
		t.Fatalf("the refill marks after this binary's file = %q; want %q: each project with rows, none for the row of no project", got, wantMarks)
	}
	if got := rowsAsText(t, st, recorded, cancelledCloseSeqVersion); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("the version rows after this binary's file = %q; want one", got)
	}
}
