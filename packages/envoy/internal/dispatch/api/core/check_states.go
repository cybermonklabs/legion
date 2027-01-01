package core

import (
	"context"

	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type CheckStatesSchedule struct {
	MinGap, Retry, RetryMax, HeldBackstop time.Duration `json:"-" dispatch:"private"`
	Batch, Rounds, Part                   int           `json:"-" dispatch:"private"`
}

func ReadReviewCIEvidence(ctx context.Context, q store.Queryer, repo, head string) (workflowstore.ReviewCIEvidence, error) {
	held, err := cievents.ReadEvidence(ctx, q, repo, head)
	return workflowstore.ReviewCIEvidence(held), err
}
