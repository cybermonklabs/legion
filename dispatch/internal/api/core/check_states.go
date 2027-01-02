package core

import (
	"context"

	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/cievents"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/workflowstore"
)

type CheckStatesSchedule struct {
	MinGap, Retry, RetryMax time.Duration `json:"-" dispatch:"private"`
	Batch, Rounds, Part     int           `json:"-" dispatch:"private"`
}

func ReadReviewCIEvidence(ctx context.Context, q store.Queryer, repo, head string) (workflowstore.ReviewCIEvidence, error) {
	held, err := cievents.ReadEvidence(ctx, q, repo, head)
	return workflowstore.ReviewCIEvidence(held), err
}
