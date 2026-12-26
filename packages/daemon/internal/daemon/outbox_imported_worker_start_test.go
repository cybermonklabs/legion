package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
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
		  jsonb_build_object('outbox', jsonb_build_array(to_jsonb(o))),
		  '{"import_id":"a14636ce-54a0-4696-a656-8022d6d9bc70","plan":{"id":"998a471d-b93f-4d7e-a643-1c20c096783b","generation":1,"source":"owner","tasks":[{"id":"converted-test-a","role":"tester"}]}}'::jsonb,
		  '{"import_id":"a14636ce-54a0-4696-a656-8022d6d9bc70","plan_id":"998a471d-b93f-4d7e-a643-1c20c096783b"}'::jsonb,
		  $3
		from outbox o where o.id = $2`, reconcileRoot, mappedRow.ID, at); err != nil {
		t.Fatalf("record acceptance of the old tester's exact task import: %v", err)
	}
	var reads int
	readUnavailable := errors.New("the current task snapshot is unavailable")
	r.runner.readAffectedIssue = func(_ context.Context, key string) error {
		if key != reconcileRoot {
			t.Errorf("the queued row read %s, want %s", key, reconcileRoot)
		}
		reads++
		if reads == 1 {
			return readUnavailable
		}
		return nil
	}
	var delivered []core.EffectID
	r.runner.owedDelivered = func(_ context.Context, _ string, id core.EffectID, _ time.Time) error {
		delivered = append(delivered, id)
		return nil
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
}
