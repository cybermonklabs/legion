package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestABusyAgentIsHandedOffOnlyThroughTheCoresAwaitAgent(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		mark int64
	}{
		{name: "a wait the core never opened", mark: 0},
		{name: "a wait whose mark names no open start", mark: 99},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r, _ := plannedRig(t)
			implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records, since := record.NewStore(), epoch
				open, err := records.OpenRuns(ctx, tx, []string{issueKey})
				if err != nil {
					return err
				}
				for _, run := range open {
					if _, _, err := records.EndRun(ctx, tx, run.Ref, "c1"); err != nil {
						return err
					}
				}
				task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
				if err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, task, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, record.TaskRunning); err != nil {
					return err
				}
				if err := records.SetStepWait(ctx, tx, issueKey, 7, "default", record.StepWaitAgent, &since); err != nil {
					return err
				}
				return records.KeepWaitedStart(ctx, tx, issueKey, 7, "default", record.WaitedStart{StepWaitFrom: phase.Implementing, AgentWaitEffect: c.mark})
			})
			loaded := r.load(workflow.Event{})
			if task, starts := loaded.Tasks[0], r.starts(); task.At != 2 || task.Wait != workflow.WaitAgent || len(starts) != 0 {
				t.Fatalf("the task stands at place %d waiting for %q with the starts %+v, want the implementer's place 2 waiting for its agent and no start",
					task.At, task.Wait, starts)
			}
			if len(loaded.AgentWaiters) != 0 {
				t.Errorf("the loader read the waiters %+v, want none: the wait's mark %d names no open start", loaded.AgentWaiters, c.mark)
			}
			core := r.adapter()
			events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
			if err := store.TransactScoped(t.Context(), r.facts, "a fact's settle", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
				return events.Settle(ctx, tx, issueKey, "settle:"+issueKey)
			}); err != nil {
				t.Fatal(err)
			}
			if starts := r.starts(); len(starts) != 0 {
				t.Fatalf("the settle gave the starts %+v, want none: only the core's AwaitAgent hands on a busy agent's step", starts)
			}
			r.apply("busy-handoff", workflow.NewAwaitAgent(ms(epoch), workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2,
				Phase: workflow.Implementing}))
			if starts := r.starts(); len(starts) != 1 || starts[0].Role != claim.RoleImplementer || starts[0].PlanTask != "default" {
				t.Fatalf("the core's AwaitAgent gave the starts %+v, want the implementer's one of task default", starts)
			}
		})
	}
}
