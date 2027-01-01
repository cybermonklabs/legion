//go:build testhooks

package apitest

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

const HeldTreeStoreQuiet = 500 * time.Millisecond

const HeldTreeStorePool = 64

func LockedTable(t *testing.T, database *store.Store, table string) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(t.Context(), "lock table "+table+" in share mode"); err != nil {
		t.Fatalf("lock %s against writes: %v", table, err)
	}
	return holder
}

func ReleaseLock(t *testing.T, holder pgx.Tx) {
	t.Helper()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
}
