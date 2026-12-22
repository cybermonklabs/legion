package pg

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
)

// roundTrips records each round trip a pool's connections make: a query (Exec, Query, QueryRow,
// COMMIT) as its text, and a batch as its texts joined with " ; " under "batch: ".
type roundTrips struct {
	mu    sync.Mutex
	trips []string
}

func (r *roundTrips) add(trip string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trips = append(r.trips, trip)
}

func (r *roundTrips) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	trips := r.trips
	r.trips = nil
	return trips
}

func (r *roundTrips) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.add(data.SQL)
	return ctx
}

func (r *roundTrips) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (r *roundTrips) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var texts []string
	for _, query := range data.Batch.QueuedQueries {
		texts = append(texts, query.SQL)
	}
	r.add("batch: " + strings.Join(texts, " ; "))
	return ctx
}

func (r *roundTrips) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (r *roundTrips) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestAWriteTransactionSpendsTwoRoundTripsBeyondItsBody(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_round_trips")
	trips := &roundTrips{}
	pool, err := Open(ctx, dsn, WithTracer(trips), WithGate(Gate{Project: "LEGION"}))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	var xid string
	write := func(ctx context.Context, tx Tx) error {
		xid = tx.Xid()
		_, err := tx.Exec(ctx, Write("insert into statement_probe values (1)"))
		return err
	}
	// The first run prepares the body's statement; the second sends what every later run sends.
	for run := range 2 {
		trips.take()
		if err := pool.Write(ctx, write); err != nil {
			t.Fatalf("run %d: %v", run+1, err)
		}
	}
	got := trips.take()
	if len(got) != 3 {
		t.Fatalf("the second run made %d round trips, want 3 (the opening batch, the body, COMMIT): %q", len(got), got)
	}
	opening, body, commit := got[0], got[1], got[2]
	wantOpening := "batch: begin isolation level read committed ; " + takeLeaderShared + " ; " + readEpoch + " ; " + currentXid
	if opening != wantOpening || !strings.Contains(body, "insert into statement_probe") || !strings.EqualFold(commit, "commit") {
		t.Errorf("round trips = %q, want the opening batch, the body's insert and COMMIT", got)
	}
	if slices.ContainsFunc(got[1:], func(trip string) bool { return strings.Contains(trip, "xact_id") }) {
		t.Errorf("a round trip after the opening batch reads the transaction's id: %q", got)
	}
	if xid == "" {
		t.Error("the body's Tx.Xid is empty, want the id the opening batch read")
	}
}

func TestADeclaredFirstStatementIsSentInTheOpeningBatch(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_first")
	trips := &roundTrips{}
	pool, err := Open(ctx, dsn, WithTracer(trips), WithGate(Gate{Project: "LEGION"}))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if _, err := pool.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	trips.take()

	const insert = "insert into statement_probe values (7)"
	declared := WithFirst(InClass(ctx, ClassFacts), Write(insert), Lock(KeyMigrate))
	err = pool.Write(declared, func(ctx context.Context, tx Tx) error {
		opened := Opened(ctx)
		if len(opened) != 2 || opened[0].RowsAffected() != 1 {
			t.Errorf("Opened = %v, want the insert's tag (1 row) and the lock's", opened)
		}
		var xid string
		if err := tx.QueryRow(ctx, Observe("select pg_current_xact_id()::text")).Scan(&xid); err != nil {
			return err
		}
		if xid != tx.Xid() {
			t.Errorf("Tx.Xid = %q, the server's id = %q", tx.Xid(), xid)
		}
		// The body's context declares nothing: a write it opens joins, and sends no declaration.
		return pool.Write(ctx, func(context.Context, Tx) error { return nil })
	})
	if err != nil {
		t.Fatal(err)
	}
	if n := rowsOf(t, dsn, 7); n != 1 {
		t.Fatalf("the declared insert committed %d rows, want 1", n)
	}
	got := trips.take()
	wantOpening := "batch: begin isolation level read committed ; " + takeLeaderShared + " ; " + readEpoch + " ; " + insert + " ; " + takeMigrate + " ; " + currentXid
	if len(got) == 0 || got[0] != wantOpening {
		t.Fatalf("round trips = %q, want opening batch %q first", got, wantOpening)
	}

	for _, key := range []Key{KeyTree, KeyBarrier} {
		err := pool.Write(WithFirst(ctx, Lock(key, "LEGION")), func(context.Context, Tx) error {
			t.Error("the callback ran after declaring a barrier or tree lock")
			return nil
		})
		if err == nil {
			t.Errorf("the opening batch accepted the %q key", key.Name())
		}
		if got := trips.take(); len(got) != 0 {
			t.Errorf("declaring the %q key sent %q, want nothing", key.Name(), got)
		}
	}

	refusals := map[string]func() error{
		"a read-only transaction": func() error {
			return pool.Read(declared, ReadCommitted, func(context.Context, Tx) error { return nil })
		},
		"a join": func() error {
			return pool.Write(ctx, func(ctx context.Context, _ Tx) error {
				return pool.Write(WithFirst(ctx, Write("insert into statement_probe values (8)")), func(context.Context, Tx) error { return nil })
			})
		},
		"a pool that is not this layer's": func() error {
			raw, err := pgxpool.New(ctx, dsn)
			if err != nil {
				return err
			}
			defer raw.Close()
			return TransactRaw(declared, raw, pgx.TxOptions{}, func(context.Context, pgx.Tx) error { return nil })
		},
	}
	for name, refused := range refusals {
		if err := refused(); !errors.Is(err, ErrFirstUnsent) {
			t.Errorf("a declaration on %s = %v, want ErrFirstUnsent", name, err)
		}
	}
	if err := pool.Write(WithFirst(ctx, Read("select 1")), func(context.Context, Tx) error { return nil }); err == nil {
		t.Error("a declared Read was sent, want a refusal")
	}
	if n := rowsOf(t, dsn, 8); n != 0 {
		t.Fatalf("a refused declaration committed %d rows, want 0", n)
	}
}
