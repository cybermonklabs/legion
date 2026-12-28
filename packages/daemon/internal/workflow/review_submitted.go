package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func (e *Engine) attachSubmittedReview(ctx context.Context, tx pgx.Tx, fact *intake.PullRequestReview) error {
	if fact.Submitted != nil || fact.ID == 0 || !e.byReviewApp(fact.Author) {
		return nil
	}
	recorded, err := e.store.SubmittedReviewOf(ctx, tx, fact.Repo, fact.ID)
	if err != nil {
		return err
	}
	fact.Submitted = recorded
	return nil
}

func submission(review intake.PullRequestReview) record.SubmittedReview {
	if review.Submitted == nil {
		return record.SubmittedReview{}
	}
	return *review.Submitted
}
