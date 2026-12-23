package record

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A core-owned wait (plan_tasks.agent_wait_effect > 0) and a legacy wait (zero) are both read as
// steps that wait for their agent, in one FIFO order, each carrying its marker: the legacy hand-on
// must see the core-owned waiter as a blocker while it starts only the legacy one.
func TestAgentWaitersCarryTheCoreWaitMarkerInFIFOOrder(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	t0 := planGivenAt.Add(time.Minute)
	t1 := t0.Add(time.Minute)
	inTx(t, st, func(tx pgx.Tx) {
		v := PlanVersion{Issue: planIssue, Generation: 1, Version: 1, ArtifactID: planAuthor, Source: PlanSourceOwner, GivenBy: planOwner, GivenAt: planGivenAt}
		var tasks []PlanTask
		var steps []PlanStep
		for _, id := range []string{"x", "y"} {
			tasks = append(tasks, PlanTask{Issue: planIssue, Generation: 1, Task: id, PlanVersion: 1, BlockText: "Do " + id + ".",
				State: TaskWaiting})
			steps = append(steps, PlanStep{Issue: planIssue, Generation: 1, Task: id, Position: 1, Role: "implementer", Type: "implementation",
				AgentKey: "k", Agent: claim.Agent("k")})
		}
		putPlan(t, tx, v, tasks, steps)
		records := NewStore()
		for _, task := range tasks {
			attempt, err := records.StartTask(ctx, tx, task.ID, atFirstStep, planGivenAt)
			must(t, err)
			if attempt > 0 {
				must(t, records.EndJoin(ctx, tx, planIssue, 1, task.Task, JoinEnd{}))
			}
		}
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "x", StepWaitAgent, &t0))
		must(t, records.SetStepWait(ctx, tx, planIssue, 1, "y", StepWaitAgent, &t1))
		if _, err := tx.Exec(ctx, `update plan_tasks set agent_wait_effect = 9 where issue = $1 and generation = 1 and task = 'x'`, planIssue); err != nil {
			t.Fatal(err)
		}
		waiters, err := NewStore().AgentWaiters(ctx, tx, planIssue, 1)
		must(t, err)
		if len(waiters) != 2 || waiters[0].Task != "x" || waiters[1].Task != "y" {
			t.Fatalf("waiters = %+v, want the core-owned x then the legacy y in FIFO order", waiters)
		}
		if waiters[0].AgentWaitEffect != 9 || waiters[1].AgentWaitEffect != 0 {
			t.Fatalf("waiter markers = %d, %d; want 9 (core-owned) and 0 (legacy)", waiters[0].AgentWaitEffect, waiters[1].AgentWaitEffect)
		}
		if x := taskOf(t, tx, planIssue, 1, "x"); x.AgentWaitEffect != 9 {
			t.Fatalf("plan task x marker = %d, want 9", x.AgentWaitEffect)
		}
		if y := taskOf(t, tx, planIssue, 1, "y"); y.AgentWaitEffect != 0 {
			t.Fatalf("plan task y marker = %d, want 0", y.AgentWaitEffect)
		}
	})
}
