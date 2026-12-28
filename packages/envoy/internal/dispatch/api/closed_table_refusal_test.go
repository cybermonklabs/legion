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

func requireSettingsClosedToRequest(t *testing.T, ctx context.Context, q interface {
	Begin(context.Context) (pgx.Tx, error)
}) {
	t.Helper()
	tx, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("role beside the settings = %q (%v), want %s", role, err, store.RequestRole)
	}
	requireClosedToRequest(t, ctx, tx, "delivery_settings")
}
