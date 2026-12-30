package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestEveryConnectionOfTheDisplayTreeFillsPoolBoundsItsStatements(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store, _ := migratedToOne(t)

	if _, err := store.Pool.TextTrees(); err != nil {
		t.Fatalf("open the display tree fill's pool: %v", err)
	}
	if TextTreeStatementTimeout != time.Minute {
		t.Fatalf("TextTreeStatementTimeout is %s; this test reads Postgres's spelling of a minute", TextTreeStatementTimeout)
	}
	for index := range textTreePoolSize {
		conn, err := store.Pool.textTrees.Acquire(ctx)
		if err != nil {
			t.Fatalf("acquire connection %d of the display tree fill's pool: %v", index, err)
		}
		defer conn.Release()
		var bound string
		if err := conn.QueryRow(ctx, "show statement_timeout").Scan(&bound); err != nil {
			t.Fatalf("show connection %d's statement_timeout: %v", index, err)
		}
		if bound != "1min" {
			t.Errorf("connection %d of the display tree fill's pool reads statement_timeout = %q, want 1min", index, bound)
		}
	}

	var shared string
	if err := store.Pool.QueryRow(ctx, "show statement_timeout").Scan(&shared); err != nil {
		t.Fatalf("show the shared pool's statement_timeout: %v", err)
	}
	if shared != "0" {
		t.Errorf("with the fill's pool open the shared pool reads statement_timeout = %q, want the database's default 0", shared)
	}
	fresh, err := pgx.ConnectConfig(ctx, store.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatalf("open a connection from the shared pool's configuration: %v", err)
	}
	defer fresh.Close(context.Background())
	if err := fresh.QueryRow(ctx, "show statement_timeout").Scan(&shared); err != nil {
		t.Fatalf("show the statement_timeout of a connection opened from the shared pool's configuration: %v", err)
	}
	if shared != "0" {
		t.Errorf("with the fill's pool open a connection opened from the shared pool's configuration reads statement_timeout = %q, want the database's default 0", shared)
	}
}
