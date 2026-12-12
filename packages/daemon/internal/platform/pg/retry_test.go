package pg

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

type safeRetryError struct{}

func (safeRetryError) Error() string     { return "not sent" }
func (safeRetryError) SafeToRetry() bool { return true }

func TestTheDaemonStoreRetryClassRunsAgainOnlyAfterAFailureThatPasses(t *testing.T) {
	t.Parallel()
	t.Run("public retry class", func(t *testing.T) {
		unique := &pgconn.PgError{Code: "23505"}
		attempts := 0
		err := UntilCommitted(context.Background(), RetryDaemonStore, nil, func(_ context.Context, _ int) error {
			attempts++
			if attempts > 1 {
				return nil
			}
			return unique
		})
		if !errors.Is(err, unique) || attempts != 1 {
			t.Fatalf("unique violation: error=%v attempts=%d, want the violation and one attempt", err, attempts)
		}
		attempts = 0
		err = UntilCommitted(context.Background(), RetryDaemonStore, nil, func(_ context.Context, _ int) error {
			attempts++
			if attempts == 1 {
				return &pgconn.PgError{Code: "40001"}
			}
			return nil
		})
		if err != nil || attempts != 2 {
			t.Fatalf("serialization failure: error=%v attempts=%d, want success after two attempts", err, attempts)
		}
	})
	for _, tc := range []struct {
		name string
		err  error
		want bool
	}{
		{"connection", &pgconn.PgError{Code: "08006"}, true},
		{"serialization", &pgconn.PgError{Code: "40001"}, true},
		{"deadlock", &pgconn.PgError{Code: "40P01"}, true},
		{"resources", &pgconn.PgError{Code: "53300"}, true},
		{"shutdown", &pgconn.PgError{Code: "57P01"}, true},
		{"crash", &pgconn.PgError{Code: "57P02"}, true},
		{"starting", &pgconn.PgError{Code: "57P03"}, true},
		{"aborted commit", &notCommittedError{xid: "42", lost: errors.New("lost")}, true},
		{"not sent", safeRetryError{}, true},
		{"unique violation", &pgconn.PgError{Code: "23505"}, false},
		{"ordinary error", errors.New("no"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			attempts := 0
			var waits []time.Duration
			err := untilCommitted(context.Background(), RetryDaemonStore, nil, func(context.Context, int) error {
				attempts++
				if attempts == 1 {
					return tc.err
				}
				return nil
			}, func(_ context.Context, d time.Duration) bool {
				waits = append(waits, d)
				return true
			})
			if tc.want {
				if err != nil || attempts != 2 || !reflect.DeepEqual(waits, []time.Duration{time.Second}) {
					t.Fatalf("retryable %s: error=%v attempts=%d waits=%v", tc.name, err, attempts, waits)
				}
			} else if !errors.Is(err, tc.err) || attempts != 1 || len(waits) != 0 {
				t.Fatalf("non-retryable %s: error=%v attempts=%d waits=%v", tc.name, err, attempts, waits)
			}
		})
	}
	var waits []time.Duration
	attempts := 0
	err := untilCommitted(context.Background(), RetryDaemonStore, nil, func(context.Context, int) error {
		attempts++
		if attempts < 8 {
			return &pgconn.PgError{Code: "40001"}
		}
		return nil
	}, func(_ context.Context, d time.Duration) bool {
		waits = append(waits, d)
		return true
	})
	want := []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 16 * time.Second, 30 * time.Second, 30 * time.Second}
	if err != nil || !reflect.DeepEqual(waits, want) {
		t.Fatalf("retry backoff = %v, error %v, want %v", waits, err, want)
	}
}
