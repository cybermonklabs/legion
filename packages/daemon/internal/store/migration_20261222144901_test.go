package store

import (
	"reflect"
	"testing"
)

// 20261222144901_task_was_on_main adds plan_tasks.was_on_main, false on every row it meets, and
// changes nothing the release before reads: that release's read of plan_tasks, by the columns it
// names, reads each row as it did before the migration, and its insert, which names no was_on_main,
// leaves the column false. The way back drops the column, and the release before still reads every
// row as it wrote it. The control is the column itself, which is not there before the migration.
func TestTheWasOnMainMigrationLeavesEveryRowAsTheReleaseBeforeReadsIt(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskWasOnMainVersion-1)
	column := `select count(*)::text from information_schema.columns where table_name = 'plan_tasks' and column_name = 'was_on_main'`
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("plan_tasks holds %v was_on_main columns before the migration, want none", got)
	}
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
			values ('LEGION-913', 'LEGION-913', 'LEGION', 'on main', 'implementing', 1, 'in_progress', 'A', 1)`,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-913', 1, 1, 'owner', 'plan', 'owner', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, passed_head) values
			('LEGION-913', 1, 'a', 1, 'Build A.', '{}', 'done', '', 0, 'h0'),
			('LEGION-913', 1, 'b', 1, 'Build B.', '{a}', 'running', 'step', 1, '')`)
	// The release before's read of a task: the columns it names, none of them was_on_main.
	releaseBefore := `select task || ' ' || state || ' ' || running_kind || ' ' || position || ' ' || passed_head
		from plan_tasks where issue = 'LEGION-913' order by task`
	before := rowsAsText(t, st, releaseBefore)
	applyVersion(t, st, taskWasOnMainVersion)
	if got := rowsAsText(t, st, releaseBefore); !reflect.DeepEqual(got, before) {
		t.Fatalf("the release before reads %q after the migration, want %q as before it", got, before)
	}
	execAll(t, st, `insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
		values ('LEGION-913', 1, 'c', 1, 'Build C.', '{}', 'waiting', '', 0)`)
	if got, want := rowsAsText(t, st, `select task || ' ' || was_on_main from plan_tasks where issue = 'LEGION-913' order by task`),
		[]string{"a false", "b false", "c false"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("was_on_main after the migration = %q, want %q: no row observed on main, the release before's insert at the default", got, want)
	}
	runTheWaysBack(t, openWayBackConn(t, st), taskWasOnMainVersion-1, taskWasOnMainVersion, "LEGION")
	if got := rowsAsText(t, st, column); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the way back left %v of the migration's column, want none", got)
	}
	if got, want := rowsAsText(t, st, releaseBefore), append(before, "c waiting  0 "); !reflect.DeepEqual(got, want) {
		t.Fatalf("the release before reads %q after the way back, want %q", got, want)
	}
}
