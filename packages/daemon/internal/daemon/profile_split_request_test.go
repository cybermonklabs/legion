package daemon

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A relaunch on another role profile, from a legacy transcript to a rebuilt one, ends the
// planner's run and opens another attempt of its step, a record of its own (workflow's
// splitAtProfile). The planner's task its claim held and the relaunch sends again names that new
// record as its request, not the ended one (the daemon's taskText, withOpenRunRequest), and the
// planner then completes its step. Its control is b8b6392b, where the task sent again names the
// ended record.
func TestATaskResentAfterAProfileSplitNamesTheNewRun(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, map[claim.Role]runtime.Backend{claim.RolePlanner: runtime.BackendClaude})
	planner := r.worker(claim.RolePlanner)
	first := lastLaunch(t, r.rt, planner.token).Generation
	planner.take()
	r.restartWith(func() { r.asLegacyTranscript(planner.token, first) })
	planner.exit(true)
	planner.relaunched()
	resent := planner.take()
	var ended, opened string
	r.waitSteps("both records of the split planner's step", func(read stepRecordsRead) error {
		ended, opened = read.find("step", 1, 1).ID, read.find("step", 1, 2).ID
		if ended == "" || opened == "" {
			return errors.New("the split's records are not written yet")
		}
		return nil
	})
	if strings.Count(resent.Message, "request id is") != 1 || !strings.Contains(resent.Message, "Your request id is `step/"+opened+"`") {
		t.Fatalf("the planner's task sent again after the split = %q, want it to name once the new record, step/%s, not the ended one, step/%s",
			resent.Message, opened, ended)
	}
	r.finish(planner, "plan", plannedRound, phase.Implementing)
}

// The send of a held task names the claim's open run as its request in place of the request the
// daemon wrote on it, and nothing else: not another task's run of the claim, not another claim's,
// not a run of another generation, not a look's delivery, and never a request-shaped sentence an
// owner quoted inside the task's text, which is the owner's data (withOpenRunRequest,
// workflow.WithRunRequest). The last case is #12044's review; its control is 4797034c, where the
// quoted sentence was rewritten and the daemon's own stayed stale.
func TestAHeldTaskSendRewritesOnlyTheDaemonsRequest(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "scope", Phase: phase.Implementing, Generation: 1, Status: "in_progress"}
	putOutboxIssue(t, pool, records, issue)
	token := mustClaimToken(t, issue.Key, claim.RoleImplementer)
	other := mustClaimToken(t, issue.Key, claim.RoleTester)
	now := time.Now().UTC()
	var a, b record.Run
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, generation := range []uint64{1, 2} {
			version := record.PlanVersion{Issue: issue.Key, Generation: generation, Version: 1, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
				GivenBy: mustClaimToken(t, issue.Key, claim.RoleArchitect), GivenAt: now}
			tasks := []record.PlanTask{
				{Issue: issue.Key, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "A", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
				{Issue: issue.Key, Generation: generation, Task: "b", PlanVersion: 1, BlockText: "B", State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}},
			}
			steps := []record.PlanStep{
				{Issue: issue.Key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
				{Issue: issue.Key, Generation: generation, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
			}
			if err := records.PutPlan(ctx, tx, version, tasks, steps); err != nil {
				return err
			}
		}
		open, err := records.OpenRuns(ctx, tx, []string{issue.Key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		for i, task := range []string{"a", "b"} {
			at := now.Add(time.Duration(i) * time.Second)
			run, err := records.StartRun(ctx, tx, storedTaskID(t, tx, records, issue.Key, 1, task), record.TaskPlace{Kind: record.PlaceStep, Position: 1},
				record.RunStart{Claim: token, StartedAt: at, Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(issue.Key, 1, ref.Place(), ref.Starts()), Task: task, Step: 1, Kind: record.PlaceStep,
						Role: "implementer", Type: "implementation", Agent: string(token), Generation: 1, StartedAt: &at}
				}})
			if err != nil {
				return err
			}
			if task == "a" {
				a = run
			} else {
				b = run
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Issue: issue.Key, Role: claim.RoleImplementer}
	stale := workflow.WithRequest("Continue A.", "step/00000000-0000-5000-8000-000000000000")
	t.Run("another task's run is not named", func(t *testing.T) {
		// Two open runs on one claim stress the selection: the run of task b, started later, is
		// the claim's newest, and task a's task must not take it.
		got, err := withOpenRunRequest(ctx, pool, records, c, supervise.Delivery{Generation: 1, PlanTask: "a"}, stale)
		if err != nil || got != stale || strings.Contains(got, "step/"+b.Kept.ID) {
			t.Fatalf("task a's task (runs a %s, b %s) = %q, %v; want it as it was, %q", a.Kept.ID, b.Kept.ID, got, err, stale)
		}
	})
	t.Run("another claim's run is not named", func(t *testing.T) {
		alien := c
		alien.Token = other
		if got, err := withOpenRunRequest(ctx, pool, records, alien, supervise.Delivery{Generation: 1, PlanTask: "a"}, stale); err != nil || got != stale {
			t.Fatalf("another claim's send = %q, %v; want the task as it was", got, err)
		}
	})
	t.Run("a run of another generation is not named", func(t *testing.T) {
		if got, err := withOpenRunRequest(ctx, pool, records, c, supervise.Delivery{Generation: 2, PlanTask: "a"}, stale); err != nil || got != stale {
			t.Fatalf("a send of generation 2 = %q, %v; want the task as it was", got, err)
		}
	})
	t.Run("a look's delivery request stays", func(t *testing.T) {
		look := workflow.WithRequest("Production check.", "delivery/outbox:57")
		if got, err := withOpenRunRequest(ctx, pool, records, c, supervise.Delivery{Generation: 1, PlanTask: "b"}, look); err != nil || got != look {
			t.Fatalf("a look's send = %q, %v; want it as it was", got, err)
		}
	})
	t.Run("a request an owner quoted in the task's text stays the owner's", func(t *testing.T) {
		quoted := workflow.WithRequest("Example:", "step/11111111-1111-5111-8111-111111111111")
		before := "Continue B. Task text: the owner's example.\n```\n" + quoted + "\n```\n"
		task := workflow.WithRequest(before, "step/00000000-0000-5000-8000-000000000000")
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `update plan_tasks set block_text = $1 where issue = $2 and generation = 1 and task = 'b'`, quoted, issue.Key)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		sender := &workflowRuntime{pool: pool, records: records}
		got, _, err := sender.taskText(ctx, c, supervise.Delivery{Generation: 1, PlanTask: "b", Phase: phase.Implementing, Task: task})
		if want := workflow.WithRequest(before, "step/"+b.Kept.ID); err != nil || got != want {
			t.Fatalf("the send of task b's held task = %q, %v; want the owner's quoted sentence kept and the daemon's naming task b's run: %q", got, err, want)
		}
	})
}
