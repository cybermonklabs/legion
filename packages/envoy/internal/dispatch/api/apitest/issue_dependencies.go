//go:build testhooks

package apitest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func RequireOwnerLockOrder(t *testing.T, database *store.Store, keys ...string) {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select key from unnest($1::text[]) as key order by hashtext('issue:' || key)
	`, keys)
	if err != nil {
		t.Fatalf("order the issues by owner lock: %v", err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("order the issues by owner lock: %v", err)
	}
	if !slices.Equal(ordered, keys) {
		t.Fatalf("the scenario wants issues %v in owner lock order, but store.LockOwners takes them as %v", keys, ordered)
	}
}
