package workflow

import (
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedReviewOfB seeds LEGION-208 at reviewing on a plan of task a, `implementer tester`, running at
// its tester's step, and task b, `implementer reviewer`, running at its reviewer's step, each with
// its own pull request (a's #44 at head-a, b's #45 at head-b), and b's reviewer's run open at entry
// 1 under the claim of its agent, reviewer-2. Each of a and b runs a step of its own role: two
// tasks whose steps share a role share that role's phases row. Where held, a and b are the plan's
// two tasks and no task needs either, so the plan holds its issue for its unrecorded needs
// (record.SinksHold); else task c, `implementer tester`, needs a and b and waits, so c alone is
// needed by no task and nothing holds the issue. The issue's copy is written at reviewing with no
// hold, so the hold is the load's to write. It answers the engine, logging to the answered log.
func seedReviewOfB(t *testing.T, held bool) (*pgxpool.Pool, *Engine, *lockedLog, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	logged := &lockedLog{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	root := stepRoot(t, pool, phase.Reviewing)
	tasks := []planTask{
		{id: "a", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer", "tester"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "b", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
	}
	if !held {
		tasks = append(tasks, planTask{id: "c", steps: []string{"implementer", "tester"}, agents: []claim.Agent{"implementer-3", "tester-3"}, needs: []string{"a", "b"},
			state: record.TaskWaiting})
	}
	seedTasks(t, pool, root.Key, root.Generation, tasks...)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.DeletePullRequest(t.Context(), tx, root.Repo, 42); err != nil {
			return err
		}
		issue, err := records.Issue(t.Context(), tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s back: %v", root.Key, err)
		}
		return records.PutStanding(t.Context(), tx, *issue, record.PhaseCopy{Phase: phase.Reviewing})
	})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	reviewer := agentClaim(t, root.Key, "reviewer-2")
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
		record.RunEntry{Entry: 1, Task: "Review b."}, stepClock, true)
	seedClaimSession(t, pool, reviewer, "ses-reviewer-2")
	return pool, engine, logged, root
}

// reviewOfB is a request for changes on b's pull request #45 at head-b: a person's with write
// access, as GitHub's webhook delivers it, or, where app, the review App's with the daemon's record
// of its submission by b's reviewer at entry 1, as the review route applies it (api's submitReview).
func reviewOfB(t *testing.T, key string, app bool) intake.PullRequestReview {
	t.Helper()
	review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 45, ID: 4501, State: "changes_requested", CommitID: "head-b",
		HeadSHA: "head-b", Author: "a-writer", AuthorCanWrite: true, Body: "Rename the widget.", SubmittedAt: stepClock.Add(time.Minute)}
	if app {
		review.Author, review.AuthorCanWrite = testReviewApp, false
		review.Submitted = submittedAt(agentClaim(t, key, "reviewer-2"), "head-b", 1)
	}
	return review
}

// heldReviewsOf is how many reviews the hold of key keeps (sinks_held_reviews).
func heldReviewsOf(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from sinks_held_reviews where issue = $1`, key).Scan(&n); err != nil {
		t.Fatalf("count the reviews the hold of %s keeps: %v", key, err)
	}
	return n
}

// reviewTaken is what a request for changes on b's pull request leaves of b and its pull request:
// b's state, place and counts, the review #45 has seen and the decision it holds, and the decision
// b's reviewer's row holds.
type reviewTaken struct {
	state    record.TaskState
	place    record.TaskPlace
	counts   record.ReturnCounts
	seen     record.ReviewOrder
	decision *record.ReviewDecision
	row      *record.ReviewDecision
}

// reviewTakenOf reads reviewTaken on key.
func reviewTakenOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) reviewTaken {
	t.Helper()
	b := tasksOf(t, pool, engine, key)["b"]
	pr := pullRequestsOf(t, pool, key)[45]
	row, _ := record.StepRowOf(issuePhases(t, pool, key), claim.RoleReviewer, "b", 2)
	return reviewTaken{state: b.State, place: b.Place, counts: b.Counts, seen: pr.ReviewSeen, decision: pr.ReviewDecision, row: row.Decision}
}

// A review of a pull request of an issue held for its plan's unrecorded needs is kept, and the
// version that ends the hold gives it to the workflow core, which takes it once, as it takes the same
// review on an issue nothing holds. Each row is a request for changes on b's pull request, by the
// way it reaches the engine: GitHub's webhook of a person's review, and the review App's submission
// by b's reviewer, which the review route applies with the daemon's record of it.
//   - The control: on the plan whose c needs a and b, nothing holds the issue, and the review is
//     taken at once: the core applies it, b goes back to its implementer's step, #45 has seen it,
//     and the hold keeps nothing.
//   - Held: on the plan of a and b alone, the review is taken as a fact, and the core applies
//     nothing of it: b stays at its reviewer's step, and the hold keeps the review, once, and logs
//     one line. The same review delivered again while held is kept no second time. The version
//     that keeps a and b and adds c, needing both, ends the hold and gives the review to the core:
//     b stands where the control's review left it, with the control's counts, #45 has seen and
//     holds what the control's does, b's reviewer's row holds the control's decision, and the hold
//     keeps nothing. The same review delivered once more after the hold is one event again for the
//     core, and changes nothing.
//
// The fault it catches is a review the core applied nothing of for the hold and that nothing kept:
// it was lost, and the round it decides stood undecided after the version (its control: the
// version's gift of the kept reviews removed from endSinksHold, under which b stands at its
// reviewer's step after the version, the core never applied the review, and the hold keeps it).
func TestAReviewOfAnIssueHeldForItsPlansNeedsIsTakenOnceByTheVersionThatEndsTheHold(t *testing.T) {
	t.Parallel()
	for _, app := range []bool{false, true} {
		name := "GitHub's webhook of a person's review"
		if app {
			name = "the review App's submission"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			controlPool, controlEngine, controlLog, controlRoot := seedReviewOfB(t, false)
			review := reviewOfB(t, controlRoot.Key, app)
			mustTake(t, "the review on the plan whose needs are recorded", applyFacts(t, controlPool, controlEngine)("review", review))
			want := reviewTakenOf(t, controlPool, controlEngine, controlRoot.Key)
			if want.state != record.TaskRunning || want.place != stepPlace(1) || want.seen.ID != review.ID {
				t.Fatalf("the control's review left b and #45 at %+v, want b running at its implementer's step and #45 having seen review %d: the case's premise",
					want, review.ID)
			}
			if n := heldReviewsOf(t, controlPool, controlRoot.Key); n != 0 || controlLog.lines(sinksHeldReviewLine) != 0 {
				t.Fatalf("the control kept %d reviews and logged %d lines of a kept review, want none: nothing holds its issue", n,
					controlLog.lines(sinksHeldReviewLine))
			}

			pool, engine, logged, root := seedReviewOfB(t, true)
			apply := applyFacts(t, pool, engine)
			mustTake(t, "the review while the issue is held", apply("review", review))
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks {
				t.Fatalf("%s after the review stands %s, want held for its plan's unrecorded needs: the case's premise", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskRunning, stepPlace(2))
			if reviewApplied(t, pool, root.Key, "sjawhar/legion", 45, review.ID) {
				t.Fatalf("the workflow core applied review %d while the issue was held, want nothing applied", review.ID)
			}
			mustTake(t, "the same review again while the issue is held", apply("review-again", review))
			if n, lines := heldReviewsOf(t, pool, root.Key), logged.lines(sinksHeldReviewLine); n != 1 || lines != 1 {
				t.Fatalf("the hold keeps %d reviews and logged %d lines of a kept review after the review and its second delivery, want 1 and 1", n, lines)
			}

			mustTake(t, "version 2, which ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
				keyed(t, "a", "", []string{"implementer", "tester"}), keyed(t, "b", "", []string{"implementer", "reviewer"}),
				keyed(t, "c", "", []string{"implementer", "tester"}, "a", "b"))))
			if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil {
				t.Fatalf("%s after version 2 stands %s, want no hold", root.Key, sinksSeen(t, pool, engine, root.Key))
			}
			if got := reviewTakenOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, want) {
				t.Fatalf("after version 2 b and #45 stand %+v, want %+v, as the review left them where nothing held the issue", got, want)
			}
			if !reviewApplied(t, pool, root.Key, "sjawhar/legion", 45, review.ID) {
				t.Fatalf("the workflow core applied no review %d once version 2 ended the hold", review.ID)
			}
			if n := heldReviewsOf(t, pool, root.Key); n != 0 {
				t.Fatalf("the hold keeps %d reviews after version 2, want none: the version took each", n)
			}
			mustTake(t, "the same review after the hold", apply("review-after", review))
			if got := reviewTakenOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, want) {
				t.Fatalf("after the review's delivery past the hold b and #45 stand %+v, want %+v: the core took the review once", got, want)
			}
		})
	}
}

// unreadB has GitHub's answer for b's pull request #45 unread at head-b, where CI settled on the
// head with its one check run passed, as seedMergeStateRound seeds #42: an approval of head-b by b's
// reviewer waits on that answer alone.
func unreadB(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	pr := pullRequestsOf(t, pool, key)[45]
	pr.CheckedHead = "head-b"
	pr.CheckRuns = []record.AttemptRun{{Name: "unit tests", ID: 1, Head: "head-b", Conclusion: record.RunSucceeded}}
	seedPR(t, pool, pr)
	if _, err := pool.Exec(t.Context(), `update pull_requests set mergeability = '', merge_state = ''
		where repo = 'sjawhar/legion' and number = 45`); err != nil {
		t.Fatalf("clear GitHub's answer on #45: %v", err)
	}
}

// An approval kept while its issue is held for its plan's unrecorded needs, and given to the
// workflow core by the version that ends the hold, asks GitHub for the merge state its round waits
// on, as the same approval asks where nothing holds the issue: the core leaves that read to the
// engine, which asks it after it applies a review (Engine.Apply's askMergeState). Each case is b's
// reviewer's approval of #45 at head-b, through the review App, with GitHub's answer for head-b
// unread and CI settled there (unreadB).
//   - The control: on the plan whose c needs a and b, nothing holds the issue, and the approval asks
//     one read, of #45. b stands at its reviewer's step until GitHub answers; its answer, mergeable
//     and clean with every check concluded, moves b on.
//   - Held: on the plan of a and b alone, the hold keeps the approval, and the version that keeps a
//     and b and adds c, needing both, ends the hold and gives it. The version asks one read, of
//     #45, and b stands at its reviewer's step; the same answer leaves b and #45 where the control's
//     left them.
//
// The fault it catches is a version that gives a kept approval to the core and asks nothing of
// GitHub: the round stands on an approval whose merge state nobody reads, until another fact of
// #45 or a restart asks (its control: the version gives each kept review to the middle of the
// engine's review handling, applyReview at 9744f6c5, which leaves out the read Engine.Apply asks).
func TestAnApprovalTheVersionGivesAsksGitHubForTheMergeStateItWaitsOn(t *testing.T) {
	t.Parallel()
	b := PullRequestKey{Repo: "sjawhar/legion", Number: 45}
	at := stepClock.Add(time.Hour)
	answer := intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 45, Base: "main", HeadSHA: "head-b",
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReviewsRequested: new(0),
		HeadChecks: record.HeadChecksConcluded, ReadAt: at}
	approval := func(key string) intake.PullRequestReview {
		review := reviewOfB(t, key, true)
		review.State, review.Body = "approved", "Ship it."
		return review
	}
	reading := func(engine *Engine) *[]PullRequestKey {
		var asked []PullRequestKey
		engine.cfg.ReadMergeState = func(read PullRequestKey) { asked = append(asked, read) }
		return &asked
	}

	controlPool, controlEngine, _, controlRoot := seedReviewOfB(t, false)
	unreadB(t, controlPool, controlRoot.Key)
	controlAsked := reading(controlEngine)
	controlApply := applyFacts(t, controlPool, controlEngine)
	mustTake(t, "the approval on the plan whose needs are recorded", controlApply("approval", approval(controlRoot.Key)))
	if !slices.Equal(*controlAsked, []PullRequestKey{b}) {
		t.Fatalf("the control's approval asked GitHub for reads %v, want one of #45: the case's premise", *controlAsked)
	}
	assertTask(t, tasksOf(t, controlPool, controlEngine, controlRoot.Key), "b", record.TaskRunning, stepPlace(2))
	clockReads(controlEngine, at)
	mustTake(t, "GitHub's answer for #45 on the plan whose needs are recorded", controlApply("answer", answer))
	want := reviewTakenOf(t, controlPool, controlEngine, controlRoot.Key)
	if want.state == record.TaskRunning && want.place == stepPlace(2) {
		t.Fatalf("the control's b after GitHub's answer stands %+v, want it moved on from its reviewer's step: the case's premise", want)
	}

	pool, engine, _, root := seedReviewOfB(t, true)
	unreadB(t, pool, root.Key)
	asked := reading(engine)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the approval while the issue is held", apply("approval", approval(root.Key)))
	if issue := issueOf(t, pool, engine, root.Key); issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks || heldReviewsOf(t, pool, root.Key) != 1 {
		t.Fatalf("%s after the approval stands %s keeping %d reviews, want held for its plan's unrecorded needs keeping the approval: the case's premise",
			root.Key, sinksSeen(t, pool, engine, root.Key), heldReviewsOf(t, pool, root.Key))
	}
	before := len(*asked)
	mustTake(t, "version 2, which ends the hold", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"implementer", "tester"}), keyed(t, "b", "", []string{"implementer", "reviewer"}),
		keyed(t, "c", "", []string{"implementer", "tester"}, "a", "b"))))
	if issue := issueOf(t, pool, engine, root.Key); issue.Hold != nil || heldReviewsOf(t, pool, root.Key) != 0 {
		t.Fatalf("%s after version 2 stands %s keeping %d reviews, want no hold and none kept", root.Key, sinksSeen(t, pool, engine, root.Key),
			heldReviewsOf(t, pool, root.Key))
	}
	if got := (*asked)[before:]; !slices.Equal(got, []PullRequestKey{b}) {
		t.Fatalf("version 2, which gave the kept approval, asked GitHub for reads %v, want one of #45, as the approval asks where nothing holds the issue", got)
	}
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskRunning, stepPlace(2))
	clockReads(engine, at)
	mustTake(t, "GitHub's answer for #45 after version 2", apply("answer", answer))
	if got := reviewTakenOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, want) {
		t.Fatalf("after GitHub's answer b and #45 stand %+v, want %+v, as the answer left them where nothing held the issue", got, want)
	}
}
