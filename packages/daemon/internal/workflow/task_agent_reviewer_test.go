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

func TestTheReviewerReadersOfATaskReadItsOwnReviewer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := twoAgentTasks(t, pool, phase.Reviewing, []claim.Agent{"impl-b", "test-b", "rev-b"})
	revB := agentClaim(t, "LEGION-208", "rev-b")
	stuck := round{outcome: roundStuck, cause: stuckUndecided, head: ownTaskHeadB, reason: "the reviewer completed without a deciding review"}

	onTaskB(t, pool, engine, func(ctx context.Context, tx pgx.Tx, s TaskScope, _ *record.PullRequest) error {
		held, err := engine.reviewersClaim(ctx, tx, s)
		if err != nil {
			return err
		}
		if held != revB {
			t.Errorf("b's reviewer's claim is read as %s, want %s", held, revB)
		}
		return engine.tellStuckReview(ctx, tx, s, stuck, "the reviewer")
	})

	var topic string
	if err := pool.QueryRow(t.Context(), `select payload->>'topic' from outbox where issue = 'LEGION-208' and kind = 'notice' and payload->>'topic' <> ''`).Scan(&topic); err != nil {
		t.Fatalf("read the stuck round's notice: %v", err)
	}
	if want := notify.RoleTopicPrefix + string(revB); topic != want {
		t.Errorf("the stuck round's notice names the topic %s, want %s", topic, want)
	}
	applyRefusingNothing(t, pool, engine, failedDispatchCheck("LEGION-208", statesRepo, ownTaskHeadB, "unit"))
	assertDispatchNoticeRecipients(t, roleMessagesOf(t, pool, "LEGION-208"), "sjawhar/legion#45", ownTaskHeadB, "unit",
		roleToken(t, claim.RoleArchitect), string(revB), string(agentClaim(t, "LEGION-208", "impl-b")))
}
