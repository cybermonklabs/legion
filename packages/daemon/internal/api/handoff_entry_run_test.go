package api

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestACompletionIsOfTheRunOfTheEntryItsClaimServes(t *testing.T) {
	t.Parallel()
	h, facts, tester := twoTasksOfOneClaim(t, claim.RoleTester, false)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	fact := lastCompletion(t, facts)
	if fact.Task != "e" || fact.Place != 1 || fact.Entry != 1 {
		t.Fatalf("the completion applied task %q, step %d, entry %d; want task e's step 1 at entry 1, the run its claim serves", fact.Task, fact.Place, fact.Entry)
	}
}

func TestACompletionIsOfTheRunOfItsEntryAfterThatStepIsEnteredAgain(t *testing.T) {
	t.Parallel()
	h, facts, tester := twoTasksOfOneClaim(t, claim.RoleTester, true)
	completion(t, h.complete(HandoffCompleteRequest{GrantID: tester.grant(t), Summary: "tests pass", Verdict: "pass",
		Report: tester.report("test", 1)}))
	fact := lastCompletion(t, facts)
	if fact.Task != "e" || fact.Place != 1 || fact.Entry != 1 {
		t.Fatalf("the completion applied task %q, step %d, entry %d; want task e's step 1 at entry 1, the run its claim serves", fact.Task, fact.Place, fact.Entry)
	}
}

func TestAReviewSubmissionTargetsThePullRequestOfTheEntryItsClaimServes(t *testing.T) {
	t.Parallel()
	h, _, reviewer := twoTasksOfOneClaim(t, claim.RoleReviewer, false)
	c := h.stored(reviewer.token)
	s := &server{pool: h.store.Pool(), records: record.NewStore(), project: testProject}
	var snapshot supervise.Claim
	position, err := s.handoffPosition(h.ctx, reviewer.issue, c.Role, c.Token, nil, &snapshot, false)
	if err != nil || position.task != "e" || position.runStep() != 1 {
		t.Fatalf("the review submission's position is task %q, step %d (%v); want task e's step 1, the run its claim serves",
			position.task, position.runStep(), err)
	}
	target, refusal, err := s.reviewTarget(h.ctx, position, claim.RoleReviewer, nil)
	if err != nil || refusal != nil || target.Number != 51 {
		t.Fatalf("the review is posted to %s#%d on %s (%+v, %v); want task e's own pull request #51", target.Repo, target.Number,
			target.Branch, refusal, err)
	}
}

func twoTasksOfOneClaim(t *testing.T, role claim.Role, reentered bool) (*harness, *factRecorder, liveClaim) {
	t.Helper()
	h, facts := newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
	const key = "LEGION-213"
	var typ plan.Type = "testing"
	at, verb, pulls := phase.Testing, "Test", false
	if role == claim.RoleReviewer {
		typ, at, verb, pulls = "review", phase.Reviewing, "Review", true
	}
	seedIssueAt(t, h, key, phase.Implementing)
	worker := newLiveClaim(t, h, key, role)
	ctx, records := context.Background(), record.NewStore()
	given := time.Date(2026, 12, 20, 6, 0, 0, 0, time.UTC)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: "owner", GivenAt: given}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Task c.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "e", PlanVersion: 1, BlockText: "Task e.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "c", Position: 1, Role: string(role), Type: typ, Agent: claim.Agent(role)},
		{Issue: key, Generation: 1, Task: "e", Position: 1, Role: string(role), Type: typ, Agent: claim.Agent(role)},
	}
	if err := store.Transact(ctx, h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		stored, err := records.Plan(ctx, tx, key, 1)
		if err != nil {
			return err
		}
		if pulls {
			for _, own := range []struct {
				task   string
				number int
			}{{"c", 52}, {"e", 51}} {
				task, _ := stored.TaskOf(own.task)
				branch, err := records.AssignTaskBranch(ctx, tx, task.ID)
				if err != nil {
					return err
				}
				if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets",
					Number: own.number, Branch: branch, Base: "main", HeadSHA: headSHA}); err != nil {
					return err
				}
			}
		}
		step1 := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
		for _, id := range []string{"c", "e"} {
			task, _ := stored.TaskOf(id)
			if err := records.MoveTask(ctx, tx, task.ID, step1, record.TaskRunning); err != nil {
				return err
			}
			if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: role, Claim: worker.token,
				StepTask: id, StepPlace: 1}); err != nil {
				return err
			}
		}
		start := func(id string, entry int64, when time.Time, ends bool) error {
			task, _ := stored.TaskOf(id)
			run, err := records.StartRun(ctx, tx, task.ID, step1, record.RunStart{
				Claim: worker.token, StartedAt: when, Entry: record.RunEntry{Entry: entry, Task: verb + " task " + id + "."},
				Record: func(ref record.StepRef) record.StepRecord {
					return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: id, Step: 1,
						Kind: record.PlaceStep, Role: string(role), Agent: string(worker.token), Generation: 1, StartedAt: &when}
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
	worker.worksTask(t, supervise.RequestDeliver{ID: "outbox:" + string(role) + "-entry-1", Task: verb + " task e.",
		Phase: at, Generation: 1, Entry: 1, Role: role, PlanTask: "e"})
	return h, facts, worker
}
