package store

import (
	"reflect"
	"testing"
)

// 20261222043544_task_merger_debts gives an issue that owes its merger's completion the debt on the
// one task of its generation with a merge run, at that run's highest entry; it gives none to a task
// with no merge run, nor to an issue that owes none, nor to an earlier generation; and every kept
// start reads no sign-off mark. Its way back drops both columns and leaves the issue's own mark as
// the release before reads it. Its control is a fill that reads the issue's mark alone, which gives
// every task of LEGION-901 a debt.
func TestTheTaskMergerDebtsMigrationGivesTheOwedDebtToTheTaskThatMerged(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskMergerDebtsVersion-1)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, merger_completion_owed) values
		('LEGION-901', 'LEGION-901', 'LEGION', 'owes', 'verifying', 2, 'testing', 'A', 1, 'acme/widgets', 'acme/widgets', 'main', true),
		('LEGION-902', 'LEGION-902', 'LEGION', 'owes none', 'verifying', 1, 'testing', 'A', 1, 'acme/widgets', 'acme/widgets', 'main', false)`)
	execAll(t, st, `insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
		('LEGION-901', 1, 1, 'owner', 'plan-901', 'owner', now()),
		('LEGION-901', 2, 1, 'owner', 'plan-901', 'owner', now()),
		('LEGION-902', 1, 1, 'owner', 'plan-902', 'owner', now())`)
	execAll(t, st, `insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, needs) values
		('LEGION-901', 1, 'm', 1, 'M', 'done', 'merge', 0, '{x}'),
		('LEGION-901', 2, 'm', 1, 'M', 'done', 'merge', 0, '{x}'),
		('LEGION-901', 2, 'x', 1, 'X', 'done', 'step', 1, '{}'),
		('LEGION-902', 1, 'm', 1, 'M', 'done', 'merge', 0, '{}')`)
	execAll(t, st, `insert into step_starts (issue, task, kind, place, starts, claim, run, generation, entry, branch, role) values
		('LEGION-901', 'm', 'merge', 0, 1, 'legion-legion-legion-901-merger', 'ended', 1, 1, 'legion/LEGION-901', 'merger'),
		('LEGION-901', 'm', 'merge', 0, 1, 'legion-legion-legion-901-merger', 'ended', 2, 3, 'legion/LEGION-901', 'merger'),
		('LEGION-901', 'm', 'merge', 0, 2, 'legion-legion-legion-901-merger', 'ended', 2, 4, 'legion/LEGION-901', 'merger'),
		('LEGION-901', 'x', 'step', 1, 1, 'legion-legion-legion-901-implementer', 'ended', 2, 2, 'legion/LEGION-901', 'implementer'),
		('LEGION-902', 'm', 'merge', 0, 1, 'legion-legion-legion-902-merger', 'ended', 1, 5, 'legion/LEGION-902', 'merger')`)
	applyVersion(t, st, taskMergerDebtsVersion)
	const debts = `select issue || '/' || generation || '/' || task || ' ' || merger_owed_entry || ' ' || start_after_sign_off
		from plan_tasks order by issue, generation, task`
	if got, want := rowsAsText(t, st, debts), []string{
		"LEGION-901/1/m 0 false", "LEGION-901/2/m 4 false", "LEGION-901/2/x 0 false", "LEGION-902/1/m 0 false",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the debts after the migration = %q, want %q: the owing issue's task that merged at its current generation, at its newest merge run's entry, alone", got, want)
	}
	runTheWaysBack(t, openWayBackConn(t, st), taskMergerDebtsVersion-1, taskMergerDebtsVersion, "LEGION")
	if got := rowsAsText(t, st, `select count(*)::text from information_schema.columns
		where table_name = 'plan_tasks' and column_name in ('merger_owed_entry', 'start_after_sign_off')`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("the way back left %v of the migration's columns, want none", got)
	}
	if got := rowsAsText(t, st, `select key || ' ' || merger_completion_owed from issues order by key`); !reflect.DeepEqual(got,
		[]string{"LEGION-901 true", "LEGION-902 false"}) {
		t.Fatalf("the issues' marks after the way back = %q, want them as the release before wrote them", got)
	}
}
