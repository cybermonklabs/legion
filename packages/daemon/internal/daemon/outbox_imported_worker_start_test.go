package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestImportedWorkerStartWaitsForTheCurrentTaskRead(t *testing.T) {
	t.Parallel()
	r := newNewsReconcileRig(t)
	r.member(reconcileRoot, "", phase.Testing)
	r.told(reconcileRoot, record.AudienceHolder, 5)
	steps := r.runningPlan(
		runningTask{id: "a", steps: "implementer tester", at: 2},
		runningTask{id: "b", steps: "implementer tester", at: 2},
	)
	mapped := agentToken(t, planAgent(steps["a"][1]))
	unmapped := agentToken(t, planAgent(steps["b"][1]))
	r.stepRow(claim.RoleTester, mapped, "a", 2, 2)
	r.stepRow(claim.RoleTester, unmapped, "b", 2, 3)
	if mapped == unmapped {
		t.Fatal("the two stored task starts must belong to different claims")
	}

	const oldEffect = 701
	const staleEffect = 700
	at := time.Now().UTC()
	queue := func(token claim.Token, task string, entry, effect int64) record.OutboxRow {
		t.Helper()
		row := mustOutboxRow(t, reconcileRoot, record.SuperviseRequest{Op: "start", Tree: reconcileRoot,
			Role: claim.RoleTester, Claim: token, Task: "Test " + task + ".", PlanTask: task,
			Generation: 1, Phase: phase.Testing, Entry: entry, OwedEffect: effect}, at)
		r.inTx(func(tx pgx.Tx) error {
			var err error
			row.ID, err = r.records.EnqueueID(r.ctx, tx, row)
			return err
		})
		return row
	}
	staleRow := queue(mapped, "a", 1, staleEffect)
	mappedRow := queue(mapped, "a", 2, oldEffect)
	unmappedRow := queue(unmapped, "b", 3, 0)
	if _, err := r.pool.Exec(t.Context(), `
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		select $1, 'LEGION', 'a14636ce-54a0-4696-a656-8022d6d9bc70', 1,
		  '[{"id":"converted-test-a","generation":1,"legacy_task":"a","legacy_place":2,"role":"tester"}]'::jsonb,
		  jsonb_build_object('outbox', jsonb_build_array(to_jsonb(o)), 'runs',
		    (select jsonb_agg(to_jsonb(r) - 'attempt') from retained_runs r where r.issue = o.issue and r.run = 'open')),
		  '{"import_id":"a14636ce-54a0-4696-a656-8022d6d9bc70","plan":{"id":"998a471d-b93f-4d7e-a643-1c20c096783b","generation":1,"source":"owner","tasks":[{"id":"converted-test-a","role":"tester"}]}}'::jsonb,
		  '{"import_id":"a14636ce-54a0-4696-a656-8022d6d9bc70","plan_id":"998a471d-b93f-4d7e-a643-1c20c096783b"}'::jsonb,
		  $3
		from outbox o where o.id = $2`, reconcileRoot, mappedRow.ID, at); err != nil {
		t.Fatalf("record acceptance of the old tester's exact task import: %v", err)
	}
	st := openOutboxStore(t, r.pool)
	native := newIssueRig(t)
	native.sup.store, native.sup.deps.Store = st, st
	const task = "converted-test-a"
	take, err := st.ReserveTaskTake(t.Context(), reconcileRoot, task, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(t.Context(), take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &archivedStartAuthority{team: take.TeamRun}
	w := &workflowRuntime{pool: r.pool, bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: native.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: reconcileRoot, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: task, Role: "tester", Type: "testing"}}}}
	slot := dispatch.WorkflowTaskSlot{Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	var reads int
	readUnavailable := errors.New("the current task snapshot is unavailable")
	r.runner.readAffectedIssue = func(ctx context.Context, key string) error {
		if key != reconcileRoot {
			t.Errorf("the queued row read %s, want %s", key, reconcileRoot)
		}
		reads++
		if reads == 1 {
			return readUnavailable
		}
		return w.launchSelectedTask(ctx, snapshot, slot)
	}
	var delivered []core.EffectID
	r.runner.owedDelivered = func(_ context.Context, _ string, id core.EffectID, _ time.Time) error {
		delivered = append(delivered, id)
		return nil
	}
	assertPending := func(reason string) {
		t.Helper()
		if err := r.runner.runRow(t.Context(), mappedRow); err != nil {
			t.Fatalf("run the archived row while %s: %v", reason, err)
		}
		if _, found := r.sup.Machine(mapped); found || len(r.rt.CallsOf("Spawn")) != 0 || len(delivered) != 0 || reads != 0 {
			t.Fatalf("while %s: mapped worker exists %t, runtime %v, retired obligations %v, reads %d", reason, found, r.rt.Methods(), delivered, reads)
		}
		if row, found := outboxRowOf(t, r.pool, mappedRow.ID); !found || row.ID != mappedRow.ID {
			t.Fatalf("lost archived start %d while %s", mappedRow.ID, reason)
		}
		if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = $2 where id = $1`, mappedRow.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.pool.Exec(t.Context(), `update task_workflow_imports set receipt = null, imported_at = null where issue = $1`, reconcileRoot); err != nil {
		t.Fatal(err)
	}
	assertPending("the import is unacknowledged")
	if _, err := r.pool.Exec(t.Context(), `update task_workflow_imports set imported_at = now(),
		receipt = jsonb_build_object('import_id', import_id, 'plan_id', payload->'plan'->>'id') where issue = $1`, reconcileRoot); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(t.Context(), `insert into task_workflow_import_reports (issue, attempt, launch, session, facts)
		values ($1, '166e011c-ad46-4c4d-8bc7-7989301e4d29', 1, 'original', '{}')`, reconcileRoot); err != nil {
		t.Fatal(err)
	}
	assertPending("the retained report is unacknowledged")
	if _, err := r.pool.Exec(t.Context(), `update task_workflow_import_reports set receipt = '{"status":"accepted"}' where issue = $1`, reconcileRoot); err != nil {
		t.Fatal(err)
	}
	if err := r.runner.runRow(t.Context(), mappedRow); err != nil {
		t.Fatalf("run the mapped row with Dispatch unavailable: %v", err)
	}
	mappedMachine, found := r.sup.Machine(mapped)
	if found {
		testwait.Returns(t, "the old mapped tester's start to finish", mappedMachine.Wait)
	}
	if found || len(r.rt.CallsOf("Spawn")) != 0 || len(delivered) != 0 || reads != 1 {
		t.Fatalf("failed Dispatch read: mapped worker exists %t, runtime %v, retired obligations %v, reads %d",
			found, r.rt.Methods(), delivered, reads)
	}
	var lastError string
	if err := r.pool.QueryRow(t.Context(), `select last_error from outbox where id = $1`, mappedRow.ID).Scan(&lastError); err != nil || !strings.Contains(lastError, readUnavailable.Error()) {
		t.Fatalf("mapped row %d did not retain its read failure: %q, %v", mappedRow.ID, lastError, err)
	}
	if err := r.runner.runRow(t.Context(), staleRow); err != nil {
		t.Fatalf("run the older entry that the legacy fence rejects: %v", err)
	}
	if _, found := r.sup.Machine(mapped); found || reads != 1 {
		t.Fatalf("the stale entry started its worker or reached Dispatch: claim exists %t, reads %d", found, reads)
	}
	if err := r.runner.runRow(t.Context(), unmappedRow); err != nil {
		t.Fatalf("run the other tester's supported start: %v", err)
	}
	machine, found := r.sup.Machine(unmapped)
	if !found {
		t.Fatal("the unmapped tester lost its supported start")
	}
	testwait.Returns(t, "the supported tester to finish starting", machine.Wait)
	if got := machine.Claim(); len(r.rt.CallsOf("Spawn")) != 1 || got.Pending == nil || got.Pending.PlanTask != "b" || got.Pending.Entry != 3 || reads != 1 {
		t.Fatalf("the supported start produced claim %+v, runtime %v, Dispatch reads %d", got, r.rt.Methods(), reads)
	}

	if _, err := r.pool.Exec(t.Context(), `update outbox set next_at = $2 where id = $1`, mappedRow.ID, at); err != nil {
		t.Fatalf("make the retained row eligible for the second read: %v", err)
	}
	if err := r.runner.runRow(t.Context(), mappedRow); err != nil {
		t.Fatalf("run the mapped row with Dispatch recovered: %v", err)
	}
	if _, found := r.sup.Machine(mapped); found || len(r.rt.CallsOf("Spawn")) != 1 || reads != 2 {
		t.Fatalf("successful handoff started the old process: claim exists %t, runtime %v, reads %d", found, r.rt.Methods(), reads)
	}
	if len(delivered) != 2 || delivered[0] != staleEffect || delivered[1] != oldEffect {
		t.Fatalf("retired obligations = %v, want the stale start and the successfully handed-off start", delivered)
	}
	if _, found := outboxRowOf(t, r.pool, mappedRow.ID); found {
		t.Fatalf("mapped row %d remained after its current issue read succeeded", mappedRow.ID)
	}
	if err := w.launchSelectedTask(t.Context(), snapshot, slot); err != nil {
		t.Fatal(err)
	}
	launch, found, err := st.LatestTaskLaunch(t.Context(), reconcileRoot, task, custodyTestAttempt)
	if err != nil || !found || launch.ProcessGeneration == 0 || launch.Launch != 1 || len(native.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("native tester after handoff and replay: launch %+v, found %t, error %v, calls %v", launch, found, err, native.rt.Methods())
	}
}

type archivedStartAuthority struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	team string
}

func (c *archivedStartAuthority) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != reconcileRoot || attempt != custodyTestAttempt || number != 1 || binding.TeamRun != c.team || binding.BindingID == "" || binding.ReadinessRevision != 6 {
		return report.Confirmation{}, errors.New("confirmation did not identify the original tester's task")
	}
	return report.Confirmation{Placement: &report.Placement{Workspace: "issue", PlaceKey: issue}}, nil
}
