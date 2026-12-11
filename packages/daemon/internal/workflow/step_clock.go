package workflow

import (
	"context"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func forgetWaitedStep(ctx context.Context, issue string, generation uint64, task string) {
	if clock := metrics.From(ctx).StepClock(); clock != nil {
		store.OnCommit(ctx, func() { clock.Forget(issue, generation, task) })
	}
}

func forgetWaitedGeneration(ctx context.Context, issue string, generation uint64) {
	if clock := metrics.From(ctx).StepClock(); clock != nil {
		store.OnCommit(ctx, func() { clock.ForgetGeneration(issue, generation) })
	}
}
