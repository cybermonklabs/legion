package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func awaitAgent(r *rig, wait workflow.Owe) workflow.Effect {
	return workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: wait,
		AgentWait: workflow.AgentWaitIdentity{Since: core.Time(r.clock.Now().UnixMilli())}}
}

func TestAnAwaitAgentStartsOnceFromTheCoresWait(t *testing.T) {
	t.Parallel()
	r, planned := plannedRig(t)
	implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
	wait := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing, Report: planned,
		Reason: "its agent works task b"}
	r.carry("busy", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].Wait = 2, workflow.WaitAgent },
		awaitAgent(r, wait), waitOpens(wait),
		workflow.Effect{Kind: workflow.EffectEndStep, Step: workflow.StepRecord{Task: "default", Place: 1, Role: "planner", Entry: 1,
			Result: workflow.ResultPassed, Record: "rec-plan", Commit: "c1"}})
	kept := r.keptIDs()
	if len(kept) != 1 {
		t.Fatalf("kept effects = %v, want the one owe_task the core's wait owes once the agent is free", kept)
	}
	var starts int
	for _, start := range r.starts() {
		if start.Op != "start" {
			continue
		}
		starts++
		if start.OwedEffect != int64(kept[0]) {
			t.Errorf("the outbox holds the start %+v naming owed effect %d, want %d, the core's owe_task", start, start.OwedEffect, kept[0])
		}
	}
	if starts != 1 {
		t.Errorf("the outbox holds %d starts, want one", starts)
	}
	if task := r.load(workflow.Event{}).Tasks[0]; task.At != 2 || task.Wait != "" {
		t.Errorf("the task stands at place %d waiting for %q, want the step its agent was awaited at, place 2, started", task.At, task.Wait)
	}
}

func TestAFreeHandoffOfAnOwedStartClearsTheStoredAgentWait(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetStepWait(ctx, tx, issueKey, 7, "default", record.StepWaitAgent, &epoch)
	})
	before := r.load(workflow.Event{})
	if len(before.Tasks) != 1 || before.Tasks[0].Wait != workflow.WaitAgent || len(before.AgentWaiters) != 0 || len(before.Owed) != 1 {
		t.Fatalf("want a stored agent wait without a live wait episode and one owed start, got tasks=%+v waiters=%+v owed=%+v",
			before.Tasks, before.AgentWaiters, before.Owed)
	}
	owed := before.Owed[0]
	if owed.Task != "default" || owed.Place != 2 || owed.Role != workflow.Implementer || owed.Claim == "" {
		t.Fatalf("owed start = %+v, want the implementer's start at place 2", owed)
	}
	start := workflow.Owe{Task: owed.Task, Place: owed.Place, Role: owed.Role, Claim: owed.Claim, Phase: workflow.Implementing}
	if result := r.apply("handoff-already-owed", workflow.NewAwaitAgent(0, start)); len(result.Effects) != 0 {
		t.Fatalf("handing off an already owed start emitted %+v, want no effects", result.Effects)
	}
	var wait record.StepWait
	if err := r.pool.QueryRow(t.Context(), `select step_wait from plan_tasks where issue = $1 and generation = 7 and task = 'default'`,
		issueKey).Scan(&wait); err != nil {
		t.Fatal(err)
	}
	if wait != record.StepWaitNone {
		t.Errorf("stored step_wait = %q, want an empty wait", wait)
	}
	if kept := r.keptIDs(); len(kept) != 1 || kept[0] != owed.Effect {
		t.Errorf("kept effects = %v, want the existing owe %d", kept, owed.Effect)
	}
}
