package workflow

import (
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func submission(review intake.PullRequestReview) record.SubmittedReview {
	if review.Submitted == nil {
		return record.SubmittedReview{}
	}
	return *review.Submitted
}
