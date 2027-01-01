package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/fault/pgfault"
)

type RetryClass int

const RetryDaemonStore RetryClass = 1

const RetrySessionStore RetryClass = 2

type TryAgainError struct{ Err error }

func (e *TryAgainError) Error() string { return e.Err.Error() }
func (e *TryAgainError) Unwrap() error { return e.Err }

var ErrTriesSpent = errors.New("platform/pg: the transaction failed on each of its tries")

func UntilCommitted(ctx context.Context, class RetryClass, pool BeginPool, run func(context.Context, int) error) error {
	if class != RetryDaemonStore && class != RetrySessionStore {
		return fmt.Errorf("platform/pg: unknown retry class %d", class)
	}
	return untilCommitted(ctx, class, pool, run, waitRetry)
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

func untilCommitted(ctx context.Context, class RetryClass, pool BeginPool, run func(context.Context, int) error, waitFor func(context.Context, time.Duration) bool) error {
	for attempt := 1; ; attempt++ {
		err := run(ctx, attempt)
		if err == nil {
			return nil
		}
		if class == RetrySessionStore {
			var again *TryAgainError
			if !errors.As(err, &again) {
				return err
			}
			if attempt >= SessionStoreTries {
				return fmt.Errorf("%w: %w", ErrTriesSpent, again.Err)
			}
			continue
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
		code = pgfault.NotCommitted
	case errors.Is(err, poolguard.ErrNestedAcquire):
		code = pgfault.NestedAcquire
	}
	return pgfault.PostgresCode(pgfault.Transact, code, err)
}
