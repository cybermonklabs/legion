package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const positionalTaskStorageVersion = 20261228153504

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
	execAll(t, st, wayBackOf(t, 20270101215500, "step end times"))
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

func TestTaskCutoverKeepsDistinctRunsAndJoinReportsThroughReapply(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261224031756)
	const issue = "LEGION-210"
	execAll(t, st, `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-210', 'LEGION-210', 'LEGION', 'Two checks', 'testing', 1, 'in_progress', 'A', 1);
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-210', 1, 1, 'owner', '9d508dd6-2add-42bd-aa0e-d40e4f996514', 'legion-legion-legion-210-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position, join_reported, join_return_to)
		values ('LEGION-210', 1, 'work', 1, 'Test twice.', 'running', 'step', 2, '{2}', 1);
		insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent, together) values
			('LEGION-210', 1, 'work', 1, 'implementer', 'implementation', '', 'implementer', false),
			('LEGION-210', 1, 'work', 2, 'tester', 'testing', 'first', 'tester', false),
			('LEGION-210', 1, 'work', 3, 'tester', 'testing', 'second', 'tester-2', true);
		insert into phases (issue, role, claim, handoff_commit, verdict, entry, step_task, step_place) values
			('LEGION-210', 'tester', 'legion-legion-legion-210-tester', '', 'fail', 11, 'work', 2),
			('LEGION-210', 'tester', 'legion-legion-legion-210-tester-2', '', '', 12, 'work', 3);
		insert into step_starts (issue, generation, task, kind, place, starts, claim, run, role, entry, branch) values
			('LEGION-210', 1, 'work', 'step', 2, 1, 'legion-legion-legion-210-tester', 'ended', 'tester', 11, 'topic'),
			('LEGION-210', 1, 'work', 'step', 3, 1, 'legion-legion-legion-210-tester-2', 'open', 'tester', 12, 'topic')`)
	records := record.NewStore()
	for pass := range 2 {
		if n, err := st.Migrate(ctx); err != nil || n == 0 {
			t.Fatalf("cutover %d applied %d migrations: %v", pass, n, err)
		}
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			plan, err := records.Plan(ctx, tx, issue, 1)
			if err != nil {
				return err
			}
			if plan == nil || len(plan.Steps["work"]) != 3 || len(plan.Tasks) != 1 ||
				plan.Tasks[0].Place.Position != 2 || !slices.Equal(plan.Tasks[0].JoinReported, []int{2}) || plan.Tasks[0].JoinReturnTo != 1 {
				t.Fatalf("retained plan on pass %d = %+v", pass, plan)
			}
			phases, err := records.Phases(ctx, tx, issue)
			if err != nil {
				return err
			}
			runs, err := records.Runs(ctx, tx, []string{issue})
			if err != nil {
				return err
			}
			if len(phases) != 2 || len(runs) != 2 {
				t.Fatalf("wanted both tester entries, got phases %+v, runs %+v", phases, runs)
			}
			for i, pos := range []int{2, 3} {
				if phases[i].StepPlace != pos || runs[i].Ref.Position() != pos || runs[i].Ref.Starts() != 1 ||
					runs[i].Entry.Entry != int64(11+i) || phases[i].Entry != runs[i].Entry.Entry {
					t.Fatalf("lost tester %d: phase %+v, run %+v", pos, phases[i], runs[i])
				}
			}
			if pass == 1 {
				if phases[1].Summary != "Checked again." || runs[1].Mark != record.RunEnded {
					t.Fatalf("lost writes through rollback: phase %+v, run %+v", phases[1], runs[1])
				}
				return nil
			}
			phases[1].Summary = "Checked again."
			if err := records.PutPhase(ctx, tx, phases[1]); err != nil {
				return err
			}
			if _, ended, err := records.EndRun(ctx, tx, runs[1].Ref, ""); err != nil || !ended {
				t.Fatalf("end second check: %t, %v", ended, err)
			}
			return records.ReportJoinedStep(ctx, tx, issue, 1, "work", 3, 0)
		}); err != nil {
			t.Fatal(err)
		}
		if pass == 0 {
			execAll(t, st, wayBackOf(t, positionalTaskStorageVersion, "the task cutover"))
			if got := rowsAsText(t, st, `select join_reported::text from plan_tasks`); !slices.Equal(got, []string{"{2,3}"}) {
				t.Fatalf("earlier reader got reports %v, want both checks", got)
			}
			execAll(t, st, `update plan_tasks set join_reported = '{2}'`)
		}
	}
}

func TestTaskCutoverReapplyProtectsSealedImportsAndOwedReports(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261224031756)
	execAll(t, st, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		select key, 'LEGION', key, 'Original', 'admitted', 1, 'todo', 'A', 1
		from (values ('LEGION-211'), ('LEGION-212'), ('LEGION-213'), ('LEGION-214')) seed(key)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	execAll(t, st,
		`update task_workflow_imports set payload = jsonb_build_object('import_id', import_id) where issue in ('LEGION-211', 'LEGION-212')`,
		`update task_workflow_imports set receipt = payload, imported_at = now() where issue = 'LEGION-212'`,
		`insert into task_workflow_import_reports (issue, attempt, launch, session, facts)
		 values ('LEGION-213', '2ecf03d0-1982-4ede-b8be-d72573359c81', 1, 'session', '{"summary":"Saved"}')`)
	const frozen = `select row(to_jsonb(i), to_jsonb(r))::text from task_workflow_imports i
		left join task_workflow_import_reports r using (issue) where i.issue <> 'LEGION-214' order by i.issue`
	before := rowsAsText(t, st, frozen)
	if len(before) != 3 {
		t.Fatalf("want a sealed import, an acknowledged import and a pending report, got %v", before)
	}
	execAll(t, st, wayBackOf(t, positionalTaskStorageVersion, "the task cutover"),
		`update issues set title = 'Edited during rollback'`, `update issues set phase = 'done' where key = 'LEGION-214'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, frozen); !slices.Equal(got, before) {
		t.Fatalf("reapply changed a sealed request or a report: got %v, want %v", got, before)
	}
	if got := rowsAsText(t, st, `select issue from task_workflow_imports where issue = 'LEGION-214'`); len(got) != 0 {
		t.Fatalf("the closed issue still owes an import: %v", got)
	}
}

func TestTaskCutoverRecapturesOtherProjectBeforeRepack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261224031756)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'First project', 'admitted', 1, 'todo', 'A', 1),
		('OTHER-1', 'OTHER-1', 'OTHER', 'Before', 'testing', 1, 'in_progress', 'B', 1)`)
	migrateThrough(t, st, 20261228153458)
	const title = `select legacy->'issue'->>'title' from task_workflow_imports where issue = 'OTHER-1'`
	if got := rowsAsText(t, st, title); !slices.Equal(got, []string{"Before"}) {
		t.Fatalf("missing initial capture: %v", got)
	}
	other, err := st.TakeProject(ctx, "OTHER", ProjectLockOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release(context.WithoutCancel(ctx))
	if err := other.NameBoot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	execAll(t, st, `update issues set title = 'Second writer' where key = 'OTHER-1'`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, run, role, entry, branch, declared_wait)
		values ('OTHER-1', 1, 'a', 'step', 2, 1, 'legion-other-other-1-tester', 'open', 'tester', 7, 'topic', '{"id":"new-wait"}')`,
		`insert into outbox (issue, kind, payload, attempts, next_at, last_error)
		 values ('OTHER-1', 'supervise', '{"op":"start","role":"tester","planTask":"a","entry":7,"generation":1}', 0, now(), '')`)
	if _, err := st.Migrate(ctx); err == nil || !strings.Contains(err.Error(), "OTHER") {
		t.Fatalf("cutover with the earlier daemon serving OTHER returned %v", err)
	}
	if timesRecorded(t, st, positionalTaskStorageVersion) != 0 {
		t.Fatal("the migration committed while another writer held the earlier schema")
	}
	execAll(t, st, `update issues set title = 'Before retry' where key = 'OTHER-1'`)
	if err := other.Release(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got := rowsAsText(t, st, title); !slices.Equal(got, []string{"Before retry"}) {
		t.Fatalf("second project kept the stale capture: %v", got)
	}
	// The capture holds each row as the cutover read it. The outbox's first-attempt and publish-nonce
	// columns come in later migrations, so the row as it stands now is compared without them.
	if got := rowsAsText(t, st, `select i.legacy->'runs'->0->'declared_wait'->>'id' from task_workflow_imports i
		join outbox o on o.issue = i.issue and o.kind = 'supervise' and o.first_reading is null and o.task_check_failure is null
		where i.issue = 'OTHER-1' and i.legacy->'outbox' @> jsonb_build_array(to_jsonb(o) - array['first_reading', 'task_check_failure', 'first_attempt_at', 'publish_nonce'])`); !slices.Equal(got, []string{"new-wait"}) {
		t.Fatalf("the final capture did not include the other writer's wait and exact owed start: %v", got)
	}
}

func TestTaskCutoverRetainsOnlyTheStillOwedPreparation(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, 20261224031756)
	execAll(t, st, `insert into issues (key,tree,project,title,phase,generation,status,rank,last_dispatch_seq)
		values ('LEGION-218','LEGION-218','LEGION','Waiting for inputs','implementing',2,'in_progress','C',1)`,
		`insert into issue_plans (issue,generation,version,source,artifact_id,given_by,given_at)
		values ('LEGION-218',2,1,'owner','plan','owner',now())`,
		`insert into plan_tasks (issue,generation,task,plan_version,block_text,state,running_kind,position,step_wait,step_wait_since,join_attempt)
		values ('LEGION-218',2,'change',1,'Join inputs','running','step',1,'join',now(),1)`,
		`insert into plan_steps (issue,generation,task,position,role,type) values ('LEGION-218',2,'change',1,'implementer','implementation')`,
		`insert into outbox (issue,kind,payload,attempts,next_at,last_error) values
		('LEGION-218','task_branch','{"generation":1,"task":"change","attempt":2}',0,now(),''),
		('LEGION-218','task_branch','{"generation":2,"task":"change","attempt":1}',0,now(),''),
		('LEGION-218','task_branch','{"generation":2,"task":"change","attempt":2,"heads":{"a":"0123456789012345678901234567890123456789"}}',2,now(),'retry')`)
	want := rowsAsText(t, st, `select to_jsonb(o)::text from outbox o where kind = 'task_branch' and payload ? 'heads'`)
	if len(want) != 1 {
		t.Fatalf("expected one preparation with its saved inputs, got %v", want)
	}
	migrateThrough(t, st, 20261224031758)
	execAll(t, st, `update plan_tasks set join_attempt = 2 where issue = 'LEGION-218' and task = 'change'`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	got := rowsAsText(t, st, `select o::text from task_workflow_imports i, jsonb_array_elements(i.legacy->'outbox') o
		where i.issue = 'LEGION-218' and o->>'kind' = 'task_branch'`)
	if !slices.Equal(got, want) {
		t.Fatalf("retained preparations = %v, want the one still owed with its original identity %v", got, want)
	}
	if all := rowsAsText(t, st, `select id::text from task_branch_rows_removed where issue = 'LEGION-218'`); len(all) != 3 {
		t.Fatalf("the rollback archive lost a row: %v", all)
	}
}
