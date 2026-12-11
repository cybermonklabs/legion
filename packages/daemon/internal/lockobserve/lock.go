package lockobserve

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// Outcome distinguishes a take from an ignored reentrant or absent row and a failed call.
type Outcome uint8

const (
	Taken Outcome = iota + 1
	Ignored
	Failed
)

// Observer receives the actual PostgreSQL key after each take completes.
type Observer interface {
	LockWaited(label string, key int64, pair bool, wait time.Duration, took bool)
	LockHeld(label string, held time.Duration)
	LockWaitStarted(label string) func(int64, bool, Outcome)
}

// FactSQL takes the global fact lock and returns the key PostgreSQL took.
const FactSQL = "select k, pg_advisory_xact_lock(k) from (select hashtext('legion.apply_fact')::bigint as k) key"

// Take uses a pool transaction's timing, or executes directly on a raw transaction.
func Take(ctx context.Context, tx pgx.Tx, label string, pair bool, sql string, args ...any) error {
	if timed, ok := tx.(interface {
		TakeXactLock(context.Context, string, bool, string, ...any) error
	}); ok {
		return timed.TakeXactLock(ctx, label, pair, sql, args...)
	}
	_, err := tx.Exec(ctx, sql, args...)
	return err
}

// Fact takes the shared global fact and tree lifecycle lock.
func Fact(ctx context.Context, tx pgx.Tx) error {
	return Take(ctx, tx, "apply_fact", false, FactSQL)
}
