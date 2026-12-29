package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

var readinessRetry = bootprobe.Retry{Initial: time.Second, Max: time.Minute}

func readinessAttempt(attempt func(context.Context) error, bound time.Duration, transient func(error) bool) func(context.Context) bootprobe.Outcome {
	return readinessStepAttempt(StepUnknown, attempt, bound, transient)
}

func readinessStepAttempt(step ProbeStep, attempt func(context.Context) error, bound time.Duration, transient func(error) bool) func(context.Context) bootprobe.Outcome {
	return func(ctx context.Context) bootprobe.Outcome {
		run := probeRunIn(ctx)
		limit := bound
		if run != nil && run.clock != nil {
			limit = min(limit, run.deadline.Sub(run.clock.Now()))
			if limit <= 0 {
				return bootprobe.Outcome{Refusal: context.DeadlineExceeded}
			}
		}
		run.begin(step)
		bounded, cancel := context.WithTimeout(ctx, limit)
		defer cancel()
		err := stepped(step, attempt(bounded))
		if run != nil {
			if err := ctx.Err(); err != nil {
				return bootprobe.Outcome{Refusal: run.stop(err)}
			}
			if run.clock != nil && !run.clock.Now().Before(run.deadline) {
				return bootprobe.Outcome{Refusal: run.stop(context.DeadlineExceeded)}
			}
		}
		if err == nil {
			run.succeeded()
			return bootprobe.Outcome{Passed: true}
		}
		if transient(err) {
			return bootprobe.Outcome{Detail: err.Error()}
		}
		return bootprobe.Outcome{Refusal: err}
	}
}
