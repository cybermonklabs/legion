package pg

import (
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/poolguard"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

func TestAReadOnlyTransactionTakesNoIdAndNoGateLock(t *testing.T) {
	t.Parallel()
	ctx := poolguard.WithTransactionTracking(context.Background())
	dsn := leaderDatabase(t, "legion_pg_read_no_id")
	pool, sent, _ := gatedPool(t, dsn, "LEGION")
	if _, err := pool.TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	before := len(sent.with(""))
	err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
		if tx.Xid() != "" {
			t.Errorf("a read's Tx.Xid = %q, want none", tx.Xid())
		}
		var id *string
		if err := tx.QueryRow(ctx, Observe("select pg_current_xact_id_if_assigned()::text")).Scan(&id); err != nil {
			return err
		}
		if id != nil {
			t.Errorf("a read-only transaction holds the id %s, want none", *id)
		}
		var locks int
		if err := tx.QueryRow(ctx, Observe("select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()")).Scan(&locks); err != nil {
			return err
		}
		if locks != 0 {
			t.Errorf("a read-only transaction holds %d advisory locks, want none", locks)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, text := range sent.with("")[before:] {
		if strings.Contains(text, takeLeaderShared) || strings.Contains(text, readEpoch) || strings.Contains(text, currentXid) {
			t.Errorf("a read-only transaction sent %q", text)
		}
	}
	// Control: a write on the same pool sends each of them.
	before = len(sent.with(""))
	if err := pool.Write(ctx, insertProbeRow(1)); err != nil {
		t.Fatal(err)
	}
	var gate, epoch, id bool
	for _, text := range sent.with("")[before:] {
		gate = gate || strings.Contains(text, takeLeaderShared)
		epoch = epoch || strings.Contains(text, readEpoch)
		id = id || strings.Contains(text, currentXid)
	}
	if !gate || !epoch || !id {
		t.Fatalf("a write sent the gate's lock %v, the epoch read %v and the id read %v, want each", gate, epoch, id)
	}
}

// wroteNothing is a write transaction that sends a Read and no write: each call site of it is one
// calling stack.
func wroteNothing(ctx context.Context, pool *Pool) error {
	return pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Read("select 1"))
		return err
	})
}

func TestAWriteTransactionThatSendsNoWriteStatementIsCountedAndLoggedOnce(t *testing.T) {
	t.Parallel()
	ctx := InClass(poolguard.WithTransactionTracking(context.Background()), ClassOutbox)
	dsn := leaderDatabase(t, "legion_pg_wrote_nothing")
	var log testlog.Buffer
	trips := &roundTrips{}
	pool, err := Open(ctx, dsn, WithLog(slog.New(slog.NewTextHandler(&log, nil))), WithTracer(trips))
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	const message = "a write transaction committed with no write statement"
	count := func() uint64 { return pool.ClassCounts()[ClassOutbox].WriteNoWrite }

	for run := range 2 {
		trips.take()
		if err := wroteNothing(ctx, pool); err != nil { // one calling stack, twice
			t.Fatal(err)
		}
		// The detection reads nothing of the server: the second run, its statement prepared,
		// spends the opening batch, its body's one statement and COMMIT, as any write does.
		if got := trips.take(); run == 1 && (len(got) != 3 || !strings.HasPrefix(got[0], "batch: ") ||
			got[1] != "select 1" || !strings.EqualFold(got[2], "commit")) {
			t.Fatalf("a counted run made the round trips %q, want the opening batch, select 1 and COMMIT", got)
		}
	}
	if n, lines := count(), strings.Count(log.String(), message); n != 2 || lines != 1 {
		t.Fatalf("after two runs from one stack: count %d, lines %d; want 2 and 1", n, lines)
	}
	if err := wroteNothing(ctx, pool); err != nil { // a second calling stack
		t.Fatal(err)
	}
	if n, lines := count(), strings.Count(log.String(), message); n != 3 || lines != 2 {
		t.Fatalf("after a run from a second stack: count %d, lines %d; want 3 and 2", n, lines)
	}
	// Direct, declared and joined writes all count as writes. A read cannot add to either counter.
	if err := pool.Write(ctx, insertProbeRow(1)); err != nil {
		t.Fatal(err)
	}
	if err := wroteNothing(WithFirst(ctx, Write("insert into statement_probe values (2)")), pool); err != nil {
		t.Fatal(err)
	}
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Read("select 1")); err != nil {
			return err
		}
		return pool.Write(ctx, insertProbeRow(3))
	}); err != nil {
		t.Fatal(err)
	}
	if n := rowsOf(t, dsn, 3); n != 1 {
		t.Fatalf("joined write committed %d rows, want 1", n)
	}
	if n, lines := count(), strings.Count(log.String(), message); n != 3 || lines != 2 {
		t.Fatalf("after the joined write: count %d, lines %d; want 3 and 2", n, lines)
	}
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if _, err := tx.Exec(ctx, Read("select 1")); err != nil {
			return err
		}
		return TransactRaw(ctx, begins{pool}, pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, "insert into statement_probe values (4)")
			return err
		})
	}); err != nil {
		t.Fatal(err)
	}
	if n := rowsOf(t, dsn, 4); n != 1 {
		t.Fatalf("joined raw write committed %d rows, want 1", n)
	}
	if n, lines := count(), strings.Count(log.String(), message); n != 3 || lines != 2 {
		t.Fatalf("after the joined raw write: count %d, lines %d; want 3 and 2", n, lines)
	}
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		if err := insertProbeRow(5)(ctx, tx); err != nil {
			return err
		}
		return wroteNothing(ctx, pool)
	}); err != nil {
		t.Fatal(err)
	}
	if n := rowsOf(t, dsn, 5); n != 1 {
		t.Fatalf("outer write with a joined read committed %d rows, want 1", n)
	}
	if err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
		_, err := tx.Exec(ctx, Read("select 1"))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if n, lines := count(), strings.Count(log.String(), message); n != 3 || lines != 2 {
		t.Fatalf("after the controls: count %d, lines %d; want 3 and 2", n, lines)
	}
	if !strings.Contains(log.String(), "stack=") {
		t.Fatalf("the line names no stack: %s", log.String())
	}
}
