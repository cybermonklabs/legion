package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestTheSessionStoreRetryClassRepairsItsConnectionAndRetries(t *testing.T) {
	failure := errors.New("the connection cannot be repaired")
	attempts, reopens := 0, 0
	err := UntilCommitted(context.Background(), RetrySessionStore, nil, func(ctx context.Context, try int) error {
		attempts++
		if try > 1 {
			reopens++
		}
		if try < SessionStoreTries {
			return &TryAgainError{Err: failure}
		}
		return nil
	})
	if err != nil || attempts != 4 || reopens != 3 {
		t.Fatalf("success after repairs: %v; attempts=%d reopens=%d, want nil, 4, 3", err, attempts, reopens)
	}
	attempts = 0
	err = UntilCommitted(context.Background(), RetrySessionStore, nil, func(context.Context, int) error {
		attempts++
		return &TryAgainError{Err: failure}
	})
	var spent *TriesSpentError
	if !errors.Is(err, ErrTriesSpent) || !errors.As(err, &spent) || !errors.Is(spent.Err, failure) || attempts != 4 {
		t.Fatalf("four failures: %v, attempts=%d, want ErrTriesSpent retaining the last failure and 4 attempts", err, attempts)
	}
	attempts = 0
	err = UntilCommitted(context.Background(), RetrySessionStore, nil, func(context.Context, int) error {
		attempts++
		return failure
	})
	if !errors.Is(err, failure) || attempts != 1 {
		t.Fatalf("ordinary failure: %v, attempts=%d, want it returned without retry", err, attempts)
	}
	if got := DecideSessionStep(SessionStep{At: SessionCommit, Try: 1, Err: failure, Closed: true}); got != SessionCloseAndReturn {
		t.Fatalf("failure after COMMIT: %v, want close and return without retry", got)
	}
}

func TestEachFailureOfATransactionIsClosedRetriedOrReturned(t *testing.T) {
	permission := &pgconn.PgError{Severity: "ERROR", Code: "42501"}
	readOnly := &pgconn.PgError{Severity: "ERROR", Code: "25006"}
	fatal := &pgconn.PgError{Severity: "FATAL", Code: "57P01"}
	ordinary := errors.New("ordinary failure")
	for _, row := range []struct {
		name string
		step SessionStep
		want SessionVerdict
	}{
		{"closed holder takes precedence", SessionStep{At: SessionStart, HolderClosed: true, Ended: context.Canceled}, SessionRefuse},
		{"busy start", SessionStep{At: SessionStart, Busy: true}, SessionRefuse},
		{"canceled start", SessionStep{At: SessionStart, Ended: context.Canceled}, SessionCloseAndReturn},
		{"closed start", SessionStep{At: SessionStart, Closed: true}, SessionReopenConnection},
		{"idle start", SessionStep{At: SessionStart}, SessionGoOn},
		{"refused reopen", SessionStep{At: SessionReopen, Err: ordinary}, SessionRefuse},
		{"canceled reopen", SessionStep{At: SessionReopen, Err: ordinary, Ended: context.Canceled}, SessionCloseAndReturn},
		{"opening refusal", SessionStep{At: SessionOpening, Try: 1, Err: ordinary}, SessionTryAgain},
		{"read-only login default", SessionStep{At: SessionCheck, ReadOnlyDefault: true}, SessionRollback},
		{"permission failure", SessionStep{At: SessionWork, Try: 2, Err: permission}, SessionTryAgain},
		{"read-only failure", SessionStep{At: SessionCheck, Try: 1, Err: readOnly}, SessionTryAgain},
		{"connection closed", SessionStep{At: SessionWork, Try: 1, Err: ordinary, Closed: true}, SessionTryAgain},
		{"fatal response", SessionStep{At: SessionWork, Try: 1, Err: fatal}, SessionTryAgain},
		{"ordinary work error", SessionStep{At: SessionWork, Try: 1, Err: ordinary}, SessionRollback},
		{"canceled work", SessionStep{At: SessionWork, Err: ordinary, Ended: context.Canceled}, SessionCloseAndReturn},
		{"commit failure", SessionStep{At: SessionCommit, Err: fatal, Closed: true}, SessionCloseAndReturn},
		{"fourth connection failure", SessionStep{At: SessionOpening, Try: SessionStoreTries, Err: ordinary}, SessionGiveUp},
		{"successful commit", SessionStep{At: SessionCommit, Try: 4}, SessionGoOn},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := DecideSessionStep(row.step); got != row.want {
				t.Fatalf("decision = %v, want %v for %+v", got, row.want, row.step)
			}
		})
	}
}
