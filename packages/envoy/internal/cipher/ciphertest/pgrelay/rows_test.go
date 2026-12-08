package pgrelay

import (
	"context"
	"errors"
	"net/url"
	"os"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSuppressingOneRowsAnswerKeepsTheBackendUsable(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("BROKER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required for the actual PostgreSQL protocol proof")
	}
	dsn := testdb.DatabaseOn(t, raw, "", "broker_relay_rows")
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay := Start(t, server.Host)
	through, err := relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	pid := conn.PgConn().PID()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := relay.ArmAfterCommits(pid, NextDataRows, 1)
	if err != nil {
		t.Fatal(err)
	}
	var value int
	if err := tx.QueryRow(ctx, "select 1").Scan(&value); err != nil || value != 1 {
		t.Fatalf("pre-commit row=%d,%v", value, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("fault dropped the commit, not its later row: %v", err)
	}
	if err := conn.QueryRow(ctx, "select 2").Scan(&value); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("suppressed QueryRow error=%v, want pgx.ErrNoRows", err)
	}
	if got := testwait.Receive(t, "the relay's one-response DataRow suppression", cut); got.PID != pid || got.Kind != NextDataRows || got.Dropped == 0 {
		t.Fatalf("suppression=%+v", got)
	}
	if conn.IsClosed() {
		t.Fatal("pgx or the relay closed the backend; disposal control would be masked")
	}
	var after uint32
	if err := conn.QueryRow(ctx, "select pg_backend_pid()").Scan(&after); err != nil || after != pid {
		t.Fatalf("backend after suppression=%d,%v; want original usable PID %d", after, err, pid)
	}
	if err := conn.QueryRow(ctx, "select 3").Scan(&value); err != nil || value != 3 {
		t.Fatalf("one-shot fault affected a later row=%d,%v", value, err)
	}
}
