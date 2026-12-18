package pg

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
)

// A dialled hold counts in hold and outside the pool; a pooled session counts in the class its
// caller names (boot, outbox) and inside the pool, and its migration form resets the session before
// the connection goes back; a session-store connection counts in sessions and outside the pool.
// Each form's wait lands in its class's histogram.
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
	for _, class := range []Class{ClassBoot, ClassOutbox, ClassHold, ClassSessions} {
		if count := pool.ClassCounts()[class].Wait.Count; count == 0 {
			t.Errorf("class %s took a connection but recorded no wait", class)
		}
	}
}

// A session-store connection the server ended counts out once pgx closes it, and its replacement
// (Reopen) counts in again, with a wait of its own; a live connection is not opened again.
func TestASessionStoreReopenCountsTheReplacementAndItsWait(t *testing.T) {
	t.Parallel()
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
	if !conn.IsClosed() {
		t.Fatal("pgx did not close the connection the server ended")
	}
	wantOnlyClass(t, pool, ClassSessions, 0)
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
