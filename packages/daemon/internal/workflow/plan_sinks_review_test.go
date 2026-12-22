package workflow

import (
	"fmt"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// seedReviewOfB seeds LEGION-208 at reviewing on a plan of tasks a and b, each `implementer
// reviewer` and each running at its reviewer's step, each with its own pull request (a's #44 at
// head-a, b's #45 at head-b), and b's reviewer's run open at entry 1 under the claim of its agent,
// reviewer-2. Where held, a and b are the plan's two tasks and no task needs either, so the plan
// holds its issue for its unrecorded needs (record.SinksHold); else task c, `implementer`, needs a
// and b and waits, so c alone is needed by no task and nothing holds the issue. The issue's copy is
// written at reviewing with no hold, so the hold is the load's to write. It answers the engine,
// logging to the answered log.
func seedReviewOfB(t *testing.T, held bool) (*pgxpool.Pool, *Engine, *lockedLog, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	logged := &lockedLog{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	root := stepRoot(t, pool, phase.Reviewing)
	reviewing := func(id string, agents ...claim.Agent) planTask {
		return planTask{id: id, steps: []string{"implementer", "reviewer"}, agents: agents, state: record.TaskRunning, place: stepPlace(2)}
	}
	tasks := []planTask{reviewing("a", "implementer", "reviewer"), reviewing("b", "implementer-2", "reviewer-2")}
	if !held {
		tasks = append(tasks, planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"},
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
// b's state, place and counts, and what #45 has seen and decided.
type reviewTaken struct {
	state    record.TaskState
	place    record.TaskPlace
	counts   record.ReturnCounts
	seen     record.ReviewOrder
	decision *record.ReviewDecision
}

// reviewTakenOf reads reviewTaken on key.
func reviewTakenOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) reviewTaken {
	t.Helper()
	b := tasksOf(t, pool, engine, key)["b"]
	pr := pullRequestsOf(t, pool, key)[45]
	return reviewTaken{state: b.State, place: b.Place, counts: b.Counts, seen: pr.ReviewSeen, decision: pr.ReviewDecision}
}

// A review of a pull request of an issue held for its plan's unrecorded needs is kept, and the
// version that ends the hold gives it to the workflow core, which takes it once, as it takes the same
// review on an issue nothing holds. Each row is a request for changes on b's pull request, by the
// way it reaches the engine: GitHub's webhook of a person's review, and the review App's submission
// by b's reviewer, which the review route applies with the daemon's record of it.
//   - The control: on the plan whose c needs a and b, nothing holds the issue, and the review is
//     taken at once: the core applies it, b goes back to its implementer's step, #45 has seen and
//     decided it, and the hold keeps nothing.
//   - Held: on the plan of a and b alone, the review is taken as a fact, and the core applies
//     nothing of it: b stays at its reviewer's step, and the hold keeps the review, once, and logs
//     one line. The same review delivered again while held is kept no second time. The version
//     that keeps a and b and adds c, needing both, ends the hold and gives the review to the core:
//     b stands where the control's review left it, with the control's counts, and #45 has seen and
//     decided what the control's has, and the hold keeps nothing. The same review delivered once
//     more after the hold is one event again for the core, and changes nothing.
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
			if want.state != record.TaskRunning || want.place != stepPlace(1) || want.seen.ID != review.ID || want.decision == nil {
				t.Fatalf("the control's review left b and #45 at %+v, want b running at its implementer's step and #45 having seen and decided review %d: the case's premise",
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
				keyed(t, "a", "", []string{"implementer", "reviewer"}), keyed(t, "b", "", []string{"implementer", "reviewer"}),
				keyed(t, "c", "", []string{"implementer"}, "a", "b"))))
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
