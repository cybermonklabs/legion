package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// planTaskAttestsVersion is the version of the migration this file tests, so the test can migrate
// through everything before it whatever lands beside it.
const planTaskAttestsVersion = 20261209233918

// 20261209233918 adds plan_tasks.attests, the tasks each task's block names in attests, and
// back-fills nothing: a task the release before wrote reads none, so it attests what its needs
// resolve to, and that release's own insert, which names its columns and none of this one, still
// lands with none. The negative control is the read of the column before the migration, which the
// database refuses as a column it does not know.
//
// The way back drops the column and deletes this migration's version row, and runs a second time
// with no error; the roll forward then adds the column again, with none for every task. The
// control of the version row is the block without its delete: the roll forward then runs nothing,
// and the read of the column fails.
func TestThePlanTaskAttestsStartEmptyAndTheWayBackDropsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planTaskAttestsVersion-1)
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
	const attests = `select task || '=' || array_to_string(attests, ' ') from plan_tasks where issue = 'LEGION-208' order by task`
	if _, err := store.Pool().Exec(ctx, attests); err == nil || !strings.Contains(err.Error(), "attests") {
		t.Fatalf("reading attests before the migration = %v, want the column to be unknown", err)
	}

	migrateThrough(t, store, planTaskAttestsVersion)
	if got, want := rowsAsText(t, store, attests), []string{"a="}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the migration (task=attests) = %v, want %v: the row it found attests none", got, want)
	}
	exec(releaseBeforesTask)
	exec(`update plan_tasks set attests = '{a}' where issue = 'LEGION-208' and task = 'b'`)
	if got, want := rowsAsText(t, store, attests), []string{"a=", "b=a"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the release before's insert and this release's write = %v, want %v", got, want)
	}

	back := wayBackOf(t, planTaskAttestsVersion, "the attests of a plan task")
	exec(back)
	exec(back)
	const left = `select (select count(*) from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_tasks' and column_name = 'attests')::text || ' ' ||
		(select count(*) from schema_version where version = 20261209233918)::text`
	if got, want := rowsAsText(t, store, left), []string{"0 0"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back, run twice, the column and the version row count %v, want neither (%v)", got, want)
	}

	migrateThrough(t, store, planTaskAttestsVersion)
	if got, want := rowsAsText(t, store, attests), []string{"a=", "b="}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tasks after the roll forward (task=attests) = %v, want %v: the column again, attesting none", got, want)
	}
}
