package store

import (
	"reflect"
	"testing"
)

// 20261221042131 adds plan_tasks.verifying_over, the name of the task an issue's verifying stands
// over. Every row the release before wrote reads false; a row written after reads what it was
// written with; and a row inserted as the release before inserts one, naming none of the column,
// reads false, so a daemon one release older still reads and writes the table. Its way back, run
// with the daemon stopped, drops the column and deletes its version row, twice without failing; a
// roll forward then adds the column again, every row false.
//
// The faults it catches are a migration that names a row before it or leaves the column nullable,
// one that drops a name written after it, a column an older daemon's insert cannot omit, a way back
// that keeps the column or the version row, under which a roll forward fails or skips the column,
// and one that fails run a second time.
func TestTheVerifyingOverMigrationNamesNoRowBeforeIt(t *testing.T) {
	t.Parallel()
	const version = 20261221042131
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	const names = `select task || ' ' || verifying_over::text from plan_tasks where issue = 'LEGION-2' order by task`
	const column = `select count(*)::text from information_schema.columns where table_name = 'plan_tasks' and column_name = 'verifying_over'`
	const recorded = `select count(*)::text from schema_version where version = 20261221042131`
	task := func(id string) {
		t.Helper()
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, passed_head)
			values ('LEGION-2', 1, $1, 1, 'Build it.', 'done', '')`, id)
	}
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-2', 1, 1, 'owner', 'doc', 'legion-legion-legion-2-architect', now())`)
	task("a")
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, names), []string{"a false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the names after the migration = %v, want %v: a row before it is not named", got, want)
	}
	task("b")
	exec(`update plan_tasks set verifying_over = true where issue = 'LEGION-2' and task = 'a'`)
	if got, want := rowsAsText(t, st, names), []string{"a true", "b false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the names after a's name = %v, want %v", got, want)
	}
	if _, err := st.Pool().Exec(ctx, `update plan_tasks set verifying_over = null where task = 'b'`); err == nil {
		t.Fatalf("a null name was stored, want it refused: the column is not null")
	}

	wayBack := wayBackOf(t, version, "the release that names the task an issue's verifying stands over")
	for run := 1; run <= 2; run++ {
		exec(wayBack)
		if got := append(rowsAsText(t, st, column), rowsAsText(t, st, recorded)...); !reflect.DeepEqual(got, []string{"0", "0"}) {
			t.Fatalf("run %d of the way back leaves the column and the version row = %v, want neither", run, got)
		}
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, names), []string{"a false", "b false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the names after a roll forward = %v, want %v", got, want)
	}
}
