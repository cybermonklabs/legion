package api

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func requireClosedToRequest(t *testing.T, ctx context.Context, tx pgx.Tx, table string) {
	t.Helper()
	probe, _ := storetest.WithOwnRequestStatements(ctx)
	err := pgx.BeginFunc(probe, tx, func(tx pgx.Tx) error {
		_, err := tx.Exec(probe, "select from "+pgx.Identifier{"public", table}.Sanitize())
		return err
	})
	if !store.ReadSQLState(err).Is("42501") {
		t.Fatalf("a request's read of %s returned %v, want it refused with SQLSTATE 42501", table, err)
	}
}
