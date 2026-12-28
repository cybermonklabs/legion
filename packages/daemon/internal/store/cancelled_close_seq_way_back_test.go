package store

import (
	"cmp"
	"context"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const cancelledCloseSeqVersion = 20261228094204

// cancelledCloseSeqWayBackKeeps is what the way back of cancelledCloseSeqVersion keeps on purpose:
// dispatch_issues.cancelled_close_seq and its not-null constraint, beside the release before, for
// the next upgrade to keep and refill (TestTheCancelledCloseSeqWayBackKeepsTheColumnAndItsUpgradeRefills).
// The tests that run every way back above an older version and compare the schema with the release
// before's take these two lines, and only these, off the schema the ways back leave.
func cancelledCloseSeqWayBackKeeps(line string) bool {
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

// firstCancelledCloseSeqVersion is the stamp 11ee4647 gave the file before its restamp to
// cancelledCloseSeqVersion.
const firstCancelledCloseSeqVersion = 20261226170908

// TestAStoreMigratedWithTheFirstStampOfCancelledCloseSeqKeepsItsValuesAndRefills: a build of the
// branch that carried the file at its first stamp records 20261226170908 and holds the column with
// the values it wrote. This binary's Migrate applies the restamped file over that store with no
// error, keeps the values, and marks each project with rows for a refill, as the next upgrade after
// the way back does. Each row is the statements of one text the file had at the first stamp.
func TestAStoreMigratedWithTheFirstStampOfCancelledCloseSeqKeepsItsValuesAndRefills(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, statements string }{
		{"11ee4647's file", "alter table dispatch_issues add column cancelled_close_seq bigint not null default 0;\n"},
		{"custody freeze 5's file (6d5fd2c4)", `insert into dispatch_issue_refills (project)
  select distinct project from dispatch_issues
  where project <> '' and exists (select from information_schema.columns where table_schema = current_schema()
    and table_name = 'dispatch_issues' and column_name = 'cancelled_close_seq')
  on conflict (project) do update set refilled_at = null;
alter table dispatch_issues add column if not exists cancelled_close_seq bigint not null default 0;
`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			all, err := migrations.All()
			if err != nil {
				t.Fatal(err)
			}
			first := make([]migrations.Migration, 0, len(all))
			for _, m := range all {
				if m.Version == cancelledCloseSeqVersion {
					m.Version = firstCancelledCloseSeqVersion
					m.Name = "20261226170908_dispatch_cancelled_close_seq.up.sql"
					m.SQL = row.statements
				}
				first = append(first, m)
			}
			slices.SortFunc(first, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
			st := emptyStore(t)
			if _, err := st.pool.pg.Migrate(ctx, first); err != nil {
				t.Fatalf("migrate with the file at its first stamp: %v", err)
			}
			execAll(t, st, `insert into dispatch_issues (key, project, status, blockers, dispatch_seq, parent, cancelled_close_seq)
				values ('ACME-1', 'ACME', 'done', '{}', 5, null, 5), ('LOST-1', '', 'todo', '{}', 3, null, 0)`)
			const marks = `select project || ' unstamped ' || (refilled_at is null)::text from dispatch_issue_refills order by project`
			const values = `select key || ' ' || cancelled_close_seq from dispatch_issues order by key`
			const versions = `select version::text from schema_version where version in ($1, $2) order by version`
			if got := rowsAsText(t, st, marks); len(got) != 0 {
				t.Fatalf("the refill marks before this binary's Migrate = %q; want none, or the marks below prove nothing", got)
			}
			applied, err := st.Migrate(ctx)
			if err != nil {
				t.Fatalf("this binary's Migrate over a store migrated with the first stamp: %v", err)
			}
			if applied != 1 {
				t.Fatalf("this binary's Migrate applied %d migrations; want 1, the restamped file", applied)
			}
			if got, want := rowsAsText(t, st, values), []string{"ACME-1 5", "LOST-1 0"}; !slices.Equal(got, want) {
				t.Fatalf("cancelled_close_seq after this binary's Migrate = %q; want %q kept", got, want)
			}
			if got, want := rowsAsText(t, st, marks), []string{"ACME unstamped true"}; !slices.Equal(got, want) {
				t.Fatalf("the refill marks after this binary's Migrate = %q; want %q: each project with rows, none for the row of no project", got, want)
			}
			if got, want := rowsAsText(t, st, versions, firstCancelledCloseSeqVersion, cancelledCloseSeqVersion), []string{"20261226170908", "20261228094204"}; !slices.Equal(got, want) {
				t.Fatalf("the version rows after this binary's Migrate = %q; want %q", got, want)
			}
		})
	}
}
