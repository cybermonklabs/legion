package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

var readinessRetry = bootprobe.Retry{Initial: time.Second, Max: time.Minute}

func readinessAttempt(attempt func(context.Context) error, bound time.Duration, transient func(error) bool) func(context.Context) bootprobe.Outcome {
	return readinessAttemptWithContext(attempt, bound, func(_ context.Context, err error) bool {
		return transient(err)
	})
}

func readinessAttemptWithContext(attempt func(context.Context) error, bound time.Duration, transient func(context.Context, error) bool) func(context.Context) bootprobe.Outcome {
	return func(ctx context.Context) bootprobe.Outcome {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		err := attempt(bounded)
		if err == nil {
			return bootprobe.Outcome{Passed: true}
		}
		if transient(bounded, err) {
			return bootprobe.Outcome{Detail: err.Error()}
		}
		return bootprobe.Outcome{Refusal: err}
	}
}
