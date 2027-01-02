package store

import (
	"context"
	"errors"
	"net"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

const (
	clientGoneBound       = 10 * time.Second
	clientGoneControlSpan = 3 * time.Second
	clientGoneRowLock     = `select 1 from search_items where (kind, id) = ('message', 'client-gone') for update`
)

type clientCheckWait struct {
	name       string
	hold, wait func(context.Context, pgx.Tx) error
}

func clientCheckWaits(t *testing.T, database *Store, name string) []clientCheckWait {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
		values ('message', 'client-gone', now(), 'message', 'client-gone', 'small', ''::tsvector)`); err != nil {
		t.Fatalf("record the search item whose row lock a wait waits for: %v", err)
	}
	busy := clientCheckLock(name + "-busy")
	tree := []DependencyTree{{Root: "CLIENT-" + name, Mode: advisorystore.Exclusive}}
	return []clientCheckWait{
		{name: "ExecLockWait", hold: execLock(busy), wait: execLockWait(busy)},
		{name: "LockRows", hold: execLock(clientGoneRowLock), wait: func(ctx context.Context, tx pgx.Tx) error {
			_, err := LockRows(ctx, tx, clientGoneRowLock)
			return err
		}},
		{name: "a write phase's QueueLockWait", hold: execLock(clientCheckLock(name + "-write")), wait: func(ctx context.Context, tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				b.QueueLockWait("wait for the busy lock", clientCheckLock(name+"-write"))
				return nil
			})
		}},
		{name: "a lock of the registry (LockDependencyTrees)", hold: func(ctx context.Context, tx pgx.Tx) error {
			return LockDependencyTrees(ctx, tx, tree)
		}, wait: func(ctx context.Context, tx pgx.Tx) error {
			return LockDependencyTrees(ctx, tx, tree)
		}},
	}
}

func clientCheckLock(key string) string {
	return `select pg_catalog.pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-test-client-check-` + key + `'))`
}

func clientCheckSessionLock(key string) string {
	return `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('dispatch-test-client-check-` + key + `'))`
}

func clientGonePool(t *testing.T, database *Store) (*Pool, *atomic.Bool) {
	t.Helper()
	config := database.Pool.Config()
	refuse := &atomic.Bool{}
	dial := config.ConnConfig.DialFunc
	config.ConnConfig.DialFunc = func(ctx context.Context, network, address string) (net.Conn, error) {
		if refuse.Load() {
			return nil, errors.New("the test refuses this dial, so no cancel reaches the backend")
		}
		return dial(ctx, network, address)
	}
	opened, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the pool whose dials the test refuses: %v", err)
	}
	t.Cleanup(opened.Close)
	return NewPool(opened), refuse
}

func clientCheckOf(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, where string,
) string {
	t.Helper()
	var check string
	if err := q.QueryRow(context.Background(), `select pg_catalog.current_setting('client_connection_check_interval')`).Scan(&check); err != nil {
		t.Fatalf("read client_connection_check_interval %s: %v", where, err)
	}
	return check
}

func awaitQueued(t *testing.T, holder pgx.Tx, pid uint32, waited <-chan error) {
	t.Helper()
	testwait.Until(t, "the waiter to queue behind the holder", func() (bool, bool) {
		select {
		case err := <-waited:
			t.Fatalf("the wait answered %v before it queued behind the holder", err)
		default:
		}
		queued := lockWaitQueued(t, holder, pid)
		return queued, queued
	})
}

func closeWithoutCancel(t *testing.T, waiting *pgxpool.Conn, refuse *atomic.Bool, waited <-chan error) {
	t.Helper()
	refuse.Store(true)
	if err := waiting.Conn().PgConn().Conn().Close(); err != nil {
		t.Fatalf("close the waiter's socket: %v", err)
	}
	if err := testwait.Receive(t, "the wait to end with its closed socket", waited); err == nil {
		t.Fatal("the wait answered nil after its socket closed, want its failure")
	}
}

func takeWithin(t *testing.T, database *Store, lock string, bound time.Duration) error {
	t.Helper()
	ctx := context.Background()
	tx := beginLockWaitSide(t, lockWaitConnection(t, database.Pool), "take the free lock")
	if _, err := tx.Exec(ctx, `select pg_catalog.set_config('statement_timeout', '0', true), pg_catalog.set_config('lock_timeout', $1, true)`,
		strconv.FormatInt(bound.Milliseconds(), 10)); err != nil {
		t.Fatalf("bound the later write's wait for the free lock at %s: %v", bound, err)
	}
	_, err := tx.Exec(ctx, lock)
	if err != nil && !ReadSQLState(err).Is(pgerrcode.LockNotAvailable) {
		t.Fatalf("take the free lock: %v", err)
	}
	return err
}

// TestALockWaitWhoseClientIsGoneGivesBackItsLocks: a transaction takes a free lock and then waits
// for a busy one, through each lock wait of the store that lifts the session's default
// statement_timeout: ExecLockWait, LockRows, a write phase's QueueLockWait, a lock of the registry
// that waits (LockDependencyTrees) and ExecSessionLockWait. Its client goes away, and no cancel
// reaches its backend: the test refuses pgx's dial for the cancel and closes the socket itself, as
// where PostgreSQL drops a cancel that lands between two statements of a pipeline, or the cancel is
// lost on the way. A later write of the free lock gets it within clientGoneBound: the lock wait
// checks its client each second, and its backend ends once it sees that the client is gone, which
// gives back its locks. It does not wait until the busy lock is free. The control is the same wait
// sent as a plain statement with no statement_timeout, which nothing lifts: its backend keeps the
// free lock for clientGoneControlSpan after the close, so the close and the refused cancel end
// nothing by themselves. Each session starts with no client check of its own, or this test reads
// nothing.
func TestALockWaitWhoseClientIsGoneGivesBackItsLocks(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	ctx := context.Background()
	if check := clientCheckOf(t, database.Pool, "on the test's pool"); check != "0" {
		t.Fatalf("the test's sessions check their client each %q, want 0, or this test reads nothing", check)
	}
	control := clientCheckLock("gone-control-busy")
	waits := append([]clientCheckWait{{name: "a plain lock statement, the control", hold: execLock(control), wait: func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select pg_catalog.set_config('statement_timeout', '0', true)`); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, control)
		return err
	}}}, clientCheckWaits(t, database, "gone")...)
	for index, row := range waits {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			free := clientCheckLock("gone-free-" + strconv.Itoa(index))
			holder := beginLockWaitSide(t, lockWaitConnection(t, database.Pool), "hold the busy lock")
			if err := row.hold(ctx, holder); err != nil {
				t.Fatalf("hold the busy lock: %v", err)
			}
			pool, refuse := clientGonePool(t, database)
			waiting := lockWaitConnection(t, pool)
			waiter := beginLockWaitSide(t, waiting, "wait for the busy lock")
			if _, err := waiter.Exec(ctx, free); err != nil {
				t.Fatalf("take the free lock: %v", err)
			}
			waited := make(chan error, 1)
			go func() { waited <- row.wait(ctx, waiter) }()
			awaitQueued(t, holder, waiting.Conn().PgConn().PID(), waited)
			closeWithoutCancel(t, waiting, refuse, waited)
			if index == 0 {
				if err := takeWithin(t, database, free, clientGoneControlSpan); err == nil {
					t.Fatalf("a later write took the free lock within %s of the close of a plain lock statement's client, want it kept: the close or its cancel ended the backend, so nothing here is tested", clientGoneControlSpan)
				}
				return
			}
			if err := takeWithin(t, database, free, clientGoneBound); err != nil {
				t.Fatalf("a later write of the free lock waited %s after the waiter's client was gone (%v), want the lock: the backend of %s still holds it while it waits for the busy lock", clientGoneBound, err, row.name)
			}
		})
	}
	t.Run("ExecSessionLockWait", func(t *testing.T) {
		t.Parallel()
		busy, free := clientCheckSessionLock("gone-session-busy"), clientCheckSessionLock("gone-session-free")
		holding := lockWaitConnection(t, database.Pool)
		t.Cleanup(func() { _ = holding.Conn().Close(context.Background()) })
		holder := beginLockWaitSide(t, holding, "hold the busy session lock")
		if _, err := holder.Exec(ctx, busy); err != nil {
			t.Fatalf("hold the busy session lock: %v", err)
		}
		pool, refuse := clientGonePool(t, database)
		waiting := lockWaitConnection(t, pool)
		if _, err := waiting.Exec(ctx, free); err != nil {
			t.Fatalf("take the free session lock: %v", err)
		}
		waited := make(chan error, 1)
		go func() { waited <- ExecSessionLockWait(ctx, waiting.Conn(), busy) }()
		awaitQueued(t, holder, waiting.Conn().PgConn().PID(), waited)
		closeWithoutCancel(t, waiting, refuse, waited)
		if err := takeWithin(t, database, clientCheckLock("gone-session-free"), clientGoneBound); err != nil {
			t.Fatalf("a later write of the free session lock waited %s after the waiter's client was gone (%v), want the lock: the backend of ExecSessionLockWait still holds it while it waits for the busy lock", clientGoneBound, err)
		}
	})
}

// TestALockWaitThatGotItsLockKeepsTheClientCheckOfItsSession: a lock wait checks its client for
// itself alone. Through each lock wait of the store in a transaction, a wait that got its lock
// gives the statements after it the client_connection_check_interval of its session: the server's
// 0, or 100ms that its pool sets. The control reads each interval on the pool first.
func TestALockWaitThatGotItsLockKeepsTheClientCheckOfItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, session := range []string{"0", "100ms"} {
		t.Run("session "+session, func(t *testing.T) {
			t.Parallel()
			database := openTestStore(t)
			config := database.Pool.Config()
			if session != "0" {
				config.ConnConfig.RuntimeParams["client_connection_check_interval"] = session
			}
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatalf("open the pool at a client check of %s: %v", session, err)
			}
			t.Cleanup(opened.Close)
			pool := NewPool(opened)
			if check := clientCheckOf(t, pool, "on the waiters' pool"); check != session {
				t.Fatalf("the waiters' sessions check their client each %q, want %q, or this case reads nothing", check, session)
			}
			for _, row := range clientCheckWaits(t, database, "kept-"+session) {
				holder := beginLockWaitSide(t, lockWaitConnection(t, database.Pool), "hold the busy lock")
				if err := row.hold(ctx, holder); err != nil {
					t.Fatalf("%s: hold the busy lock: %v", row.name, err)
				}
				waiting := lockWaitConnection(t, pool)
				waiter := beginLockWaitSide(t, waiting, "wait for the busy lock")
				waited := make(chan error, 1)
				go func() { waited <- row.wait(ctx, waiter) }()
				awaitQueued(t, holder, waiting.Conn().PgConn().PID(), waited)
				if err := holder.Commit(ctx); err != nil {
					t.Fatalf("%s: let the busy lock go: %v", row.name, err)
				}
				if err := testwait.Receive(t, "the wait to take the freed lock", waited); err != nil {
					t.Fatalf("%s: take the freed lock: %v", row.name, err)
				}
				if check := clientCheckOf(t, waiter, "after the wait"); check != session {
					t.Errorf("%s: the statements after a wait that got its lock check their client each %q, want their session's %q", row.name, check, session)
				}
				if err := waiter.Rollback(ctx); err != nil {
					t.Fatalf("%s: end the waiter's transaction: %v", row.name, err)
				}
			}
		})
	}
}
