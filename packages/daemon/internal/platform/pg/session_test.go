package pg

import (
	"context"
	"testing"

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
