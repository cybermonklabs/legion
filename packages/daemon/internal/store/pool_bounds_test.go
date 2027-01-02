package store

import (
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
)

const (
	idleBoundParam = "idle_in_transaction_session_timeout"
	idleBound      = 30 * time.Second
)

func storeWith(t *testing.T, query map[string]string) *Store {
	t.Helper()
	dsn, err := url.Parse(testdb.Database(t, "legion_store_bounds_test"))
	if err != nil {
		t.Fatal("the test database's DSN does not parse")
	}
	values := dsn.Query()
	for key, value := range query {
		values.Set(key, value)
	}
	dsn.RawQuery = values.Encode()
	store, err := Open(context.Background(), dsn.String())
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(store.Close)
	return store
}

func requireSetting(t *testing.T, store *Store, setting string, want time.Duration) {
	t.Helper()
	var reported string
	var same bool
	err := store.Pool().QueryRow(context.Background(),
		"select current_setting($1::text), current_setting($1::text)::interval = $2::text::interval",
		setting, want.String(),
	).Scan(&reported, &same)
	if err != nil {
		t.Fatalf("read %s on a pooled connection: %v", setting, err)
	}
	if !same {
		t.Fatalf("the pool's connection reports %s = %s, want %s", setting, reported, want)
	}
}

func TestThePooledConnectionCarriesTheIdleBound(t *testing.T) {
	t.Parallel()
	requireSetting(t, emptyStore(t), idleBoundParam, idleBound)
}

func TestADsnThatNamesTheIdleBoundKeepsItsValue(t *testing.T) {
	t.Parallel()
	const named = 5 * time.Second
	store := storeWith(t, map[string]string{idleBoundParam: "5s"})
	requireSetting(t, store, idleBoundParam, named)
}

func TestTheIdleBoundEndsAStalledTransactionAndFreesTheConnection(t *testing.T) {
	t.Parallel()
	store := storeWith(t, map[string]string{idleBoundParam: "1s", "pool_max_conns": "1"})
	ctx := context.Background()
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the transaction that stalls: %v", err)
	}
	if _, err := tx.Exec(ctx, "select 1"); err != nil {
		t.Fatalf("the first statement of the stalling transaction: %v", err)
	}

	time.Sleep(3 * time.Second)

	_, err = tx.Exec(ctx, "select 1")
	var ended *pgconn.PgError
	if !errors.As(err, &ended) || ended.Code != "25P03" {
		t.Fatalf("the statement after the stall = %v, want the server to have ended the connection (SQLSTATE 25P03)", err)
	}

	_ = tx.Rollback(ctx)
	var served int
	if err := store.Pool().QueryRow(ctx, "select 1").Scan(&served); err != nil {
		t.Fatalf("the read after the stalled transaction lost its connection: %v", err)
	}
	if served != 1 {
		t.Fatalf("the read after the stalled transaction answered %d, want 1", served)
	}
}

func TestALongStatementSurvivesTheIdleBound(t *testing.T) {
	t.Parallel()
	store := storeWith(t, map[string]string{idleBoundParam: "1s"})
	ctx := context.Background()
	tx, err := store.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the transaction with the long statement: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "select pg_sleep(3)"); err != nil {
		t.Fatalf("the statement longer than the idle bound = %v, want it to run to its end", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the transaction whose statement outran the idle bound: %v", err)
	}
}
