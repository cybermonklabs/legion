package pg

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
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
	for wait, attempt := outcomeRetryFirst, 1; ; wait, attempt = min(2*wait, outcomeRetryMax), attempt+1 {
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
		case !retryable(err):
			return err
		}
		if !waitFor(ctx, wait) {
			return err
		}
	}
}

func retryable(err error) bool {
	var notCommitted *notCommittedError
	if errors.As(err, &notCommitted) || pgconn.SafeToRetry(err) {
		return true
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	switch pgErr.Code[:min(2, len(pgErr.Code))] {
	case "08", "40", "53":
		return true
	}
	switch pgErr.Code {
	case "23505", "57P01", "57P02", "57P03":
		return true
	}
	return false
}
