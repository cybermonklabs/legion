package pg

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/commitfixture"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

func newRowPool(t *testing.T) *Pool {
	t.Helper()
	ctx := context.Background()
	config, err := pgxpool.ParseConfig(testdb.Database(t, "legion_pg_row"))
	if err != nil {
		t.Fatal(err)
	}
	config.MaxConns = 1
	raw, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	pool := Wrap(raw)
	commitfixture.CloseAtEnd(t, pool.Close)
	return pool
}

func TestQueryRowRefusesDriverBytesAndReturnsItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newRowPool(t)
	var data pgtype.DriverBytes
	if err := pool.QueryRowText(ctx, "select 'value'::text").Scan(&data); err == nil || !strings.Contains(err.Error(), "cannot scan into *pgtype.DriverBytes from QueryRow") {
		t.Fatalf("QueryRow Scan into DriverBytes = %v, want the driver's refusal", err)
	}
	var value int
	retryCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := pool.QueryRowText(retryCtx, "select 1").Scan(&value); err != nil || value != 1 {
		t.Fatalf("query after refusal = %d, %v; want 1 and nil", value, err)
	}
}

func TestQueryRowReportsAnErrorDiscoveredOnClose(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := newRowPool(t)
	const query = `select case when n = 1 then 1 else 1 / (n - 2) end from generate_series(1, 2) n`
	rows, err := pool.QueryText(ctx, query)
	if err != nil {
		t.Fatal(err)
	}
	if !rows.Next() {
		t.Fatalf("control received no first row: %v", rows.Err())
	}
	var first int
	if err := rows.Scan(&first); err != nil || first != 1 {
		t.Fatalf("control first row = %d, %v; want 1 and nil", first, err)
	}
	rows.Close()
	var serverError *pgconn.PgError
	if err := rows.Err(); !errors.As(err, &serverError) || serverError.Code != "22012" {
		t.Fatalf("control close = %v; want division by zero", err)
	}
	err = pool.QueryRowText(ctx, query).Scan(&first)
	if !errors.As(err, &serverError) || serverError.Code != "22012" {
		t.Fatalf("QueryRow Scan = %v; want the error discovered on close", err)
	}
}
