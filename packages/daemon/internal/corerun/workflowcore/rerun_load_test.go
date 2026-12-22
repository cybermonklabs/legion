package workflowcore_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A task at its merge whose stale step runs again in place loads as the core reads it: the task
// waits for nothing itself, the wait for an agent its row holds being its rerun's; while that rerun
// waits, the task holds no agent (a merge reserves none); once it runs, the task holds the rerun
// step's agent at the rerun's place, not the merger's. A task that waits at its merge for its join,
// while its rerun runs, holds that rerun's agent too: otherwise, after a restart, the agent reads
// free and is given out a second time (CHECK's S3OnMain finding A2). A wait for attestation at a
// merge is no case: the merge contract refuses that row at the load (mergeContract).
func TestATaskAtItsMergeLoadsItsRerunsWaitAndAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		wait     record.StepWait
		wantWait string
		occupant bool
		catches  string
	}{
		{name: "the rerun waits for its agent", wait: record.StepWaitAgent, wantWait: "", occupant: false,
			catches: "the rerun's wait read as the task's own, or the merger's agent held while the rerun waits"},
		{name: "the rerun runs", wantWait: "", occupant: true,
			catches: "the merger's agent read as the task's occupant while its stale step runs again"},
		{name: "the ended rerun remains queued for another report", wantWait: "", occupant: false,
			catches: "a completed rerun still reserves its agent just because the queue has not advanced"},
		{name: "the rerun runs while the task waits for its join", wait: record.StepWaitJoin,
			wantWait: string(record.StepWaitJoin), occupant: true,
			catches: "a rerun's agent read free while its task waits for its join at its merge"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: 2})
			var reviewer int64
			for _, task := range r.load(workflow.NewSettle(300)).Tasks {
				for i, step := range task.Line {
					if task.ID == "default" && step.Role == "reviewer" {
						reviewer = int64(i + 1)
					}
				}
			}
			if reviewer == 0 {
				t.Fatal("the default task's line holds no reviewer step")
			}
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				store := record.NewStore()
				if !tc.occupant {
					run, found, err := store.LatestRun(ctx, tx, issueKey, contractStep(int(reviewer)).StepPlace("default"))
					if err != nil {
						return err
					}
					if !found || run.Mark != record.RunOpen || run.Entry.Entry != 2 {
						return fmt.Errorf("reviewer entry 2 must be open before ending it, found %t: %+v", found, run)
					}
					if _, ended, err := store.EndRun(ctx, tx, run.Ref, "reviewed"); err != nil || !ended {
						return fmt.Errorf("end the reviewer's rerun: changed=%t, error=%v", ended, err)
					}
				}
				if err := standTask(ctx, tx, "default", contractMerge, record.TaskRunning); err != nil {
					return err
				}
				issue, err := store.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				if err := store.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Merging}); err != nil {
					return err
				}
				if err := store.SetTaskReruns(ctx, tx, issueKey, 7, "default", []int64{reviewer}, ""); err != nil {
					return err
				}
				since := epoch
				switch tc.wait {
				case record.StepWaitJoin:
					_, err := store.WaitForJoin(ctx, tx, issueKey, 7, "default", since)
					return err
				case record.StepWaitNone:
					return nil
				}
				return store.SetStepWait(ctx, tx, issueKey, 7, "default", tc.wait, &since)
			})
			s := r.load(workflow.NewSettle(300))
			var task workflow.Task
			for _, candidate := range s.Tasks {
				if candidate.ID == "default" {
					task = candidate
				}
			}
			if task.Wait != tc.wantWait || len(task.Reruns) != 1 || task.Reruns[0] != reviewer {
				t.Fatalf("task default loads waiting %q with reruns %v, want waiting %q and the rerun at %d\nthis case catches: %s",
					task.Wait, task.Reruns, tc.wantWait, reviewer, tc.catches)
			}
			var held []workflow.AgentOccupant
			for _, o := range s.RunningAgents {
				if o.Task == "default" {
					held = append(held, o)
				}
			}
			switch {
			case !tc.occupant && len(held) != 0:
				t.Fatalf("task default holds %+v while its rerun waits, want no agent\nthis case catches: %s", held, tc.catches)
			case tc.occupant && (len(held) != 1 || held[0].Place != reviewer || held[0].Agent != task.Line[reviewer-1].Agent):
				t.Fatalf("task default holds %+v, want the reviewer's agent %q at place %d\nthis case catches: %s", held,
					task.Line[reviewer-1].Agent, reviewer, tc.catches)
			}
		})
	}
}

// A stale step whose agent is busy waits in place while the task stands at its merge (the core's
// holdRerun and agentAvailable; CHECK's runner contract of 2026-12-19 04:15Z): the await_agent keeps
// its start on the task's row and starts nothing; the loader reads that wait as the rerun's, a
// waiter at the rerun's place with the task waiting for nothing; the release starts the step at its
// own place, ends the wait, and keeps the task at its merge.
func TestABusyRerunWaitsInPlaceAndStartsThereOnItsAgentsRelease(t *testing.T) {
	t.Parallel()
	r := newRig(t, phase.Merging, nil)
	before := r.load(workflow.NewSettle(300))
	var reviewer int64
	var at int64
	for _, task := range before.Tasks {
		if task.ID != "default" {
			continue
		}
		at = task.At
		for i, step := range task.Line {
			if step.Role == "reviewer" {
				reviewer = int64(i + 1)
			}
		}
	}
	if reviewer == 0 || at == 0 {
		t.Fatalf("the default task stands at %d with the reviewer at %d, want both", at, reviewer)
	}
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().SetTaskReruns(ctx, tx, issueKey, 7, "default", []int64{reviewer}, "")
	})
	const reason = "Task default waits at its merge, and its approval was reset: a review was dismissed."
	owe := workflow.Owe{Claim: "legion-legion-legion-208-reviewer", Role: "reviewer", Task: "default", Place: reviewer, Phase: workflow.Reviewing,
		Reason: reason}
	r.carry("hold", nil, workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: owe, AgentWait: workflow.AgentWaitIdentity{Since: 200}}, waitOpens(owe))
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default' and step_wait = 'agent'
		and start_reason = $2 and agent_wait_effect > 0`, issueKey, reason); n != 1 {
		t.Fatalf("task default keeping the rerun's wait = %d, want 1: the await_agent keeps its start on the task's row", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'reviewer' and run = 'open'`, issueKey); n != 0 {
		t.Fatalf("open reviewer runs after the await_agent = %d, want none: a waiting rerun starts nothing", n)
	}
	held := r.load(workflow.NewSettle(300))
	waiter := -1
	for i, w := range held.AgentWaiters {
		if w.Task == "default" && w.Place == reviewer {
			waiter = i
		}
	}
	for _, task := range held.Tasks {
		if task.ID == "default" && (task.Wait != "" || task.At != at) {
			t.Fatalf("task default loads at %d waiting %q, want at its merge %d waiting for nothing", task.At, task.Wait, at)
		}
	}
	if waiter < 0 {
		t.Fatalf("the loaded waiters = %+v, want the rerun's at place %d", held.AgentWaiters, reviewer)
	}

	// The seeded issue holds no run of the reviewer's place, so the start raises its first entry.
	released := owe
	released.FromAgentWait, released.Entry = true, 1
	r.carry("release", nil,
		workflow.Effect{Kind: workflow.EffectClose, Close: core.Close{Kind: "start",
			Subject: fmt.Sprintf("%s/default/%d/reviewer/agent-wait", issueKey, reviewer), Episode: int64(held.AgentWaiters[waiter].Episode),
			Outcome: core.Started}},
		workflow.Effect{Kind: workflow.EffectOweTask, Owe: released}, opens(released))
	if n := r.count(`select count(*) from plan_tasks where issue = $1 and generation = 7 and task = 'default' and step_wait = ''`, issueKey); n != 1 {
		t.Fatalf("task default with no wait after the release = %d, want 1: the start ends the rerun's wait", n)
	}
	if n := r.count(`select count(*) from step_starts where issue = $1 and role = 'reviewer' and run = 'open' and place = $2`, issueKey, reviewer); n != 1 {
		t.Fatalf("open reviewer runs at place %d after the release = %d, want 1: the rerun starts at its own place", reviewer, n)
	}
	for _, task := range r.load(workflow.NewSettle(300)).Tasks {
		if task.ID == "default" && task.At != at {
			t.Fatalf("task default after the release stands at %d, want at its merge %d", task.At, at)
		}
	}
}

func TestSettleEndsOrdinaryRerunWhenMergeCannotLand(t *testing.T) {
	t.Parallel()
	const reviewer, entry = 4, 2
	for _, tc := range []struct {
		name       string
		until      time.Time
		cannotLand bool
	}{
		{name: "merge_can_land", until: epoch.Add(time.Hour)},
		{name: "merge_cannot_land", until: epoch.Add(-time.Hour), cannotLand: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Reviewing, nil)
			// SeedEntry leaves an open run only when the role already has one. Move the task
			// to its merge without starting a merger, leaving the reviewer open as its rerun.
			r.seedEntry(claim.RoleReviewer, record.RunEntry{Entry: entry})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				records := record.NewStore()
				if err := standTask(ctx, tx, "default", record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning); err != nil {
					return err
				}
				if err := records.SetTaskReruns(ctx, tx, issueKey, 7, "default", []int64{reviewer}, ""); err != nil {
					return err
				}
				root, err := records.Issue(ctx, tx, issueKey)
				if err != nil {
					return err
				}
				root.LingerUntil = &tc.until
				return records.PutStanding(ctx, tx, *root, record.PhaseCopy{Phase: phase.Merging})
			})

			event := workflow.NewSettle(ms(epoch))
			before := r.load(event)
			if !before.Lingers || before.MergeCannotLand != tc.cannotLand {
				t.Fatalf("loaded Lingers = %t, MergeCannotLand = %t; want true, %t", before.Lingers, before.MergeCannotLand, tc.cannotLand)
			}
			if len(before.Tasks) != 1 {
				t.Fatalf("loaded %d tasks, want the one merging task", len(before.Tasks))
			}
			task := before.Tasks[0]
			if task.ID != "default" || task.State != workflow.TaskRunning || task.Wait != "" ||
				task.At < 1 || task.At > int64(len(task.Line)) || task.Line[task.At-1].Phase != workflow.Merging ||
				len(task.Reruns) != 1 || task.Reruns[0] != reviewer {
				t.Fatalf("loaded task %+v, want default at its merge with the reviewer as its only rerun and no wait", task)
			}
			if len(before.OpenRuns) != 1 {
				t.Fatalf("loaded open runs = %+v, want exactly the seeded reviewer rerun", before.OpenRuns)
			}
			run := before.OpenRuns[0]
			// Leave RetroOpen to the loader: the assertion below checks what settle does with it.
			wantRun := workflow.OpenRun{Generation: 7, Task: "default", Place: reviewer, Role: string(claim.RoleReviewer),
				Claim: "legion-legion-legion-208-reviewer", Entry: entry, RetroOpen: run.RetroOpen}
			if run != wantRun {
				t.Fatalf("loaded open run = %+v, want %+v", run, wantRun)
			}

			result := r.apply("settle-reviewer-rerun", event)
			after := r.load(event)
			var ended []workflow.StepRecord
			var owed []workflow.Owe
			for _, effect := range workflowEffects(result.Effects) {
				switch effect.Kind {
				case workflow.EffectEndStep:
					ended = append(ended, effect.Step)
				case workflow.EffectOweTask:
					owed = append(owed, effect.Owe)
				}
			}
			// A lingering tree starts no rerun (oweCarriedReruns): the run's end owes no new start.
			if len(owed) != 0 {
				t.Fatalf("settle owed %+v, want no start owed while the tree lingers", owed)
			}
			if tc.cannotLand {
				wantEnd := workflow.StepRecord{Task: wantRun.Task, Place: wantRun.Place, Role: wantRun.Role, Claim: wantRun.Claim,
					Entry: wantRun.Entry, Generation: wantRun.Generation, Result: workflow.ResultStopped}
				if len(ended) != 1 || ended[0] != wantEnd || len(after.OpenRuns) != 0 {
					t.Fatalf("merge cannot land: settle ended %+v and kept %+v, want only %+v ended and no open runs", ended, after.OpenRuns, wantEnd)
				}
			} else if len(ended) != 0 || len(after.OpenRuns) != 1 || after.OpenRuns[0] != run {
				t.Fatalf("merge can land: settle ended %+v and kept %+v, want no end and %+v kept", ended, after.OpenRuns, run)
			}
		})
	}
}
