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

// RetrySessionStore retries an explicitly repairable session-store failure, without delay.
const RetrySessionStore RetryClass = 2

// TryAgainError reports a session-store attempt whose connection was closed for repair.
type TryAgainError struct{ Err error }

func (e *TryAgainError) Error() string { return e.Err.Error() }
func (e *TryAgainError) Unwrap() error { return e.Err }

// ErrTriesSpent marks a session-store transaction that exhausted its four attempts.
var ErrTriesSpent = errors.New("platform/pg: the transaction failed on each of its tries")

// TriesSpentError retains the last failure after a session-store retry bound.
type TriesSpentError struct{ Err error }

func (e *TriesSpentError) Error() string        { return fmt.Sprintf("%v: %v", ErrTriesSpent, e.Err) }
func (e *TriesSpentError) Unwrap() error        { return e.Err }
func (e *TriesSpentError) Is(target error) bool { return target == ErrTriesSpent }

// UntilCommitted repeats an operation only for the errors its retry class admits.
func UntilCommitted(ctx context.Context, class RetryClass, pool BeginPool, run func(context.Context, int) error) error {
	if class != RetryDaemonStore && class != RetrySessionStore {
		return fmt.Errorf("platform/pg: unknown retry class %d", class)
	}
	return untilCommittedClass(ctx, class, pool, run, waitRetry)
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
	return untilCommittedClass(ctx, RetryDaemonStore, pool, run, waitFor)
}

func untilCommittedClass(ctx context.Context, class RetryClass, pool BeginPool, run func(context.Context, int) error, waitFor func(context.Context, time.Duration) bool) error {
	for wait, attempt := outcomeRetryFirst, 1; ; wait, attempt = min(2*wait, outcomeRetryMax), attempt+1 {
		err := run(ctx, attempt)
		if err == nil {
			return nil
		}
		if class == RetrySessionStore {
			var retry *TryAgainError
			if !errors.As(err, &retry) {
				return err
			}
			if attempt >= SessionStoreTries {
				return &TriesSpentError{Err: retry.Err}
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
	case "57P01", "57P02", "57P03":
		return true
	}
	return false
}
