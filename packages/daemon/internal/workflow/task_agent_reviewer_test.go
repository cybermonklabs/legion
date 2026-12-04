package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The three readers of a task's reviewer read the agent the plan names for that task's reviewer
// step: tasks a and b stand at their review (twoAgentTasks), and on b's copy the reviewer's claim a
// review-App review is judged by is b's rev-b (reviewersClaim), the stuck notice of b's round names
// rev-b's topic (tellStuckReview), and the stuck round's role message goes to rev-b
// (tellStuckMergeState). The reviewer's row now names a's rev-a.
//
// The fault it catches is a reviewer read from the role's row (its controls: each of the three
// reading stepWorker with no plan, under which that reader reaches a's rev-a).
func TestTheReviewerReadersOfATaskReadItsOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"}, nil)
	revB := agentClaim(t, "LEGION-208", "rev-b")
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: ownTaskHeadB, state: "blocked", reason: "GitHub answers blocked for head " + ownTaskHeadB}

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, _ *record.PullRequest) error {
		held, _, err := engine.reviewersClaim(ctx, tx, s.issue)
		if err != nil {
			return err
		}
		if held != revB {
			t.Errorf("b's reviewer's claim is read as %s, want %s", held, revB)
		}
		if err := engine.tellStuckReview(ctx, tx, s.issue, stuck, "the reviewer"); err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		// The round the reviewer approved, whose stuck merge state the role message tells.
		row.Decision = &record.ReviewDecision{State: "approved", Head: ownTaskHeadB}
		return engine.tellStuckMergeState(ctx, tx, s.issue, row, stuck, "the reviewer")
	})

	var topic string
	if err := pool.QueryRow(t.Context(), `select payload->>'topic' from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'topic' <> ''`).Scan(&topic); err != nil {
		t.Fatalf("read the stuck round's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(revB); topic != want {
		t.Errorf("the stuck round's notice names the topic %s, want %s", topic, want)
	}
	var told string
	if err := pool.QueryRow(t.Context(), `select payload->>'role' from outbox where issue = 'LEGION-208' and kind = 'role_message'`).Scan(&told); err != nil {
		t.Fatalf("read the stuck round's role message: %v", err)
	}
	if told != string(revB) {
		t.Errorf("the stuck round's role message went to %s, want b's reviewer %s", told, revB)
	}
}
