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

type transactionBeginner interface {
	Begin(context.Context) (pgx.Tx, error)
}

func requireSettingsClosedToRequest(t *testing.T, ctx context.Context, q transactionBeginner) {
	t.Helper()
	requireTablesClosedToRequest(t, ctx, q, "delivery_settings")
}

func requireTablesClosedToRequest(t *testing.T, ctx context.Context, q transactionBeginner, tables ...string) {
	t.Helper()
	tx, err := q.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	var role string
	if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("role beside %v = %q (%v), want %s", tables, role, err, store.RequestRole)
	}
	for _, table := range tables {
		requireClosedToRequest(t, ctx, tx, table)
	}
}
