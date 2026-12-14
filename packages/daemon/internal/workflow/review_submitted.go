package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// judgedWhenSubmitted says whether fact is a delivery of a review the daemon itself submitted
// (record.SubmittedReview) that does not carry that record: the review's webhook, which reaches
// intake whenever GitHub sends it. The review submission route writes the record and applies the
// review with it in one transaction (intake.PullRequestReview.Submitted), so a webhook that finds
// the record comes after the review was judged with it, and judges nothing. One that finds none
// came before the record was written, or is of a review the daemon never submitted: it is judged
// as a review-App review of nobody's (RefusesRound), which decides nothing, and the route's own
// application judges the review with its record after it.
func (e *Engine) judgedWhenSubmitted(ctx context.Context, tx pgx.Tx, fact intake.PullRequestReview) (bool, error) {
	if fact.Submitted != nil || fact.ID == 0 || !e.byReviewApp(fact.Author) {
		return false, nil
	}
	recorded, err := e.store.SubmittedReviewOf(ctx, tx, fact.Repo, fact.ID)
	if err != nil || recorded == nil {
		return false, err
	}
	e.logOnCommit(ctx, "workflow: a delivery of a review the daemon submitted judges nothing: the review was judged when it was recorded",
		"repo", fact.Repo, "pull_request", fact.Number, "review", fact.ID, "claim", string(recorded.Claim), "head", recorded.Head)
	return true, nil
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
