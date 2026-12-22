package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// attachSubmittedReview restores the daemon's provenance on a webhook or kept review. A stored
// submission proves who posted the review, not that its pull request was already recorded when
// the route applied it. The ordinary review freshness fence decides whether it was judged.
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

// submission is the daemon's record of review where the fact carries one
// (intake.PullRequestReview.Submitted), and the zero record, which names no claim, head or entry,
// where it carries none.
func submission(review intake.PullRequestReview) record.SubmittedReview {
	if review.Submitted == nil {
		return record.SubmittedReview{}
	}
	return *review.Submitted
}
