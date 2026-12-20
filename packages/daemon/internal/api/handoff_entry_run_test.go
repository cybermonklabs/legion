package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A completion is of the run whose start raised the entry its claim serves (record.Store.RunOfEntry),
// not of the claim's open run: entry numbers count per issue and role, so one claim's run of a later
// entry can be another task's, whose task has not reached the claim yet. Here the tester's claim works
// task e's testing step at entry 1, and task c's testing step has started on the same claim at entry 2.
// The claim's completion is task e's, of e's step 1, at entry 1.
//
// Reading the claim's open run of the latest start instead (record.Store.RunOfClaim) names task c, and
// the workflow core then takes the pass of entry 1 as c's, one entry behind c's run, at the head c's pull
// request stands at.
func TestACompletionIsOfTheRunOfTheEntryItsClaimServes(t *testing.T) {
	h, facts, tester := twoTasksOfOneTester(t, false)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	fact := lastCompletion(t, facts)
	if fact.Task != "e" || fact.Place != 1 || fact.Entry != 1 {
		t.Fatalf("the completion applied task %q, step %d, entry %d; want task e's step 1 at entry 1, the run its claim serves", fact.Task, fact.Place, fact.Entry)
	}
}

// The run of the entry a claim serves need not be the latest run of its place: task e's testing step
// was entered again at entry 3, whose run ended, while the claim still serves entry 1, and c's run of
// entry 2 is the claim's one open run. The completion is still task e's, of its step 1, at entry 1: the
// route resolves the entry's run from the store, not from the latest run of each place.
func TestACompletionIsOfTheRunOfItsEntryAfterThatStepIsEnteredAgain(t *testing.T) {
	h, facts, tester := twoTasksOfOneTester(t, true)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	fact := lastCompletion(t, facts)
	if fact.Task != "e" || fact.Place != 1 || fact.Entry != 1 {
		t.Fatalf("the completion applied task %q, step %d, entry %d; want task e's step 1 at entry 1, the run its claim serves", fact.Task, fact.Place, fact.Entry)
	}
}

// twoTasksOfOneTester records LEGION-213 with a plan of two tasks, e and c, each one testing step
// that the tester's claim works, and no attestation; the issue is seeded in implementing, so the
// seed's own run is the implementer's and the tester's claim runs only the runs below. The claim's
// run of e's step 1 started at entry 1, and the claim works that entry's task. Its run of c's step 1
// started later, at entry 2, and is open; no task of it reached the claim. With reentered, e's run of
// entry 1 has ended and e's step 1 was entered again at entry 3, whose run started after c's and
// ended too.
func twoTasksOfOneTester(t *testing.T, reentered bool) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-213"
	seedIssueAt(t, h, key, phase.Implementing)
	tester := newLiveClaim(t, h, key, claim.RoleTester)
	ctx, records := context.Background(), record.NewStore()
	given := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: given}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "e", PlanVersion: 1, BlockText: "Task e.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
		{Issue: key, Generation: 1, Task: "e", Position: 1, Role: "tester", Type: "testing", Agent: "tester"},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		step1 := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		for _, id := range []string{"c", "e"} {
			task, _ := stored.TaskOf(id)
			if err := records.MoveTask(ctx, tx, task.ID, step1, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleTester, Claim: tester.token,
				StepTask: id, StepPlace: 1}); err != nil {
				return err
			}
		}
		start := func(id string, entry int64, at time.Time, ends bool) error {
			task, _ := stored.TaskOf(id)
			run, err := records.StartRun(ctx, tx, task.ID, step1, record.RunStart{
				Claim: tester.token, StartedAt: at, Entry: record.RunEntry{Entry: entry, Task: "Test task " + id + "."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: id, Step: 1,
						Kind: record.PlaceStep, Role: string(claim.RoleTester), Agent: string(tester.token), Generation: 1, StartedAt: &at}
				},
			})
			if err != nil || !ends {
				return err
			}
			_, _, err = records.EndRun(ctx, tx, run.Ref, "")
			return err
		}
		if err := start("e", 1, given, reentered); err != nil {
			return err
		}
		if err := start("c", 2, given.Add(time.Minute), false); err != nil {
			return err
		}
		if reentered {
			return start("e", 3, given.Add(2*time.Minute), true)
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	tester.worksTask(t, supervise.RequestDeliver{ID: "outbox:tester-entry-1", Task: "Test task e.",
		Phase: phase.Testing, Generation: 1, Entry: 1, Role: claim.RoleTester, PlanTask: "e"})
	return h, facts, tester
}
