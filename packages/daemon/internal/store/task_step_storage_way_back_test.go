package store

import (
	"slices"
	"testing"
)

const positionalTaskStorageVersion = 20261225051501

func TestTaskCutoverRemovesPositionalStorageAndRestoresEarlierRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261224031756)
	if _, err := st.Pool().Exec(ctx, `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'LEGION', 'A running issue', 'testing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'LEGION', 'A closed issue', 'done', 2, 'done', 'B', 2);
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at) values
			('LEGION-208', 1, 1, 'owner', '9d508dd6-2add-42bd-aa0e-d40e4f996514', 'legion-legion-legion-208-architect', now()),
			('LEGION-209', 2, 1, 'owner', 'ba16df9a-6907-4ad0-b924-93014f3b51c9', 'legion-legion-legion-209-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position) values
			('LEGION-208', 1, 'change', 1, 'Current work.', 'running', 'step', 2),
			('LEGION-209', 2, 'change', 1, 'Delivered work.', 'done', 'step', 2);
		insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent) values
			('LEGION-208', 1, 'change', 1, 'implementer', 'implementation', 'maker', 'implementer'),
			('LEGION-208', 1, 'change', 2, 'tester', 'testing', 'checker', 'tester'),
			('LEGION-209', 2, 'change', 1, 'implementer', 'implementation', 'previous-maker', 'implementer'),
			('LEGION-209', 2, 'change', 2, 'reviewer', 'review', 'previous-reviewer', 'reviewer');
		insert into phases (issue, role, claim, handoff_commit, verdict, entry, step_task, step_place, summary) values
			('LEGION-208', 'tester', 'legion-legion-legion-208-tester', '', '', 13, 'change', 2, 'Held for testing.'),
			('LEGION-209', 'reviewer', 'legion-legion-legion-209-reviewer', '0123456789012345678901234567890123456789', 'pass', 27, 'change', 2, 'Prior review.');
		insert into step_starts (issue, task, kind, place, starts, claim, run, generation, role, entry, branch, declared_wait)
		values ('LEGION-208', 'change', 'step', 2, 1, 'legion-legion-legion-208-tester', 'open', 1, 'tester', 13, 'legion/LEGION-208',
			jsonb_build_object('id', 'test-result-wait', 'waitingOn', 'The test result', 'wakeAt', now() + interval '1 hour',
				'declaredAt', now(), 'session', 'testing-session', 'takenEntry', 13, 'takenDelivery', 'testing-delivery')),
			('LEGION-209', 'change', 'step', 2, 1, 'legion-legion-legion-209-reviewer', 'ended', 2, 'reviewer', 27, 'legion/LEGION-209', null);
		insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		values ('LEGION-208', 'notice', '{"kind":"check-waits","role":"architect","summary":"The test result is owed"}', 0, now(), '');
	`); err != nil {
		t.Fatalf("seed running and closed work on the earlier schema: %v", err)
	}

	const positionalSchema = `select 'plan_steps' where to_regclass('public.plan_steps') is not null
		union all select table_name || '.' || column_name from information_schema.columns
		where table_schema = 'public' and (table_name, column_name) in (
			('plan_tasks', 'position'), ('plan_tasks', 'join_reported'), ('plan_tasks', 'join_return_to'),
			('phases', 'step_place'), ('step_starts', 'place')) order by 1`
	const steps = `select to_jsonb(s)::text from plan_steps s order by issue, generation, task, position`
	const phases = `select to_jsonb(p)::text from phases p order by issue, role, step_task, step_place`
	const tasks = `select row(issue, generation, task, position, join_reported, join_return_to)::text
		from plan_tasks order by issue, generation, task`
	const runs = `select to_jsonb(r)::text from step_starts r order by issue, generation, task, kind, place, starts`
	const sourceWait = `select declared_wait::text from step_starts where issue = 'LEGION-208' and run = 'open'`
	const sourceNotice = `select payload::text from outbox where issue = 'LEGION-208' and kind = 'notice'`
	oldSchema := rowsAsText(t, st, positionalSchema)
	if len(oldSchema) != 6 {
		t.Fatalf("earlier schema has %v, want the step table and five positional columns", oldSchema)
	}
	oldSteps, oldPhases := rowsAsText(t, st, steps), rowsAsText(t, st, phases)
	oldTasks, oldRuns := rowsAsText(t, st, tasks), rowsAsText(t, st, runs)
	oldWait, oldNotice := rowsAsText(t, st, sourceWait), rowsAsText(t, st, sourceNotice)
	if len(oldSteps) != 4 || len(oldPhases) != 2 || len(oldTasks) != 2 || len(oldRuns) != 2 || len(oldWait) != 1 || len(oldNotice) != 1 {
		t.Fatalf("earlier store has %d steps, %d phases, %d tasks, %d runs, %d waits and %d notices",
			len(oldSteps), len(oldPhases), len(oldTasks), len(oldRuns), len(oldWait), len(oldNotice))
	}

	if applied, err := st.Migrate(ctx); err != nil || applied == 0 {
		t.Fatalf("apply the cutover migrations: %d applied, error %v", applied, err)
	}
	if got := rowsAsText(t, st, positionalSchema); len(got) != 0 {
		t.Fatalf("cutover left public positional storage %v", got)
	}
	const importedWait = `select (run->'declared_wait')::text from task_workflow_imports i,
		lateral jsonb_array_elements(i.legacy->'runs') run where i.issue = 'LEGION-208' and run->>'run' = 'open'`
	const importedNotice = `select (owed->'payload')::text from task_workflow_imports i,
		lateral jsonb_array_elements(i.legacy->'outbox') owed where i.issue = 'LEGION-208' and owed->>'kind' = 'notice'`
	if waits := rowsAsText(t, st, importedWait); !slices.Equal(waits, oldWait) {
		t.Errorf("cutover wait = %v, want the original declaration and deadline %v", waits, oldWait)
	}
	if notices := rowsAsText(t, st, importedNotice); !slices.Equal(notices, oldNotice) {
		t.Errorf("cutover notices = %v, want one original notice for its architect %v", notices, oldNotice)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, positionalTaskStorageVersion, "the task cutover")); err != nil {
		t.Fatalf("run the positional storage migration's way back: %v", err)
	}
	for _, check := range []struct {
		query string
		want  []string
	}{
		{positionalSchema, oldSchema}, {steps, oldSteps}, {phases, oldPhases}, {tasks, oldTasks}, {runs, oldRuns},
	} {
		if got := rowsAsText(t, st, check.query); !slices.Equal(got, check.want) {
			t.Errorf("earlier reader %s returned %v after rollback, want %v", check.query, got, check.want)
		}
	}
}
