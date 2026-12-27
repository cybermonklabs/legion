package main

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// The seed's sessions run with no statement bound where the server's role carries a default
// (migration 20261224031500_role_statement_timeout): a session of its pool and a dedicated
// connection read 0, where a store the server opens on the same database reads the default.
func TestTheSeedsSessionsRunWithNoStatementTimeoutUnderTheRolesDefault(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	var name string
	if err := database.Pool.QueryRow(ctx, `select current_database()`).Scan(&name); err != nil {
		t.Fatalf("read the test's database: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, testdb.WithRoleStatementTimeout(name, 200*time.Millisecond)); err != nil {
		t.Fatalf("give the role a default statement_timeout: %v", err)
	}
	url := database.Pool.Config().ConnString()
	server, err := store.Open(ctx, url)
	if err != nil {
		t.Fatalf("open the server's store: %v", err)
	}
	t.Cleanup(server.Pool.Close)
	seed, err := openSeedStore(ctx, url)
	if err != nil {
		t.Fatalf("open the seed's store: %v", err)
	}
	t.Cleanup(seed.Pool.Close)

	if got := statementTimeout(t, server.Pool.QueryRow(ctx, `show statement_timeout`)); got != "200ms" {
		t.Fatalf("the server's session reads statement_timeout %s, want the role's 200ms", got)
	}
	if got := statementTimeout(t, seed.Pool.QueryRow(ctx, `show statement_timeout`)); got != "0" {
		t.Errorf("the seed's pool session reads statement_timeout %s, want 0", got)
	}
	dedicated, err := seed.Pool.Dedicated(ctx, "dispatch-seed-test")
	if err != nil {
		t.Fatalf("open the seed's dedicated connection: %v", err)
	}
	t.Cleanup(func() { _ = dedicated.Close(context.Background()) })
	if got := statementTimeout(t, dedicated.QueryRow(ctx, `show statement_timeout`)); got != "0" {
		t.Errorf("the seed's dedicated connection reads statement_timeout %s, want 0", got)
	}
}

func statementTimeout(t *testing.T, row pgx.Row) string {
	t.Helper()
	var value string
	if err := row.Scan(&value); err != nil {
		t.Fatalf("read statement_timeout: %v", err)
	}
	return value
}
