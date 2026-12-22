package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// seedReviewOfTaskA records LEGION-208 at reviewing on an owner's plan whose task a, `implementer
// reviewer`, runs at its reviewer's step on its own branch, with its own open pull request #42 at
// headSHA, and whose task b, `implementer`, waits. a's reviewer's run is open at entry 1 under the
// reviewer's claim, which serves that entry. Where held, a and b are the plan's two tasks and no
// task needs either, so the plan holds its issue for its unrecorded needs (record.SinksHold); else
// task c, `implementer tester`, needs a and b, so c alone is needed by no task and nothing holds
// the issue. The issue's copy is written at reviewing with no hold, so the hold is the load's to
// write. It answers the reviewer.
func seedReviewOfTaskA(t *testing.T, h *harness, held bool) liveClaim {
	t.Helper()
	const key = "LEGION-208"
	owedIssue(t, h)
	reviewer := newLiveClaim(t, h, key, claim.RoleReviewer)
	architect, err := claim.NewToken(testProject, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	v := record.PlanVersion{Issue: key, Generation: 1, Version: 1, ArtifactID: "plan-" + key, Source: record.PlanSourceOwner,
		GivenBy: architect, GivenAt: at.Add(-time.Hour)}
	tasks := []record.PlanTask{
		{Issue: key, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Do a.", State: record.TaskWaiting},
		{Issue: key, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Do b.", State: record.TaskWaiting},
	}
	steps := []record.PlanStep{
		{Issue: key, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer"},
		{Issue: key, Generation: 1, Task: "a", Position: 2, Role: "reviewer", Type: "review", Agent: "reviewer"},
		{Issue: key, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-2"},
	}
	if !held {
		tasks = append(tasks, record.PlanTask{Issue: key, Generation: 1, Task: "c", PlanVersion: 1, BlockText: "Do c.", Needs: []string{"a", "b"},
			State: record.TaskWaiting})
		steps = append(steps,
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 1, Role: "implementer", Type: "implementation", Agent: "implementer-3"},
			record.PlanStep{Issue: key, Generation: 1, Task: "c", Position: 2, Role: "tester", Type: "testing", Agent: "tester-3"})
	}
	if err := store.Transact(context.Background(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		records := record.NewStore()
		open, err := records.OpenRuns(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, run := range open {
			if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
				return err
			}
		}
		if err := records.DeletePlan(ctx, tx, key, 1); err != nil {
			return err
		}
		if err := records.PutPlan(ctx, tx, v, tasks, steps); err != nil {
			return err
		}
		a := storedTaskID(t, tx, records, key, 1, "a")
		place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
		if err := records.MoveTask(ctx, tx, a, place, record.TaskRunning); err != nil {
			return err
		}
		branch, err := records.AssignTaskBranch(ctx, tx, a)
		if err != nil {
			return err
		}
		if err := records.DeletePullRequest(ctx, tx, "acme/widgets", 42); err != nil {
			return err
		}
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "acme/widgets", Number: 42,
			Branch: branch, Base: "main", HeadSHA: headSHA, CheckedHead: headSHA, Failing: []string{}}); err != nil {
			return err
		}
		if _, err := records.StartRun(ctx, tx, a, place, record.RunStart{Claim: reviewer.token, StartedAt: at,
			Entry: record.RunEntry{Entry: 1, Task: "Review task a."},
			Record: func(ref record.StepRef) record.StepRecord {
				return record.StepRecord{ID: workflow.StepID(key, 1, ref.Place(), ref.Starts()), Task: "a", Step: 2, Kind: record.PlaceStep,
					Role: string(claim.RoleReviewer), Type: "review", Agent: string(reviewer.token), Generation: 1, StartedAt: &at}
			}}); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer.token, StepTask: "a",
			StepPlace: 2}); err != nil {
			return err
		}
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		return records.PutStanding(ctx, tx, *issue, record.PhaseCopy{Phase: phase.Reviewing})
	}); err != nil {
		t.Fatalf("seed the plan of %s: %v", key, err)
	}
	reviewer.worksTask(t, supervise.RequestDeliver{ID: "outbox:reviewer-a-1", Task: "Review task a.", Phase: phase.Reviewing,
		Generation: 1, Entry: 1, Role: claim.RoleReviewer, PlanTask: "a"})
	return reviewer
}

// heldReviewsOfIssue is how many reviews the hold of LEGION-208 keeps (sinks_held_reviews).
func heldReviewsOfIssue(t *testing.T, h *harness) int {
	t.Helper()
	var n int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from sinks_held_reviews where issue = 'LEGION-208'`).Scan(&n); err != nil {
		t.Fatalf("count the reviews the hold of LEGION-208 keeps: %v", err)
	}
	return n
}

// taskAStands fails unless LEGION-208's task a stands running at its step place.
func taskAStands(t *testing.T, h *harness, place int, when string) {
	t.Helper()
	if a := planTasksOf(t, h, "LEGION-208")["a"]; a.State != record.TaskRunning || a.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: place}) {
		t.Fatalf("task a %s stands %s at %+v, want running at step %d", when, a.State, a.Place, place)
	}
}

// changesRequested fails unless the reviewer's request for changes of headSHA decided task a's
// round: a stands at its implementer's step, the reviewer's row holds the request for changes of
// headSHA, and the hold keeps no review.
func changesRequested(t *testing.T, h *harness, when string) {
	t.Helper()
	taskAStands(t, h, 1, when)
	if decision := reviewerDecision(t, h); decision == nil || decision.State != "changes_requested" || decision.Head != headSHA {
		t.Fatalf("the reviewer's round %s holds %+v, want the request for changes of %s", when, decision, headSHA)
	}
	if n := heldReviewsOfIssue(t, h); n != 0 {
		t.Fatalf("the hold keeps %d reviews %s, want none", n, when)
	}
}

// endTheHold registers version 2 of LEGION-208's plan through engine, which keeps a and b and adds
// c, needing both, so it ends the hold of the plan seedReviewOfTaskA seeds held, and fails unless
// the version is taken and the hold ended.
func endTheHold(t *testing.T, h *harness, engine *workflow.Engine) {
	t.Helper()
	architect, err := claim.NewToken(testProject, "LEGION-208", claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	version := plan.Plan{ArtifactID: "plan-LEGION-208", Version: 2}
	for _, task := range []struct {
		id, steps string
		needs     []string
	}{{"a", "implementer reviewer", nil}, {"b", "implementer", nil}, {"c", "implementer tester", []string{"a", "b"}}} {
		parsed, err := plan.ParseSteps(task.steps)
		if err != nil {
			t.Fatal(err)
		}
		version.Tasks = append(version.Tasks, plan.Task{ID: task.id, Text: "Do " + task.id + ".", Needs: task.needs, Steps: parsed})
	}
	result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", "version-2",
		intake.PlanGiven{Issue: "LEGION-208", Generation: 1, GivenBy: architect, Plan: version,
			Held: intake.HeldPlan{ArtifactID: "plan-LEGION-208", Version: 1}}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("version 2 = %+v (refusal %+v), %v; want it taken", result, result.Refusal, err)
	}
	if at := recordedPhase(t, h, "LEGION-208"); at == phase.Held {
		t.Fatalf("LEGION-208 after version 2 stands held (tasks %+v), want the hold ended", planTasksOf(t, h, "LEGION-208"))
	}
}

// The reviewer's request for changes through submit_review on an issue held for its plan's
// unrecorded needs is answered as taken, and it is: the hold keeps it, and the version that ends the
// hold gives it to the workflow core, which decides the round as it does where nothing holds the
// issue.
//   - The control: on the plan whose c needs a and b, nothing holds the issue, and the review ends
//     a's round at once: a goes back to its implementer's step, the reviewer's row holds the request
//     for changes of headSHA, and the hold keeps nothing.
//   - Held: on the plan of a and b alone, the route answers 200 with GitHub's review, the core
//     decides nothing (a stays at its reviewer's step, the reviewer's row holds no decision), and
//     the hold keeps the review once. The same request again is answered the same review, posts
//     nothing more to GitHub, and the hold still keeps one. The version that keeps a and b and adds
//     c, needing both, ends the hold and gives the review to the core: a stands at its
//     implementer's step, the reviewer's row holds the request for changes of headSHA, and the hold
//     keeps nothing.
//
// The fault it catches is a review the route answered 200 for while the core applied nothing of it
// for the hold and nothing kept it (its control: the version's gift of the kept reviews removed
// from the workflow's endSinksHold, under which a stands at its reviewer's step after the version).
func TestASubmittedReviewOfAnIssueHeldForItsPlansNeedsIsTakenByTheVersionThatEndsTheHold(t *testing.T) {
	for _, held := range []bool{false, true} {
		name := "control: the plan's needs are recorded"
		if held {
			name = "the plan's needs are unrecorded"
		}
		t.Run(name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			reviewer := seedReviewOfTaskA(t, h, held)
			request := map[string]any{"event": "request_changes", "body": "The empty list is not covered.", "grantId": reviewer.grant(t)}
			first := submitted(t, submitReview(h, request))
			if !held {
				changesRequested(t, h, "after the review")
				return
			}
			taskAStands(t, h, 2, "after the review while the issue is held")
			if decision := reviewerDecision(t, h); decision != nil && decision.State != "" {
				t.Fatalf("the reviewer's round holds %+v while the issue is held, want no decision", decision)
			}
			if n := heldReviewsOfIssue(t, h); n != 1 {
				t.Fatalf("the hold keeps %d reviews after the review, want 1", n)
			}
			request["grantId"] = reviewer.grant(t)
			if again := submitted(t, submitReview(h, request)); again != first || len(github.creates()) != 1 {
				t.Fatalf("the same request again answered %+v after %d creates, want %+v and one create", again, len(github.creates()), first)
			}
			if n := heldReviewsOfIssue(t, h); n != 1 {
				t.Fatalf("the hold keeps %d reviews after the same request again, want 1", n)
			}
			endTheHold(t, h, engine)
			changesRequested(t, h, "after version 2")
		})
	}
}

// GitHub's webhook of the reviewer's review can reach the daemon while the review route still waits
// on GitHub's answer to the create, before the route records the review's id: that webhook names no
// submission the record holds, and the route's copy of the review, with the submission, follows
// it. On an issue held for its plan's unrecorded needs the hold keeps each copy under the entry its
// submission names, and the version that ends the hold gives them in that order. The core decides
// the round on the first, with the submission the record holds by then, as on a review whose route
// recorded it before its webhook came: a goes back to its implementer's step and the reviewer's row
// holds the request for changes of headSHA. Each case is the reviewer's request for changes on the
// plan of a and b alone, and GitHub's webhook of it, both submitted at one time.
//   - The control: the webhook comes after the route's 200, so it names the submission the route
//     recorded, and the hold keeps the one review once.
//   - GitHub's webhook first, delivered inside the create: the hold keeps the webhook's copy, with
//     no submission, and then the route's.
//
// The fault it catches is a version that gives a kept review without the submission the record
// holds by then: the webhook's copy names no reviewer's claim and decides nothing, yet spends the
// review's key, which the route's copy shares, so the route's copy is that event again and the round
// stays undecided (its control: the version gives each kept review to the middle of the engine's
// review handling, applyReview at 9744f6c5, which restores no submission).
func TestAKeptWebhookThatCameBeforeTheRouteRecordedTheReviewDecidesItsRound(t *testing.T) {
	for _, webhookFirst := range []bool{false, true} {
		name := "control: the webhook after the route's answer"
		if webhookFirst {
			name = "GitHub's webhook first"
		}
		t.Run(name, func(t *testing.T) {
			h, engine, github := newReviewHarness(t)
			github.at = time.Now().UTC().Truncate(time.Second)
			reviewer := seedReviewOfTaskA(t, h, true)
			const body = "The empty list is not covered."
			// webhook applies GitHub's webhook of the review the last create took, as the daemon's
			// listener applies it: the review App's, at headSHA, at GitHub's submission time.
			webhook := func() {
				id := int64(4200 + len(github.creates()))
				result, err := intake.ApplyFact(context.Background(), h.store.Pool(), "test", fmt.Sprintf("webhook-%d", id), intake.PullRequestReview{
					Repo: "acme/widgets", Number: 42, ID: id, State: "changes_requested", CommitID: headSHA, HeadSHA: headSHA,
					Author: owedReviewApp, Body: body, SubmittedAt: github.at}, engine)
				if err != nil || result.Refusal != nil {
					t.Errorf("apply GitHub's webhook of review %d = %+v, %v", id, result.Refusal, err)
				}
			}
			if webhookFirst {
				github.posted = webhook
			}
			submitted(t, submitReview(h, map[string]any{"event": "request_changes", "body": body, "grantId": reviewer.grant(t)}))
			if !webhookFirst {
				webhook()
			}
			taskAStands(t, h, 2, "after the review and its webhook while the issue is held")
			kept := 1
			if webhookFirst {
				kept = 2
			}
			if n := heldReviewsOfIssue(t, h); n != kept {
				t.Fatalf("the hold keeps %d reviews after the review and its webhook, want %d: the case's premise", n, kept)
			}
			endTheHold(t, h, engine)
			changesRequested(t, h, "after version 2")
		})
	}
}
