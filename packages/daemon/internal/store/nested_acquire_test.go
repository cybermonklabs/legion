package store

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

const refusalBound = 10 * time.Second

const refusalLine = "second pooled connection requested while one is held"

// A caller holding one connection of the pool is refused a second, by name and at once, whichever
// of the pool's two holders holds it: a transaction, asked for a second one straight on the pool
// (BeginTx), and an open cursor, asked for a query while the caller's loop over its rows has not
// ended. Each refusal is logged with the stack of the site that asked. The hold ends where the
// connection is given back — a transaction that commits, a cursor that Next drained or Close
// closed — and the same caller's next call is served. A caller that holds no connection of the
// pool is served: the guard refuses a second connection, never a first.
//
// One connection in the pool, so a connection the caller holds is the only one there is: a
// request the guard did not refuse would have nothing to be served with and would wait, and so
// would the call after a hold whose connection the pool never got back.
func TestASecondPooledConnectionUnderAHeldOneIsRefused(t *testing.T) {
	t.Parallel()
	store := storeWith(t, map[string]string{"pool_max_conns": "1"})
	pool := store.Pool()
	logged := captureLog(t, pool)

	served(t, pool, poolguard.WithTransactionTracking(context.Background()), "a caller holding no connection")

	ctx := poolguard.WithTransactionTracking(context.Background())

	var inner error
	var took time.Duration
	outer := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select 1"); err != nil {
			return err
		}
		asking, cancel := context.WithTimeout(ctx, refusalBound)
		defer cancel()
		started := time.Now()
		_, inner = pool.BeginTx(asking, pgx.TxOptions{})
		took = time.Since(started)
		return inner
	})
	if !errors.Is(inner, poolguard.ErrNestedAcquire) {
		t.Fatalf("the transaction asked for inside the held one = %v after %s, want %v", inner, took.Truncate(time.Millisecond), poolguard.ErrNestedAcquire)
	}
	if !errors.Is(outer, poolguard.ErrNestedAcquire) {
		t.Fatalf("the holding transaction ended with %v, want the refusal its body returned", outer)
	}
	refusalsLogged(t, logged, 1)

	if err := Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "select 1")
		return err
	}); err != nil {
		t.Fatalf("the transaction that commits: %v", err)
	}
	served(t, pool, ctx, "the caller whose transaction committed")

	rows, err := pool.Query(ctx, "select generate_series(1, 2)")
	if err != nil {
		t.Fatalf("open the caller's cursor: %v", err)
	}
	asking, cancel := context.WithTimeout(ctx, refusalBound)
	started := time.Now()
	second, err := pool.Query(asking, "select 1")
	took = time.Since(started)
	cancel()
	if second != nil {
		second.Close()
	}
	if !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("the query asked for under the caller's open cursor = %v after %s, want %v", err, took.Truncate(time.Millisecond), poolguard.ErrNestedAcquire)
	}
	refusalsLogged(t, logged, 2)

	for rows.Next() {
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("drain the caller's cursor: %v", err)
	}
	served(t, pool, ctx, "the caller whose cursor was drained")
	rows.Close()

	rows, err = pool.Query(ctx, "select generate_series(1, 2)")
	if err != nil {
		t.Fatalf("open the cursor to close: %v", err)
	}
	if !rows.Next() {
		t.Fatalf("the cursor to close has no first row: %v", rows.Err())
	}
	rows.Close()
	served(t, pool, ctx, "the caller whose cursor was closed")

	served(t, pool, poolguard.WithTransactionTracking(context.Background()), "a caller holding no connection")
	refusalsLogged(t, logged, 2)
}

func served(t *testing.T, pool *Pool, caller context.Context, who string) {
	t.Helper()
	asking, cancel := context.WithTimeout(caller, refusalBound)
	defer cancel()
	var one int
	if err := pool.QueryRow(asking, "select 1").Scan(&one); err != nil || one != 1 {
		t.Fatalf("the read asked for by %s answered %d, %v; want it served", who, one, err)
	}
}

func refusalsLogged(t *testing.T, logged *testlog.Buffer, want int) {
	t.Helper()
	lines := refusals(logged.String())
	if len(lines) != want {
		t.Fatalf("the log holds %d refusals, want %d:\n%s", len(lines), want, logged.String())
	}
	for _, line := range lines {
		if !strings.Contains(line, t.Name()) {
			t.Fatalf("a refusal's line names no site this test can be found by:\n%s", line)
		}
	}
}

func refusals(log string) []string {
	var found []string
	for _, line := range strings.Split(log, "\n") {
		if strings.Contains(line, refusalLine) {
			found = append(found, line)
		}
	}
	return found
}
