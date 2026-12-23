package pg

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A dialled hold counts in hold and outside the pool; a pooled session counts in the class its
// caller names (boot, outbox) and inside the pool, and its migration form resets the session before
// the connection goes back; a session-store connection counts in sessions and outside the pool.
//
// Control: dial the hold through the pool's hand-out, so it counts among the pool's connections:
// the hold's row reads one acquired connection, and the test fails.
func TestEachSessionFormCountsInTheClassItDeclares(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := poolguard.WithTransactionTracking(context.Background())
	config := pool.Config().ConnConfig

	hold, err := Dial(ctx, config, ClassHold, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Close(context.Background()) }()
	wantOnlyClass(t, pool, ClassHold, 1)
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("the dialled hold took %d of the pool's connections, want none", acquired)
	}
	if err := hold.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnlyClass(t, pool, ClassHold, 0)

	for _, class := range []Class{ClassOutbox, ClassBoot} {
		session, err := pool.Session(InClass(ctx, class))
		if err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, class, 1)
		if acquired := pool.Stat().AcquiredConns(); acquired != 1 {
			t.Fatalf("the pooled session in %s took %d of the pool's connections, want one", class, acquired)
		}
		if class == ClassBoot {
			if err := session.Migrate(ctx, func(ctx context.Context, tx *MigrationTx) error {
				_, err := tx.Exec(ctx, "set statement_timeout = '77s'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		session.Release(ctx)
		wantOnlyClass(t, pool, class, 0)
	}
	// The pool holds one connection, so this read runs on the one the migration ran on, unless the
	// reset failed and closed it, which the count of new connections shows.
	opened := pool.Stat().NewConnsCount()
	var timeout string
	if err := pool.QueryRowText(ctx, "show statement_timeout").Scan(&timeout); err != nil || timeout != "0" {
		t.Fatalf("statement_timeout after the migration's session went back = %q, %v; want the default, 0", timeout, err)
	}
	if again := pool.Stat().NewConnsCount(); again != opened {
		t.Fatalf("the read after the migration opened %d new connections, want it on the migration's own", again-opened)
	}

	sessions, err := DialSessionStore(ctx, config, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sessions.Close(context.Background()) }()
	wantOnlyClass(t, pool, ClassSessions, 1)
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("the session-store connection took %d of the pool's connections, want none", acquired)
	}
	if err := sessions.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnlyClass(t, pool, ClassSessions, 0)
}

// A session-store connection the server ended counts out once pgx closes it, and its replacement
// (Reopen) counts in again, with a wait of its own; a live connection is not opened again.
func TestASessionStoreReopenCountsTheReplacementAndItsWait(t *testing.T) {
	t.Parallel()
	t.Run("after observing closure", func(t *testing.T) {
		checkSessionStoreReopen(t, true)
	})
	t.Run("reopen accounts for closure itself", func(t *testing.T) {
		checkSessionStoreReopen(t, false)
	})
}

func checkSessionStoreReopen(t *testing.T, observeClosed bool) {
	t.Helper()
	pool := classPool(t, 1)
	ctx := context.Background()
	conn, err := DialSessionStore(ctx, pool.Config().ConnConfig, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close(ctx) }()
	if got := conn.Config().DefaultQueryExecMode; got != pgx.QueryExecModeDescribeExec {
		t.Fatalf("the session-store connection's exec mode = %v, want describe-exec", got)
	}
	if err := conn.Reopen(ctx); err == nil {
		t.Fatal("Reopen replaced a live connection")
	}
	wantOnlyClass(t, pool, ClassSessions, 1)
	ended := conn.PID()
	var terminated bool
	if err := pool.QueryRowText(ctx, "select pg_terminate_backend($1)", ended).Scan(&terminated); err != nil || !terminated {
		t.Fatalf("terminate backend %d = %t, %v", ended, terminated, err)
	}
	if tx, err := conn.BeginTx(ctx, pgx.TxOptions{}); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatal("a transaction opened on the ended connection")
	}
	if observeClosed {
		if !conn.IsClosed() {
			t.Fatal("pgx did not close the connection the server ended")
		}
		wantOnlyClass(t, pool, ClassSessions, 0)
	}
	if err := conn.Reopen(ctx); err != nil {
		t.Fatal(err)
	}
	if conn.PID() == ended {
		t.Fatal("the replacement runs on the ended backend")
	}
	wantOnlyClass(t, pool, ClassSessions, 1)
	if got := pool.ClassCounts()[ClassSessions].Wait.Count; got != 2 {
		t.Fatalf("session-store waits = %d, want one for each dial", got)
	}
}

// Migrate runs in the boot class whatever class its caller names, the read of the recorded
// versions included.
func TestTheMigratorCountsInTheBootClass(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	if n, err := pool.Migrate(Track(context.Background(), ClassAPI), nil); err != nil || n != 0 {
		t.Fatalf("Migrate of no migrations = %d, %v; want 0, nil", n, err)
	}
	counts := pool.ClassCounts()
	if counts[ClassBoot].Wait.Count != 1 || counts[ClassAPI].Wait.Count != 0 {
		t.Fatalf("Migrate's waits: boot %d, api %d; want 1, 0", counts[ClassBoot].Wait.Count, counts[ClassAPI].Wait.Count)
	}
}

// A read of the recorded versions that fails names that read once: its own error already says
// which step failed ("read schema_version", or "look for schema_version"), so Migrate adds no
// second prefix to it, as store.ReadOnly did on main.
//
// Control: wrap every error of the read again in Migrate: the message reads "read schema_version:
// read schema_version: ...", and the test fails.
func TestAFailedReadOfTheRecordedVersionsIsNamedOnce(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := context.Background()
	if _, err := pool.ExecText(ctx, "create table schema_version (version text); insert into schema_version values ('not a version')"); err != nil {
		t.Fatal(err)
	}
	_, err := pool.Migrate(ctx, nil)
	if err == nil || strings.Count(err.Error(), "schema_version:") != 1 || !strings.Contains(err.Error(), "22P02") {
		t.Fatalf("Migrate over a version that is no number = %v; want one read schema_version prefix on SQLSTATE 22P02", err)
	}
}

// Release frees each session lock the session still holds before its connection goes back, so
// another session takes it at once.
func TestASessionsReleaseFreesTheLockItHolds(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 2)
	ctx := context.Background()
	first, err := pool.Session(Worker(ctx, ClassOutbox))
	if err != nil {
		t.Fatal(err)
	}
	if taken, err := first.TryLock(ctx, KeyMergeRead); err != nil || !taken {
		t.Fatalf("the first session's take = %t, %v; want the lock", taken, err)
	}
	second, err := pool.Session(Worker(ctx, ClassOutbox))
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close(ctx)
	if taken, err := second.TryLock(ctx, KeyMergeRead); err != nil || taken {
		t.Fatalf("the second session's take while the first holds it = %t, %v; want refused", taken, err)
	}
	first.Release(ctx)
	if taken, err := second.TryLock(ctx, KeyMergeRead); err != nil || !taken {
		t.Fatalf("the second session's take after the first's Release = %t, %v; want the lock", taken, err)
	}
}

// A session counts its connection out of its class, and clears its caller's mark, when it ends,
// whichever way: a Release whose end fails (here a session lock freed behind the session's back)
// closes the connection rather than pooling it, so the next pooled read runs on a new backend; and
// a Close counts out and clears the mark, so the caller's next pooled read is not refused.
//
// Controls: give the connection back to the pool where the end failed (Session.release returns it
// in place of s.close): the next read runs on the same backend, and the first part fails. Drop the
// handout's release from Session.Close: outbox stays at one connection in use and the caller's next
// read is refused as a nested acquire, and the second part fails.
func TestASessionThatClosesOrFailsItsEndCountsOutAndIsNotPooled(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := Track(context.Background(), ClassOutbox)

	session, err := pool.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if taken, err := session.TryLock(ctx, KeyMergeRead); err != nil || !taken {
		t.Fatalf("the session's take = %t, %v; want the lock", taken, err)
	}
	if freed, err := Unlock(ctx, session.conn, KeyMergeRead); err != nil || !freed {
		t.Fatalf("free the session's lock behind it = %t, %v; want it freed", freed, err)
	}
	pid := session.conn.Conn().PgConn().PID()
	opened := pool.Stat().NewConnsCount()
	session.Release(ctx)
	wantOnlyClass(t, pool, ClassOutbox, 0)
	var next uint32
	if err := pool.QueryRowText(ctx, "select pg_backend_pid()").Scan(&next); err != nil {
		t.Fatalf("the caller's next pooled read after the failed end = %v, want it served", err)
	}
	if next == pid || pool.Stat().NewConnsCount() != opened+1 {
		t.Fatalf("the next pooled read ran on backend %d (the session's was %d) after %d new connections; "+
			"want a new backend: a connection whose end failed is closed, not pooled", next, pid, pool.Stat().NewConnsCount()-opened)
	}

	closing, err := pool.Session(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wantOnlyClass(t, pool, ClassOutbox, 1)
	closing.Close(ctx)
	wantOnlyClass(t, pool, ClassOutbox, 0)
	if err := pool.QueryRowText(ctx, "select 1").Scan(new(int)); err != nil {
		t.Fatalf("the caller's next pooled read after Close = %v, want it served: Close clears the caller's mark", err)
	}
}

// A session that Release or Close ended opens no transaction on the connection it gave back: its
// Transact refuses with ErrSessionEnded and sends nothing, so a caller that asks after the end
// gets an error, never a panic on the connection pgxpool took back, and never a transaction on
// another connection that would not hold the session's lock.
//
// Control: drop the ended check from sessionBegin: the begin reads the connection pgxpool took
// back, and the test binary panics.
func TestAnEndedSessionOpensNoTransaction(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := context.Background()
	for name, end := range map[string]func(*Session){
		"Release": func(s *Session) { s.Release(ctx) },
		"Close":   func(s *Session) { s.Close(ctx) },
	} {
		session, err := pool.Session(Worker(ctx, ClassOutbox))
		if err != nil {
			t.Fatal(err)
		}
		end(session)
		ran := false
		err = session.Transact(ctx, func(context.Context, pgx.Tx) error { ran = true; return nil })
		if !errors.Is(err, ErrSessionEnded) || ran {
			t.Errorf("Transact after %s = %v, body ran %t; want ErrSessionEnded and no body", name, err, ran)
		}
	}
}

// A session's transaction whose commit reply is lost, and whose outcome the first read cannot
// tell, leaves a watcher that reads the outcome after Transact returns, so after its caller has
// ended the session. Every read of the outcome takes a connection of the pool's and never the
// session's: the watcher reads after Release, or after Close, learns that the transaction
// committed, and runs its hook once.
//
// Control: let sessionBegin read the session's connection on each begin: the watcher's begin reads
// the connection pgxpool took back, and the test binary panics.
func TestASessionsLostCommitIsWatchedOnThePoolAfterItEnds(t *testing.T) {
	t.Parallel()
	for name, end := range map[string]func(*Session){
		"Release": func(s *Session) { s.Release(context.Background()) },
		"Close":   func(s *Session) { s.Close(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newCommitRig(t)
			ctx := poolguard.WithTransactionTracking(context.Background())
			session, err := rig.pool.Session(ctx)
			if err != nil {
				t.Fatal(err)
			}
			// The commit lands, its reply is cut, and the proxy then refuses every new connection,
			// so the first read of the outcome cannot connect.
			fired := rig.fault.Cut(commitMatch, testdb.CutAfterCommitRefusing)
			err = session.Transact(ctx, rig.write)
			testdb.Met(t, fired)
			if !errors.Is(err, ErrCommitOutcomeUnknown) {
				t.Fatalf("the session's Transact = %v, want ErrCommitOutcomeUnknown: its first outcome read could not connect", err)
			}
			rig.wantHooks(t, 0)
			end(session)
			rig.fault.Refuse(false)
			testwait.WithinPolling(t, 10*time.Second, testwait.Poll, "the watcher to run the hook of the transaction that committed", func() bool {
				return rig.hooks.Load() == 1
			})
			rig.wantHooks(t, 1)
		})
	}
}
