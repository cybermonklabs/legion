package daemon

import (
	"context"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
)

var readinessRetry = bootprobe.Retry{Initial: time.Second, Max: time.Minute}

func readinessAttempt(attempt func(context.Context) error, bound time.Duration, transient func(error) bool) func(context.Context) bootprobe.Outcome {
	return func(ctx context.Context) bootprobe.Outcome {
		bounded, cancel := context.WithTimeout(ctx, bound)
		defer cancel()
		err := attempt(bounded)
		if err == nil {
			return bootprobe.Outcome{Passed: true}
		}
		if transient(err) {
			return bootprobe.Outcome{Detail: retryDetail(ctx, err)}
		}
		return bootprobe.Outcome{Refusal: err}
	}
}

// answerFreeDetails keys the probe's presentedCredentials in its context (CredentialProbe.Run): its
// retry warnings print no words a service chose in an answer, nor a credential the probe presented
// (answerFree); the daemon's own boot prints the whole error.
type answerFreeDetails struct{}

func retryDetail(ctx context.Context, err error) string {
	if ctx.Value(answerFreeDetails{}) != nil {
		return answerFree(ctx, err).Error()
	}
	return err.Error()
}
