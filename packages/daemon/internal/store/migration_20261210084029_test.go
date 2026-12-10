package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// planTaskRerunsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const planTaskRerunsVersion = 20261210084029

// 20261210084029 adds plan_tasks.reruns_stale, whether a task stands at a step of its own that runs
// again for a stale pass, and back-fills nothing: a task the release before wrote reads false, and
// that release's own insert, which names its columns and none of this one, still lands with false.
// The negative control is the read of the column before the migration, which the database refuses
// as a column it does not know.
//
// The way back drops the column and deletes this migration's version row, and runs a second time
// with no error; the roll forward then adds the column again, false for every task. The control of
// the version row is the block without its delete: the roll forward then runs nothing, and the read
// of the column fails.
func TestThePlanTaskRerunsStartFalseAndTheWayBackDropsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planTaskRerunsVersion-1)
	exec := func(statement string) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// A plan as the release before writes it: each statement names its columns.
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-208', 'LEGION-208', 'LEGION', 'LEGION-208', 'implementing', 1, 'in_progress', 'A', 1)`)
	for _, statement := range planSQL("LEGION-208", "a:running:step:1") {
		exec(statement)
	}
	const releaseBeforesTask = `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ('LEGION-208', 1, 'b', 1, 'Do b.', 'running', 'step', 1)`
	const reruns = `select task || '=' || reruns_stale::text from plan_tasks where issue = 'LEGION-208' order by task`
	if _, err := store.Pool().Exec(ctx, reruns); err == nil || !strings.Contains(err.Error(), "reruns_stale") {
		t.Fatalf("reading reruns_stale before the migration = %v, want the column to be unknown", err)
	}

	migrateThrough(t, store, planTaskRerunsVersion)
	if got, want := rowsAsText(t, store, reruns), []string{"a=false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the migration (task=reruns_stale) = %v, want %v: the row it found reruns no step", got, want)
	}
	exec(releaseBeforesTask)
	if got, want := rowsAsText(t, store, reruns), []string{"a=false", "b=false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the release before's insert = %v, want %v: its insert lands with the default", got, want)
	}
	exec(`update plan_tasks set reruns_stale = true where issue = 'LEGION-208' and task = 'b'`)
	if got, want := rowsAsText(t, store, reruns), []string{"a=false", "b=true"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the release before's insert and this release's write = %v, want %v", got, want)
	}

	back := wayBackOf(t, planTaskRerunsVersion, "the stale reruns of a plan task")
	exec(back)
	exec(back)
	const left = `select (select count(*) from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_tasks' and column_name = 'reruns_stale')::text || ' ' ||
		(select count(*) from schema_version where version = 20261210084029)::text`
	if got, want := rowsAsText(t, store, left), []string{"0 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back, run twice, the column and the version row count %v, want neither (%v)", got, want)
	}

	migrateThrough(t, store, planTaskRerunsVersion)
	if got, want := rowsAsText(t, store, reruns), []string{"a=false", "b=false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the roll forward (task=reruns_stale) = %v, want %v: the column again, false on every task", got, want)
	}
}
