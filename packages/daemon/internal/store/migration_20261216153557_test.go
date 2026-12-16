package store

import (
	"context"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// reportedTaskVersion is the version of the migration this file tests, so the test can migrate
// through everything but it whatever lands beside it.
const reportedTaskVersion = 20261216153557

// 20261216153557 adds defects.reported_task, null on every defect the table holds, so a defect
// reported before it names no task; the release before's insert, which names none of it, still
// lands at null. Only a reported defect names a task, so the column's check refuses one on a request
// and refuses an empty task. This release's record store reads the task into its own field, ""
// for null, and writes it. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), drops the column and deletes the migration's version row, so the release
// before's insert still lands and the roll-forward adds the column again, null on every defect.
func TestTheReportedTaskComesNullAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == reportedTaskVersion {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s without the reported-task migration: %v", migration.Name, err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'testing', 'testing', 2, 'in_progress', 'A', 1)`)
	// The release before's insert names these columns and no other (record's PutDefect).
	insert := func(kind, text, role, head string) {
		t.Helper()
		exec(`insert into defects (issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, carried_by, carried_task)
			values ('LEGION-208', 2, $1, $2, $3, $4, '', '', '', '2026-12-16T15:00:00Z', null, '')`, kind, text, role, head)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	insert("defect", "the retry never stops", "tester", head)
	insert("request", "a request for later work", "controller", "")
	const column = `select count(*)::text from information_schema.columns where table_name = 'defects' and column_name = 'reported_task'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, st, reportedTaskVersion)
	const tasks = `select row(text, coalesce(reported_task, 'null'))::text from defects order by id`
	if got, want := rowsAsText(t, st, tasks), []string{`("the retry never stops",null)`, `("a request for later work",null)`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the defects after the migration (text, reported_task) = %v, want %v: each it found at null, no task", got, want)
	}
	insert("defect", "the page is blank", "tester", head)
	for _, refused := range []struct{ text, task string }{{"a request for later work", "f"}, {"the page is blank", ""}} {
		if _, err := st.Pool().Exec(ctx, `update defects set reported_task = $2 where text = $1`, refused.text, refused.task); err == nil {
			t.Fatalf("task %q was stored on %q, want the column's check to refuse it: only a reported defect names a task, never an empty one",
				refused.task, refused.text)
		}
	}
	// This release's record store writes the task and reads it back, "" for null.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		if _, err := records.PutDefect(ctx, tx, record.Defect{Issue: "LEGION-208", Generation: 2, Kind: record.DefectKindDefect,
			Text: "the log names no issue", Role: "tester", Head: head, ReportedAt: time.Date(2026, 12, 16, 15, 10, 0, 0, time.UTC), ReportedTask: "f"}); err != nil {
			return err
		}
		open, err := records.OpenDefects(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		var got []string
		for _, defect := range open {
			got = append(got, defect.Text+"="+defect.ReportedTask)
		}
		if want := []string{"the retry never stops=", "a request for later work=", "the page is blank=", "the log names no issue=f"}; !reflect.DeepEqual(got, want) {
			t.Errorf("the defects read through the record store (text=task) = %v, want %v", got, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	exec(wayBackOf(t, reportedTaskVersion, "the release that records the task a reported defect was reported from"))
	const version = `select count(*)::text from schema_version where version = 20261216153557`
	if got := append(rowsAsText(t, st, column), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the column and the version row = %v, want neither", got)
	}
	insert("defect", "the button is grey", "tester", head)
	if _, err := st.Pool().Exec(ctx, "select reported_task from defects"); err == nil || !strings.Contains(err.Error(), "42703") {
		t.Fatalf("read reported_task after the way back = %v, want an undefined column", err)
	}
	migrateThrough(t, st, reportedTaskVersion)
	if got, want := rowsAsText(t, st, `select count(*)::text from defects where reported_task is not null`), []string{"0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("defects naming a task after the roll-forward = %v, want %v: the column again, null on every defect", got, want)
	}
}
