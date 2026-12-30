package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const busyAgentWait = issueKey + "/a/1/implementer/agent-wait"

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
			r := newRig(t, phase.Implementing)
			r.busyAgentWaitRow(c.mark)
			if waiters := r.load(workflow.Event{}).AgentWaiters; len(waiters) != 0 {
				t.Errorf("the loader read the waiters %+v, want none: the wait's mark %d names no open start", waiters, c.mark)
			}
			core := r.adapter()
			events := workflowcore.NewEvents(workflowcore.Runner(r.facts, core).WithClock(r.clock), core)
			r.scoped("a fact's settle", func(ctx context.Context, tx pgx.Tx) error {
				return events.Settle(ctx, tx, issueKey, "settle:"+issueKey)
			})
			if waiters, open := r.load(workflow.Event{}).AgentWaiters, r.waitsOpen(busyAgentWait); len(waiters) != 0 || open != 0 {
				t.Fatalf("after the settle the loader reads the waiters %+v and the table holds %d waits for task a's agent, want none: only the core's AwaitAgent takes a busy agent's step",
					waiters, open)
			}
			begun := record.WaitedStart{StepWaitFrom: phase.Implementing, StartReason: "its agent works task default"}
			var answer record.StartAnswer
			r.scoped("the busy start", func(ctx context.Context, tx pgx.Tx) error {
				var err error
				answer, err = events.Start(ctx, tx, issueKey, "start:"+issueKey+":a:step/1", "a", record.TaskPlace{Kind: record.PlaceStep, Position: 1},
					false, begun.StartReason, begun)
				return err
			})
			waiters := r.load(workflow.Event{}).AgentWaiters
			if answer != record.StartWaits || len(waiters) != 1 || waiters[0].Task != "a" || waiters[0].Place != 1 || waiters[0].Episode <= 0 {
				t.Fatalf("the busy start answered %v and the loader reads the waiters %+v, want the start to wait and one waiter for task a with the core's episode",
					answer, waiters)
			}
			r.requireTableEntry(composed.ID{Kind: "start", Subject: busyAgentWait, Episode: int64(waiters[0].Episode)}, true)
			var mark int64
			var reason string
			if err := r.pool.QueryRow(t.Context(), `select agent_wait_effect, start_reason from plan_tasks where issue = $1 and generation = 7 and task = 'a'`,
				issueKey).Scan(&mark, &reason); err != nil {
				t.Fatal(err)
			}
			if mark != int64(waiters[0].Episode) || reason != begun.StartReason {
				t.Fatalf("task a's row keeps the mark %d and the start reason %q, want the core's wait %d and %q", mark, reason, waiters[0].Episode, begun.StartReason)
			}
			if starts := r.starts(); len(starts) != 0 {
				t.Fatalf("the outbox holds the starts %+v, want none while task default's run holds the agent", starts)
			}
		})
	}
}

func TestTaskWorkflowImportLeavesReadyAgentWaitToTheTaskWorkflow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		staged bool
		starts int
	}{
		{name: "positional workflow starts", starts: 1},
		{name: "staged workflow keeps the wait", staged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Implementing)
			r.busyAgentWaitRow(0)
			c := r.adapter()
			events := workflowcore.NewEvents(r.runner(), c)
			place := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
			r.scoped("open the real start wait", func(ctx context.Context, tx pgx.Tx) error {
				answer, err := events.Start(ctx, tx, issueKey, "start-a", "a", place, false,
					"the agent is busy", record.WaitedStart{StepWaitFrom: phase.Implementing})
				if err == nil && answer != record.StartWaits {
					t.Fatalf("start answered %v, want it to wait for the busy agent", answer)
				}
				return err
			})
			if n := r.waitsOpen(busyAgentWait); n != 1 || len(r.starts()) != 0 {
				t.Fatalf("before release there are %d live waits and %d outbox entries, want one wait and no starts", n, len(r.starts()))
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				task, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
				if err != nil {
					return err
				}
				if err := records.MoveTask(ctx, tx, task, place, record.TaskDone); err != nil {
					return err
				}
				if !tc.staged {
					return nil
				}
				_, err = tx.Exec(ctx, `insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
					values ($1, 'LEGION', gen_random_uuid(), 7,
						'[{"id":"a","legacy_task":"a","legacy_place":1,"generation":7,"role":"implementer","type":"implementation"}]', '{}')`, issueKey)
				return err
			})
			r.scoped("deliver agent availability", func(ctx context.Context, tx pgx.Tx) error {
				fact := c.OpenFact(ctx)
				if err := events.Settle(fact, tx, issueKey, "settle-a"); err != nil {
					return err
				}
				return events.AgentAvailable(fact, tx, issueKey, "free-agent")
			})
			var starts int
			for _, start := range r.starts() {
				if start.Op == "start" {
					starts++
				}
			}
			if starts != tc.starts || r.waitsOpen(busyAgentWait) != 1-tc.starts {
				t.Fatalf("agent availability queued %d positional starts and left %d live waits, want %d starts and %d waits",
					starts, r.waitsOpen(busyAgentWait), tc.starts, 1-tc.starts)
			}
		})
	}
}

func (r *rig) busyAgentWaitRow(mark int64) {
	r.t.Helper()
	token, err := claim.AgentToken("legion", issueKey, "worker-shared")
	if err != nil {
		r.t.Fatal(err)
	}
	owner, err := claim.NewToken("legion", issueKey, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	first := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		records, since := record.NewStore(), epoch
		open, err := records.OpenRuns(ctx, tx, []string{issueKey})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, issueKey, 7); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, record.PlanVersion{Issue: issueKey, Generation: 7, Version: 1, ArtifactID: "busy-agent",
			Source: record.PlanSourceOwner, GivenBy: owner, GivenAt: epoch},
			[]record.PlanTask{
				{Issue: issueKey, Generation: 7, Task: "a", PlanVersion: 1, BlockText: "Build a.", State: record.TaskRunning, Place: first},
				{Issue: issueKey, Generation: 7, Task: "default", PlanVersion: 1, BlockText: "Integrate.", Merges: true, State: record.TaskRunning, Place: first},
			}, []record.PlanStep{
				{Issue: issueKey, Generation: 7, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "worker-shared"},
				{Issue: issueKey, Generation: 7, Task: "default", Position: 1, Role: "implementer", Type: "implementation", Agent: "worker-shared"},
			}); err != nil {
			return err
		}
		busy, err := recordtest.TaskOf(ctx, tx, records, issueKey, 7, "default")
		if err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, busy, first, record.RunStart{Claim: token, StartedAt: epoch,
			Entry: record.RunEntry{Entry: 1, Task: "Integrate."}, Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{Task: busy.String(), Kind: ref.Kind(), Role: "implementer", Agent: string(token), Generation: 7, StartedAt: &epoch}
			}}); err != nil {
			return err
		}
		if err := records.SetStepWait(ctx, tx, issueKey, 7, "a", record.StepWaitAgent, &since); err != nil {
			return err
		}
		return records.KeepWaitedStart(ctx, tx, issueKey, 7, "a", record.WaitedStart{StepWaitFrom: phase.Implementing, AgentWaitEffect: mark})
	})
}

func (r *rig) scoped(what string, write func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.TransactScoped(r.t.Context(), r.facts, what, treelock.Exclusive(), write); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) waitsOpen(subject string) int {
	r.t.Helper()
	if r.count(`select count(*) from core_obligation_tables where core = $1 and project = 'LEGION'`, workflowcore.Name) == 0 {
		return 0
	}
	open := 0
	for _, entry := range r.projectState().Table.Entries {
		if entry.ID.Kind == "start" && entry.ID.Subject == subject {
			open++
		}
	}
	return open
}
