package workflow

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// ObserveStepAgentWait records a completed step once the wait for its successor's agent commits.
// The caller must have kept the wait in the current transaction.
func ObserveStepAgentWait(ctx context.Context, issue string, generation uint64, task string, from phase.Phase) {
	if from == "" || from == phase.Admitted {
		return
	}
	if clock := metrics.From(ctx).StepClock(); clock != nil {
		pg.OnCommitBeforeRelease(ctx, func() { clock.Waited(issue, generation, task, string(from), time.Now()) })
	}
}

// observeStepStart runs before releasing the fact gate and before waking the outbox lane.
func observeStepStart(ctx context.Context, issue string, generation uint64, task string, completed phase.Phase, waited bool, rowID *int64) {
	clock := metrics.From(ctx).StepClock()
	if clock == nil {
		return
	}
	pg.OnCommitBeforeRelease(ctx, func() {
		if *rowID <= 0 {
			return
		}
		now := time.Now()
		if waited {
			clock.HandedOn(issue, generation, task, *rowID, now)
		} else {
			clock.Ended(*rowID, string(completed), now)
		}
	})
}

func forgetWaitedStep(ctx context.Context, issue string, generation uint64, task string) {
	if clock := metrics.From(ctx).StepClock(); clock != nil {
		pg.OnCommitBeforeRelease(ctx, func() { clock.Forget(issue, generation, task) })
	}
}

func forgetWaitedGeneration(ctx context.Context, issue string, generation uint64) {
	if clock := metrics.From(ctx).StepClock(); clock != nil {
		pg.OnCommitBeforeRelease(ctx, func() { clock.ForgetGeneration(issue, generation) })
	}
}
