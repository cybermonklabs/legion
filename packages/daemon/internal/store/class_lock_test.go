package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

func TestAStoreTransactionThatTakesTheFactLockCountsAsFacts(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	ctx := pg.Track(context.Background(), pg.ClassAPI)
	called := false
	_, err := store.OpenOperatorTreeLifecycle(ctx, "legion", "LEGION-CLASS-1", func(context.Context, pgx.Tx) error {
		called = true
		counts := store.PG().ClassCounts()
		if counts[pg.ClassFacts].InUse != 1 || counts[pg.ClassAPI].InUse != 0 {
			t.Errorf("while the lifecycle holds the fact lock: facts=%d api=%d, want 1 and 0", counts[pg.ClassFacts].InUse, counts[pg.ClassAPI].InUse)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !called {
		t.Fatal("the open did not invoke its creation callback")
	}
	counts := store.PG().ClassCounts()
	if counts[pg.ClassFacts].InUse != 0 || counts[pg.ClassAPI].InUse != 0 {
		t.Fatalf("after the transaction: facts=%d api=%d, want zero", counts[pg.ClassFacts].InUse, counts[pg.ClassAPI].InUse)
	}
}
