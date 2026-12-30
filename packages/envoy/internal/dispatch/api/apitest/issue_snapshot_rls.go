//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func SnapshotRequestStore(t *testing.T, database *store.Store) *store.Store {
	t.Helper()
	pool, err := store.OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("open request pool: %v", err)
	}
	return database.RequestStore(pool)
}

func SnapshotIssueKeys(t *testing.T, ctx context.Context, tx pgx.Tx, keys ...string) []string {
	t.Helper()
	rows, err := tx.Query(ctx, `select key from issues where key=any($1) order by key`, keys)
	if err != nil {
		t.Fatal(err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return read
}
