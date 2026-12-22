package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// carriedTaskVersion is the version of the migration this file tests, so the test can migrate
// through everything but it whatever lands beside it.
const carriedTaskVersion = 20261214022900

// carriedTaskRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const carriedTaskRelease = "the release that records the task whose return carries a reported defect"

// 20261214022900 adds defects.carried_task at its default, the empty text (no task), on every
// defect the table holds, and the release before's insert and carry, which name none of it, still
// land: a row it inserts takes the empty text, and its carry leaves a task this release wrote as it
// stands. Only a reported defect a change carries names a task, so the column's check refuses one on
// a request and on an uncarried defect. This release's record store reads the task into its own
// field. Its way back, the last paragraph of the migration's header (migrations.WayBack), drops the
// column and deletes the migration's version row, so the release before's insert still lands and
// the roll-forward adds the column again, empty on every defect.
func TestTheCarriedTaskComesEmptyAndItsWayBackLetsItComeAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == carriedTaskVersion {
			continue
		}
		if _, err := st.apply(ctx, migration); err != nil {
			t.Fatalf("apply %s without the carried-task migration: %v", migration.Name, err)
		}
	}
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'done', 'done', 2, 'done', 'A', 1)`)
	// The release before's insert and carry name these columns and no other (record's PutDefect
	// and CarryDefects).
	insert := func(kind, text, role, head string) {
		t.Helper()
		exec(`insert into defects (issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, carried_by)
			values ('LEGION-208', 2, $1, $2, $3, $4, '', '', '', '2026-12-14T02:00:00Z', null)`, kind, text, role, head)
	}
	carry := func(text string, generation int64) {
		t.Helper()
		exec(`update defects set carried_by = $2 where issue = 'LEGION-208' and text = $1`, text, generation)
	}
	const head = "0123456789abcdef0123456789abcdef01234567"
	insert("defect", "the retry never stops", "merger", head)
	carry("the retry never stops", 2)
	insert("request", "a request for later work", "controller", "")
	const column = `select count(*)::text from information_schema.columns where table_name = 'defects' and column_name = 'carried_task'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the column before the migration = %v, want none", got)
	}

	migrateThrough(t, st, carriedTaskVersion)
	const tasks = `select row(text, coalesce(carried_by, 0), carried_task)::text from defects order by id`
	if got, want := rowsAsText(t, st, tasks), []string{`("the retry never stops",2,"")`, `("a request for later work",0,"")`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the defects after the migration (text, carried_by, carried_task) = %v, want %v: each it found at '', no task", got, want)
	}
	exec(`update defects set carried_task = 'a' where text = 'the retry never stops'`)
	carry("the retry never stops", 2)
	insert("defect", "the page is blank", "implementer", head)
	if got, want := rowsAsText(t, st, tasks), []string{`("the retry never stops",2,a)`, `("a request for later work",0,"")`,
		`("the page is blank",0,"")`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the defects after the release before's carry and insert = %v, want %v: the task it left alone, and its new defect at ''", got, want)
	}
	for _, refused := range []string{"a request for later work", "the page is blank"} {
		if _, err := st.Pool().Exec(ctx, `update defects set carried_task = 'a' where text = $1`, refused); err == nil {
			t.Fatalf("a task was stored on %q, want the column's check to refuse it: only a reported defect a change carries names one", refused)
		}
	}
	// This release's record store reads the task into its own field.
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		open, err := record.NewStore().OpenDefects(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		if len(open) != 3 || open[0].CarriedBy != 2 || open[0].CarriedTask != "a" || open[1].CarriedTask != "" || open[2].CarriedTask != "" {
			t.Errorf("the defects read through the record store = %+v, want the first carried by 2 for task a and the others naming none", open)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	exec(wayBackOf(t, carriedTaskVersion, carriedTaskRelease))
	const version = `select count(*)::text from schema_version where version = 20261214022900`
	if got := append(rowsAsText(t, st, column), rowsAsText(t, st, version)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
		t.Fatalf("after the way back the column and the version row = %v, want neither", got)
	}
	insert("defect", "the log names no issue", "merger", head)
	if _, err := st.Pool().Exec(ctx, "select carried_task from defects"); err == nil || !strings.Contains(err.Error(), "42703") {
		t.Fatalf("read carried_task after the way back = %v, want an undefined column", err)
	}
	migrateThrough(t, st, carriedTaskVersion)
	if got, want := rowsAsText(t, st, tasks), []string{`("the retry never stops",2,"")`, `("a request for later work",0,"")`,
		`("the page is blank",0,"")`, `("the log names no issue",0,"")`}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the defects after the roll-forward = %v, want %v: the column again, at '' on every defect", got, want)
	}
}
