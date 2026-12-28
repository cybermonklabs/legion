package api

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdLock opens a transaction that runs lock and keeps it until the returned release runs, so a
// test can stop requests at a known point and let them through together.
func holdLock(t *testing.T, database *store.Store, lock string, args ...any) (release func()) {
	t.Helper()
	tx := holdLockOn(t, database, lock, args...)
	return sync.OnceFunc(func() { _ = tx.Rollback(context.Background()) })
}

// holdLockOn opens a transaction that runs lock and holds it until the test ends, and answers that
// transaction, which a wait for a backend queued behind it reads (backendQueuedBehind); holdLock
// answers its release instead.
func holdLockOn(t *testing.T, database *store.Store, lock string, args ...any) pgx.Tx {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin the holding transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), lock, args...); err != nil {
		t.Fatalf("take %q: %v", lock, err)
	}
	return tx
}

// cancelOnceQueued runs search while lock is held, cancels the backend that queues behind it
// (backendQueuedBehind), so Postgres ends that one statement with 57014, and answers what search
// answered once the lock is let go.
func cancelOnceQueued[T any](t *testing.T, database *store.Store, lock string, search func() T) T {
	t.Helper()
	holder := holdLockOn(t, database, lock)
	answered := make(chan T, 1)
	go func() { answered <- search() }()
	return cancelQueued(t, database, holder, answered)
}

// cancelQueued cancels the backend that queues behind holder's lock (backendQueuedBehind), so
// Postgres ends that one statement with 57014, and answers what the search answered on answered
// once the lock is let go.
func cancelQueued[T any](t *testing.T, database *store.Store, holder pgx.Tx, answered <-chan T) T {
	t.Helper()
	pid := backendQueuedBehind(t, database, holder, answered)
	if _, err := database.Pool.Exec(context.Background(), "select pg_cancel_backend($1)", int64(pid)); err != nil {
		t.Fatalf("cancel backend %d: %v", pid, err)
	}
	answer := testwait.Receive(t, "the search whose statement the test cancelled", answered)
	_ = holder.Rollback(context.Background())
	return answer
}

// letGoOnceWaited lets holder's lock go once the backend queued behind it (backendQueuedBehind)
// has waited longer than d by Postgres's record of when the wait began (pg_locks.waitstart), so
// each statement the backend runs after it starts more than d after every statement it ran before.
func letGoOnceWaited[T any](t *testing.T, database *store.Store, holder pgx.Tx, answered <-chan T, d time.Duration) {
	t.Helper()
	pid := backendQueuedBehind(t, database, holder, answered)
	testwait.Until(t, fmt.Sprintf("backend %d to wait past %s behind the lock", pid, d), func() (struct{}, bool) {
		var past bool
		err := database.Pool.QueryRow(context.Background(),
			`select exists(select from pg_locks where pid = $1 and not granted and clock_timestamp() - waitstart > make_interval(secs => $2))`,
			int64(pid), d.Seconds()).Scan(&past)
		if err != nil {
			t.Fatalf("read how long backend %d has waited: %v", pid, err)
		}
		return struct{}{}, past
	})
	_ = holder.Rollback(context.Background())
}

// backendQueuedBehind waits for a backend of database to queue behind a lock holder's
// transaction owns (storetest.QueuedBehind), and answers it. It fails the test with the search's
// answer where the search answered on answered first, never having waited on that lock. It reads
// the backends by their queue, not by their statement (storetest.WaitForStatementBehind), since
// pg_stat_activity holds a search statement's text cut to track_activity_query_size.
func backendQueuedBehind[T any](t *testing.T, database *store.Store, holder pgx.Tx, answered <-chan T) uint32 {
	t.Helper()
	return testwait.Until(t, "a backend to queue behind the lock", func() (uint32, bool) {
		select {
		case answer := <-answered:
			t.Fatalf("the search answered %+v before a statement of it queued behind the lock", answer)
		default:
		}
		rows, err := database.Pool.Query(context.Background(), `select pid from pg_stat_activity where datname = current_database() and pid <> pg_backend_pid()`)
		if err != nil {
			t.Fatalf("read the database's backends: %v", err)
		}
		pids, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		if err != nil {
			t.Fatalf("read the database's backends: %v", err)
		}
		for _, pid := range pids {
			queued, err := storetest.QueuedBehind(context.Background(), holder, pid)
			if err != nil {
				t.Fatal(err)
			}
			if queued {
				return pid, true
			}
		}
		return 0, false
	})
}
