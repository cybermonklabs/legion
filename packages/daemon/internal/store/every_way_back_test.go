package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func TestEveryWayBackIsSQLThatPostgreSQLRuns(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	chain, err := migrations.WaysBackAbove(0)
	if err != nil {
		t.Fatalf("read the ways back: %v", err)
	}
	if len(chain) == 0 {
		t.Fatal("no embedded migration carries a way back, so the chain would pass while running nothing")
	}
	conn := openWayBackConn(t, st)
	const prose = "Way back, with every daemon sharing this database stopped:\n"
	_, err = conn.run(t, prose+chain[0].Block, "")
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "42601" {
		t.Fatalf("the way back of %s with a line of prose before it = %v, want a syntax error (42601): the run cannot see a block that holds prose",
			chain[0].Name, err)
	}
	runTheWaysBack(t, conn, 0, 0, "ACME")
}

const attestationBlockIdentityRelease = "the release that binds attestations to the registered plan"

func TestAttestationIdentityMigrationRollsBackAndReapplies(t *testing.T) {
	t.Parallel()
	const version = AttestationBlockIdentityVersion
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-1', 1, 'a', 1, 'Work', 'waiting'), ('LEGION-1', 1, 'c', 1, 'Check', 'waiting')`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
		 values ('LEGION-1', 1, 'a', 'c', 1, 2, 3, 'source', 'read', 'pass', ''), ('LEGION-1', 1, 'a', 'c', 2, 5, 3, 'source', 'read', 'pass', '')`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role) values
		 ('LEGION-1', 1, 'c', 'step', 1, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f"}', 2, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}', 5, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 2, 'legion-legion-legion-1-reviewer', now(), 'ended', '{"id": "9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"}', 5, 'legion/LEGION-1', 'reviewer')`)
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, `select position || ':' || step_id from task_attestations order by position`); !slices.Equal(got, []string{"1:3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f", "2:"}) {
		t.Fatalf("the upgrade named the steps %v, want the one run of place 1 and none for place 2", got)
	}
	execAll(t, st,
		`update plan_tasks set block_id = 'LEGION-1/plan-md#' || task || '@2'`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head,
		     verdict, report, task_block_id, attester_block_id, step_id)
		 values ('LEGION-1', 1, 'a', 'c', 1, 1, 0, 'source', 'read', 'fail', '',
		     'LEGION-1/plan-md#a@2', 'LEGION-1/plan-md#c@2', 'edd9409c-d488-4da1-a3d0-79f99bd689ae')`)
	execAll(t, st, wayBackOf(t, version, attestationBlockIdentityRelease))
	if got := rowsAsText(t, st, `select verdict from task_attestations`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("rollback read %v, want only the verdict of the current task incarnations", got)
	}
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, `select version::text from schema_version where version = `+strconv.Itoa(version)); len(got) != 1 {
		t.Fatalf("the roll forward recorded %v, want the attestation identity migration", got)
	}
	if got := rowsAsText(t, st, `select verdict from task_attestations where task_block_id = '' and attester_block_id = '' and step_id = ''`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("roll-forward read %v, want the preserved verdict with no invented identity", got)
	}
}

const preparationWaitVersion = 20261225232622

func TestThePreparationWaitRollsBackToTheSavedJoinStart(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, preparationWaitVersion)
	execAll(t, st, planSQL("LEGION-1", "a:running:step:2")...)
	execAll(t, st, `update plan_tasks set step_wait = 'preparation', step_wait_since = now(), start_reason = 'Add a preparer.',
		step_wait_from = 'reviewing', start_task = 'Keep the saved review instructions.', start_report = 'Read the pinned input.',
		start_pull_known = true where issue = 'LEGION-1' and task = 'a'`)
	execAll(t, st,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('notice', 'LEGION-1', '{"kind": "task-preparation-wait", "role": "architect", "reason": "Task a needs a step that can prepare its branch."}'::jsonb, 0, now(), '')`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		 values ('notice', 'LEGION-1', '{"kind": "task-stopped", "role": "architect", "reason": "Task a stopped."}'::jsonb, 0, now(), '')`)
	const noticeKinds = `select payload->>'kind' from outbox where kind = 'notice' order by id`
	if got := rowsAsText(t, st, noticeKinds); !slices.Equal(got, []string{"task-preparation-wait", "task-stopped"}) {
		t.Fatalf("the fixture queues %v, want this release's own notice kind beside a kind the release before takes", got)
	}
	const savedStart = `select state || ':' || position || ':' || step_wait || ':' || step_wait_from || ':'
		|| start_task || ':' || start_report || ':' || start_pull_known::text from plan_tasks where issue = 'LEGION-1' and task = 'a'`
	const saved = ":reviewing:Keep the saved review instructions.:Read the pinned input.:true"
	if got := rowsAsText(t, st, savedStart); !slices.Equal(got, []string{"running:2:preparation" + saved}) {
		t.Fatalf("the fixture has saved start %v, want a preparation wait at step 2 with the saved instructions", got)
	}
	block := wayBackOf(t, preparationWaitVersion, "the release that waits for a preparation step")
	for run := 1; run <= 2; run++ {
		execAll(t, st, block)
		if got := rowsAsText(t, st, savedStart); !slices.Equal(got, []string{"running:2:join" + saved}) {
			t.Fatalf("after run %d of the way back the saved start is %v, want the original instructions in a join wait at step 2", run, got)
		}
		if got := rowsAsText(t, st, noticeKinds); !slices.Equal(got, []string{"task-stopped"}) {
			t.Fatalf("after run %d of the way back the outbox queues %v, want the task-preparation-wait row gone and task-stopped kept: "+
				"the release before rejects this release's kind on every attempt", run, got)
		}
	}
}

func TestPlanMergeVetoDefaultsOnUpgradeAndSurvivesRollForward(t *testing.T) {
	t.Parallel()
	const version = migrations.PlanMergeVeto
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
		 values ('LEGION-1', 1, 'a', 1, 'Write a.', '{}', 'waiting'),
		        ('LEGION-1', 1, 'b', 1, 'Check a.', '{a}', 'waiting')`)
	if _, err := st.Pool().Exec(ctx, `select merge_veto from plan_tasks`); err == nil {
		t.Fatal("the predecessor already has merge_veto")
	}
	applyVersion(t, st, version)
	const vetoes = `select task || ':' || merge_veto::text from plan_tasks where issue = 'LEGION-1' order by task`
	if got := rowsAsText(t, st, vetoes); !slices.Equal(got, []string{"a:false", "b:false"}) {
		t.Fatalf("the upgraded tasks' vetoes = %v, want none: a plan written before the column vetoes no merge", got)
	}
	records := record.NewStore()
	merging := func(when string) string {
		t.Helper()
		var merging string
		var ok bool
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			stored, err := records.Plan(ctx, tx, "LEGION-1", 1)
			if err != nil {
				return err
			}
			merging, ok = stored.MergingTask()
			return nil
		}); err != nil {
			t.Fatalf("read the plan %s: %v", when, err)
		}
		if !ok {
			return "none"
		}
		return merging
	}
	applyVersion(t, st, preparationWaitVersion)
	execAll(t, st, `update plan_tasks set merge_veto = true where issue = 'LEGION-1' and task = 'b'`,
		wayBackOf(t, preparationWaitVersion, "the release that waits for a preparation step"))
	if n := timesRecorded(t, st, version); n != 1 {
		t.Fatalf("the way back left %d records for the retained veto column, want one", n)
	}
	if n := timesRecorded(t, st, preparationWaitVersion); n != 0 {
		t.Fatalf("the way back left %d records for the preparation-wait migration, want none", n)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll the store forward through the embedded migrations: %v", err)
	}
	if n, err := st.Migrate(ctx); err != nil || n != 0 {
		t.Fatalf("the roll-forward run again applied %d migrations, %v, want none: the first run left the store at the newest migration", n, err)
	}
	if got := rowsAsText(t, st, vetoes); !slices.Equal(got, []string{"a:false", "b:true"}) {
		t.Fatalf("the tasks' vetoes after the roll-forward = %v, want b's stored choice kept", got)
	}
	if got := merging("after the roll-forward"); got != "none" {
		t.Fatalf("the plan's merging task after the roll-forward = %q, want none: b is the only task no other task needs, and it vetoes its merge", got)
	}
	execAll(t, st, `update plan_tasks set merge_veto = false where issue = 'LEGION-1' and task = 'b'`)
	if got := merging("with the veto taken off"); got != "b" {
		t.Fatalf("the plan's merging task with the veto taken off = %q, want b: the control shows the veto, not the plan's shape, holds the merge", got)
	}
}
