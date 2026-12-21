package workflow

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The engine's reader of a task's reviewer reads the agent the plan names for that task's reviewer
// step: tasks a and b stand at their review (twoAgentTasks), and the stuck notice of b's round, which
// the deferred-read sweep still tells (tellStuckReview), names rev-b's topic. The reviewer's row now
// names a's rev-a. The other two readers - the claim a review-App review is judged by, and the stuck
// round's role message - are the workflow core's since INFRA-3570 S3 (its reviewerClaim reads the
// claim of the reviewer step's run, core/workflow/review.go), and its tables test them.
//
// The fault it catches is a reviewer read from the role's row (its control: tellStuckReview reading
// stepWorker with no plan, under which it reaches a's rev-a).
func TestTheReviewerReadersOfATaskReadItsOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	revB := agentClaim(t, "LEGION-208", "rev-b")
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: ownTaskHeadB, state: "blocked", reason: "GitHub answers blocked for head " + ownTaskHeadB}

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, _ *record.PullRequest) error {
		return engine.tellStuckReview(ctx, tx, s, stuck, "the reviewer")
	})

	var topic string
	if err := pool.QueryRow(t.Context(), `select payload->>'topic' from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'topic' <> ''`).Scan(&topic); err != nil {
		t.Fatalf("read the stuck round's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(revB); topic != want {
		t.Errorf("the stuck round's notice names the topic %s, want %s", topic, want)
	}
}

// The expiry of a deferred review on task b's reviewer step names task b's own reviewer agent
// rev-b in the review-stuck notice's topic, while the reviewer's phases row now names task a's
// rev-a: expireDeferredReviews reads each task's due row, resolves its task scope and pull request,
// and passes the task's copy (s.issue) to finishDeferredReview and tellStuckReview.
//
// The fault it catches is expireDeferredReviews passing the bare issue (or reading only the role's
// row now) to finishDeferredReview (its control: passing *issue instead of view in
// expireDeferredReviews, under which tellStuckReview names a's rev-a).
func TestDeferredReviewExpiryNamesTheTasksOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	revB := agentClaim(t, "LEGION-208", "rev-b")

	// Record a due deferred review on task b's reviewer row (entry 1), while task a's reviewer row
	// (entry 2, seeded by twoAgentTasks) stands as the role's row now.
	seedPhase(t, pool, record.PhaseRow{
		Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: revB,
		StepTask: "b", StepPlace: 3, Entry: 1,
		CompletedAt:    engine.now().Add(-classify.NullMergeableTellAfter - time.Minute),
		HandoffRecord:  "review-b",
		HandoffVersion: 1,
		Decision: &record.ReviewDecision{
			State: "approved",
			Head:  ownTaskHeadB,
			DeferredStuck: &record.DeferredReviewStuck{
				Repo: "sjawhar/legion", Number: 45, Head: ownTaskHeadB,
				HandoffRecord: "review-b", HandoffVersion: 1,
			},
		},
	})

	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		return engine.expireDeferredReviews(t.Context(), tx)
	}); err != nil {
		t.Fatalf("expireDeferredReviews: %v", err)
	}

	var topic string
	if err := pool.QueryRow(t.Context(),
		`select payload->>'topic' from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'kind' = 'review-stuck'`).Scan(&topic); err != nil {
		t.Fatalf("read the expired deferred review's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(revB); topic != want {
		t.Fatalf("expired deferred review notice topic = %s, want task b's reviewer %s", topic, want)
	}
}
