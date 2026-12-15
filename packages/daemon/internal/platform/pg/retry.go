package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/fault"
)

// RetryClass selects the errors an operation may retry.
type RetryClass int

// RetryDaemonStore retries errors that may clear on a later daemon-store transaction.
const RetryDaemonStore RetryClass = 1

// UntilCommitted repeats a daemon-store operation only after a retryable failure.
func UntilCommitted(ctx context.Context, class RetryClass, pool BeginPool, run func(context.Context, int) error) error {
	if class != RetryDaemonStore {
		return fmt.Errorf("platform/pg: unknown retry class %d", class)
	}
	return untilCommitted(ctx, pool, run, waitRetry)
}

func waitRetry(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func untilCommitted(ctx context.Context, pool BeginPool, run func(context.Context, int) error, waitFor func(context.Context, time.Duration) bool) error {
	for attempt := 1; ; attempt++ {
		err := run(ctx, attempt)
		if err == nil {
			return nil
		}
		var unknown *outcomeUnknownError
		switch {
		case errors.As(err, &unknown):
			switch result, _ := pollOutcome(ForConcurrentWorker(ctx), pool, unknown.xid, 0); result {
			case outcomeCommitted:
				return nil
			case outcomeUnknown:
				return err
			}
		case transactFault(err).Class != fault.Transient:
			return err
		}
		if !waitFor(ctx, fault.Backoff(attempt-1)) {
			return err
		}
	}
}

func transactFault(err error) *fault.Error {
	var notCommitted *notCommittedError
	code := ""
	switch {
	case errors.As(err, &notCommitted):
		code = fault.NotCommitted
	case errors.Is(err, poolguard.ErrNestedAcquire):
		code = fault.NestedAcquire
	}
	return fault.PostgresCode(fault.Transact, code, err)
}
