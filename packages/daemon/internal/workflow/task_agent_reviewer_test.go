package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheReviewerReadersOfATaskReadItsOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"})
	revB := agentClaim(t, "LEGION-208", "rev-b")
	stuck := round{outcome: roundStuck, cause: stuckMergeState, head: ownTaskHeadB, state: "blocked", reason: "GitHub answers blocked for head " + ownTaskHeadB}

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, _ *record.PullRequest) error {
		held, err := engine.reviewersClaim(ctx, tx, s)
		if err != nil {
			return err
		}
		if held != revB {
			t.Errorf("b's reviewer's claim is read as %s, want %s", held, revB)
		}
		if err := engine.tellStuckReview(ctx, tx, s, stuck, "the reviewer"); err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleReviewer)
		if err != nil {
			return err
		}
		row.Decision = &record.ReviewDecision{State: "approved", Head: ownTaskHeadB}
		return engine.tellStuckMergeState(ctx, tx, s, row, stuck, "the reviewer")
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
