package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// holdFactLock takes the lock every fact applies under in a transaction of the test's own, as a
// long fact holds it, and rolls that transaction back when the test ends.
func holdFactLock(t *testing.T, pool *store.Pool) pgx.Tx {
	t.Helper()
	fact, err := pool.BeginTx(pg.InClass(context.Background(), pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the fact's transaction: %v", err)
	}
	t.Cleanup(func() { _ = fact.Rollback(context.Background()) })
	if err := intake.SerializeFacts(context.Background(), fact); err != nil {
		t.Fatalf("take the fact lock: %v", err)
	}
	return fact
}

// factLockWaited is whether, within ten seconds, a backend of pool's database waits on an
// advisory lock: the fact lock is the only one the outbox takes, so a waiter is an outbox
// transaction queued behind the fact that holds it.
func factLockWaited(pool *store.Pool) bool {
	return factLockWaitedWithin(pool, 10*time.Second)
}

// factLockWaitedWithin is factLockWaited within bound.
func factLockWaitedWithin(pool *store.Pool, bound time.Duration) bool {
	return testwait.Holds(bound, 10*time.Millisecond, func() bool {
		var waiting int
		err := pool.QueryRow(context.Background(), `select count(*) from pg_locks
			where locktype = 'advisory' and not granted
			  and database = (select oid from pg_database where datname = current_database())`).Scan(&waiting)
		return err == nil && waiting > 0
	})
}

// noticesOf is how many notice rows are queued for issue.
func noticesOf(t *testing.T, pool *store.Pool, issue string) int {
	t.Helper()
	var notices int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2",
		issue, string(record.OutboxKindNotice)).Scan(&notices); err != nil {
		t.Fatalf("count the notices of %s: %v", issue, err)
	}
	return notices
}

// outboxRowsOfKindAnywhere is how many rows of kind the outbox holds, of every issue.
func outboxRowsOfKindAnywhere(t *testing.T, pool *store.Pool, kind record.OutboxKind) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), "select count(*) from outbox where kind = $1", string(kind)).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows: %v", kind, err)
	}
	return rows
}
