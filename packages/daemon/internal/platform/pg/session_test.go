package pg

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
)

func TestEachSessionFormCountsInTheClassItDeclares(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := poolguard.WithTransactionTracking(context.Background())
	config := pool.Config().ConnConfig

	hold, err := Dial(ctx, config, ClassHold, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer hold.Close(context.Background())
	wantOnlyClass(t, pool, ClassHold, 1)
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("dialled hold took %d pooled connections, want none", acquired)
	}
	if err := hold.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnlyClass(t, pool, ClassHold, 0)

	for _, class := range []Class{ClassBoot, ClassOutbox} {
		session, err := pool.Session(InClass(ctx, class))
		if err != nil {
			t.Fatal(err)
		}
		wantOnlyClass(t, pool, class, 1)
		if acquired := pool.Stat().AcquiredConns(); acquired != 1 {
			t.Fatalf("pooled session took %d connections, want one", acquired)
		}
		if class == ClassBoot {
			if err := session.Migrate(ctx, func(ctx context.Context, tx *MigrationTx) error {
				_, err := tx.Exec(ctx, "set statement_timeout = '1ms'")
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		session.Release(ctx)
		wantOnlyClass(t, pool, class, 0)
	}
	var timeout string
	if err := pool.QueryRowText(ctx, "show statement_timeout").Scan(&timeout); err != nil || timeout != "0" {
		t.Fatalf("statement timeout after migration release = %q, %v; want reset to 0", timeout, err)
	}

	sessions, err := DialSessionStore(ctx, config, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Close(context.Background())
	wantOnlyClass(t, pool, ClassSessions, 1)
	if acquired := pool.Stat().AcquiredConns(); acquired != 0 {
		t.Fatalf("session store took %d pooled connections, want none", acquired)
	}
	if err := sessions.Close(ctx); err != nil {
		t.Fatal(err)
	}
	wantOnlyClass(t, pool, ClassSessions, 0)
	for _, class := range []Class{ClassBoot, ClassOutbox, ClassHold, ClassSessions} {
		if count := pool.ClassCounts()[class].Wait.Count; count == 0 {
			t.Errorf("class %s acquired a session but recorded no wait", class)
		}
	}
}

func TestSessionStoreReopenCountsTheReplacementAndItsWait(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	ctx := context.Background()
	conn, err := DialSessionStore(ctx, pool.Config().ConnConfig, pool.Counts())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if got := conn.Config().DefaultQueryExecMode; got != pgx.QueryExecModeDescribeExec {
		t.Fatalf("session-store mode = %v, want describe-exec", got)
	}
	if err := conn.Reopen(ctx); err == nil {
		t.Fatal("reopening a live session replaced it without closing it")
	}
	wantOnlyClass(t, pool, ClassSessions, 1)
	oldPID := conn.PID()
	var ended bool
	if err := pool.QueryRowText(ctx, "select pg_terminate_backend($1)", oldPID).Scan(&ended); err != nil || !ended {
		t.Fatalf("terminate backend %d = %v, %v", oldPID, ended, err)
	}
	if tx, err := conn.BeginTx(ctx, pgx.TxOptions{}); err == nil {
		_ = tx.Rollback(ctx)
		t.Fatal("a transaction opened on the terminated connection")
	}
	if !conn.IsClosed() {
		t.Fatal("the terminated session connection is still open")
	}
	wantOnlyClass(t, pool, ClassSessions, 0)
	if err := conn.Reopen(ctx); err != nil {
		t.Fatal(err)
	}
	if conn.PID() == oldPID {
		t.Fatal("the replacement has the old backend PID")
	}
	wantOnlyClass(t, pool, ClassSessions, 1)
	if got := pool.ClassCounts()[ClassSessions].Wait.Count; got != 2 {
		t.Fatalf("session-store wait observations = %d, want one per dial", got)
	}
}

func TestMigratorUsesTheBootClassWithoutAClassOnTheCaller(t *testing.T) {
	t.Parallel()
	pool := classPool(t, 1)
	if n, err := pool.Migrate(context.Background(), nil); err != nil || n != 0 {
		t.Fatalf("empty migration set = %d, %v; want 0, nil", n, err)
	}
	counts := pool.ClassCounts()
	if counts[ClassBoot].Wait.Count != 1 || counts[ClassUnmarked].Wait.Count != 0 {
		t.Fatalf("migration waits: boot=%d, unmarked=%d; want 1, 0",
			counts[ClassBoot].Wait.Count, counts[ClassUnmarked].Wait.Count)
	}
}
