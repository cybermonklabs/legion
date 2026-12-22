package pg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/legion/daemon/internal/lockobserve"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type testLockObserver struct {
	takes []string
	holds []string
}

func (o *testLockObserver) LockWaited(label string, _ time.Duration, took bool) {
	if took {
		o.takes = append(o.takes, label)
	}
}

func (o *testLockObserver) LockHeld(label string, _ time.Duration) { o.holds = append(o.holds, label) }

type liveTestLockObserver struct {
	testLockObserver
	pending atomic.Int32
}

func (o *liveTestLockObserver) LockWaitStarted(label string, _ time.Time) func(time.Time, lockobserve.Outcome) {
	o.pending.Add(1)
	return func(_ time.Time, outcome lockobserve.Outcome) {
		o.LockWaited(label, 0, outcome == lockobserve.Taken)
		o.pending.Add(-1)
	}
}

type lockBatchSend struct {
	pid     uint32
	pending int32
}

type lockBatchProbe struct {
	roundTrips
	observer *liveTestLockObserver
	sent     chan lockBatchSend
	readGate <-chan struct{}
	firstSQL string
}

func (p *lockBatchProbe) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		if query.SQL == takeGiveUp {
			p.sent <- lockBatchSend{pid: conn.PgConn().PID(), pending: p.observer.pending.Load()}
			break
		}
	}
	return ctx
}

func (p *lockBatchProbe) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	// Stop the client before it reads the lock's result. PostgreSQL has already
	// received the batch and can reach the lock while the client is here.
	if data.SQL == p.firstSQL {
		select {
		case <-p.readGate:
		case <-ctx.Done():
		}
	}
}

func TestLockWaitsStartAtBatchSend(t *testing.T) {
	for _, opening := range []bool{false, true} {
		name, firstSQL := "TypedBatch", "select 1"
		if opening {
			name, firstSQL = "WithFirst", "begin isolation level read committed"
		}
		t.Run(name, func(t *testing.T) {
			ctx := Track(testwait.Context(t), ClassAPI)
			dsn := testdb.Database(t, "lock_wait_at_send")
			db := observerOf(t, dsn)
			holder, err := observerOf(t, dsn).Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			const keyArg = "batch-wait-at-send"
			if err := TakeLock(ctx, holder, KeyIntakeGiveUpNotice, keyArg); err != nil {
				t.Fatal(err)
			}
			holderPID := holder.Conn().PgConn().PID()

			observer := &liveTestLockObserver{}
			readGate := make(chan struct{})
			resumeRead := sync.OnceFunc(func() { close(readGate) })
			defer resumeRead()
			probe := &lockBatchProbe{observer: observer, sent: make(chan lockBatchSend, 1), readGate: readGate, firstSQL: firstSQL}
			pool, err := Open(ctx, dsn, WithLockObserver(observer), WithTracer(probe))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			done := make(chan error, 1)
			go func() {
				lock := Lock(KeyIntakeGiveUpNotice, keyArg)
				if opening {
					done <- pool.Write(WithFirst(ctx, lock), func(ctx context.Context, _ Tx) error {
						if tags := Opened(ctx); len(tags) != 1 || tags[0].RowsAffected() != 1 {
							return fmt.Errorf("declared lock tags = %v, want one returned row", tags)
						}
						return nil
					})
					return
				}
				done <- pool.Write(ctx, func(ctx context.Context, tx Tx) error {
					var batch Batch
					batch.Queue(Read("select 1"))
					batch.Queue(lock)
					return tx.SendBatch(ctx, &batch).Close()
				})
			}()

			var sent lockBatchSend
			select {
			case sent = <-probe.sent:
			case err := <-done:
				t.Fatalf("transaction exited before sending the lock batch: %v", err)
			case <-ctx.Done():
				t.Fatalf("waiting for the lock batch to be sent: %v", ctx.Err())
			}
			testwait.Eventually(t, "the batch's PostgreSQL backend to wait for the holder", func() bool {
				var blocked bool
				if err := db.QueryRow(ctx, "select $2::int = any(pg_blocking_pids($1::int))", int32(sent.pid), int32(holderPID)).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				return blocked
			})
			if sent.pending != 1 {
				t.Errorf("pending lock waits when pgx entered SendBatch = %d, want 1", sent.pending)
			}
			if pending := observer.pending.Load(); pending != 1 {
				t.Errorf("pending lock waits while PostgreSQL is blocked and the lock result is unread = %d, want 1", pending)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			resumeRead()
			if err := testwait.Receive(t, "the waiting transaction to finish", done); err != nil {
				t.Fatal(err)
			}
			if pending := observer.pending.Load(); pending != 0 || !slices.Equal(observer.takes, []string{"give_up_notice"}) || !slices.Equal(observer.holds, observer.takes) {
				t.Fatalf("after commit: pending = %d, takes = %v, holds = %v; want no pending and one take and hold", pending, observer.takes, observer.holds)
			}
		})
	}
}

func TestObservedBatchRefusesMultipleTimedLocksBeforeSend(t *testing.T) {
	for _, name := range []string{"TypedBatch", "WithFirst", "WithFirstAndLeaderGate"} {
		t.Run(name, func(t *testing.T) {
			ctx := Track(testwait.Context(t), ClassAPI)
			trips := &roundTrips{}
			observer := &liveTestLockObserver{}
			gated := name == "WithFirstAndLeaderGate"
			options := []Option{WithTracer(trips), WithLockObserver(observer)}
			var dsn string
			if gated {
				dsn = leaderDatabase(t, "batch_two_locks_gate")
				options = append(options, WithGate(Gate{Project: "LEGION"}))
			} else {
				dsn = testdb.Database(t, "batch_two_locks")
			}
			pool, err := Open(ctx, dsn, options...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pool.Close)
			if gated {
				if _, err := pool.TakeEpoch(ctx); err != nil {
					t.Fatal(err)
				}
			}
			first := Lock(KeyIntakeGiveUpNotice, "multi-lock")
			second := Lock(KeyOutboxLifecycle, "multi-lock")
			takes := len(observer.takes)
			check := func(err error) {
				t.Helper()
				if err == nil || !strings.Contains(err.Error(), "at most one timed lock per batch") {
					t.Errorf("error = %v, want a refusal naming the one-lock limit", err)
				}
				if sent := trips.take(); len(sent) != 0 {
					t.Errorf("sent SQL despite two timed locks: %v", sent)
				}
				if pending := observer.pending.Load(); pending != 0 || len(observer.takes) != takes {
					t.Errorf("refused batch left %d pending waits and recorded %d takes, want neither", pending, len(observer.takes)-takes)
				}
			}
			if name == "TypedBatch" {
				if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
					trips.take() // BEGIN belongs to this transaction, not to its typed batch.
					var batch Batch
					batch.Queue(first)
					batch.Queue(second)
					check(tx.SendBatch(ctx, &batch).Close())
					_, err := tx.Exec(ctx, first)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return
			}
			trips.take() // Ignore setup and the exclusive leader take on the gated pool.
			if gated {
				ctx = WithFirst(ctx, first) // The opening batch supplies the second timed lock.
			} else {
				ctx = WithFirst(ctx, first, second)
			}
			check(pool.Write(ctx, func(context.Context, Tx) error {
				t.Error("write callback ran despite two timed locks in the opening batch")
				return nil
			}))
		})
	}
}

func TestBatchLockWaitsStopOnErrorOrAbandonment(t *testing.T) {
	ctx := Track(testwait.Context(t), ClassAPI)
	dsn := testdb.Database(t, "batch_lock_wait_cleanup")
	observer := &liveTestLockObserver{}
	pool, err := Open(ctx, dsn, WithLockObserver(observer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	lock := Lock(KeyIntakeGiveUpNotice, "batch-lock-wait-cleanup")
	divideByZero := Write("select 1 / $1::integer", 0)

	t.Run("FailedSend", func(t *testing.T) {
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var batch Batch
			batch.Queue(Write("select ("))
			batch.Queue(lock)
			results := tx.SendBatch(ctx, &batch)
			if pending := observer.pending.Load(); pending != 0 {
				t.Errorf("pending lock waits after pgx failed to prepare the batch = %d, want 0", pending)
			}
			return results.Close()
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42601" {
			t.Errorf("batch error = %v, want PostgreSQL syntax error", err)
		}
	})

	t.Run("AbortedPipeline", func(t *testing.T) {
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var batch Batch
			batch.Queue(divideByZero)
			batch.Queue(lock)
			results := tx.SendBatch(ctx, &batch)
			defer func() { _ = results.Close() }()
			if pending := observer.pending.Load(); pending != 1 {
				t.Errorf("pending lock waits before reading the failing statement = %d, want 1", pending)
			}
			_, err := results.Exec()
			if pending := observer.pending.Load(); pending != 0 {
				t.Errorf("pending lock waits after the first result failed, before Close = %d, want 0", pending)
			}
			return err
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Errorf("batch error = %v, want PostgreSQL division by zero", err)
		}
	})

	t.Run("FailedWithFirst", func(t *testing.T) {
		err := pool.Write(WithFirst(ctx, divideByZero, lock), func(context.Context, Tx) error {
			t.Error("write callback ran after the opening batch failed")
			return nil
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "22012" {
			t.Errorf("opening error = %v, want PostgreSQL division by zero", err)
		}
		if pending := observer.pending.Load(); pending != 0 {
			t.Errorf("pending lock waits after the opening batch failed = %d, want 0", pending)
		}
	})

	t.Run("AbandonedResults", func(t *testing.T) {
		abandoned := errors.New("abandon the batch on rollback")
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var batch Batch
			batch.Queue(lock)
			_ = tx.SendBatch(ctx, &batch)
			if pending := observer.pending.Load(); pending != 1 {
				t.Errorf("pending lock waits after sending the unread batch = %d, want 1", pending)
			}
			return abandoned
		})
		if !errors.Is(err, abandoned) {
			t.Errorf("transaction error = %v, want the write callback's error", err)
		}
		if pending := observer.pending.Load(); pending != 0 {
			t.Errorf("pending lock waits after rollback = %d, want 0", pending)
		}
	})

	t.Run("ClosedWithUnscannedRow", func(t *testing.T) {
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var batch Batch
			batch.Queue(lock)
			results := tx.SendBatch(ctx, &batch)
			_ = results.QueryRow()
			if pending := observer.pending.Load(); pending != 1 {
				t.Errorf("pending lock waits after getting an unscanned Row = %d, want 1", pending)
			}
			err := results.Close()
			if pending := observer.pending.Load(); pending != 0 {
				t.Errorf("pending lock waits after closing with an unscanned Row = %d, want 0", pending)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	})
}

func TestTypedBatchCloseRecordsItsUnreadLockResult(t *testing.T) {
	ctx := Track(t.Context(), ClassAPI)
	observer := &testLockObserver{}
	pool, err := Open(ctx, testdb.Database(t, "typed_batch_lock_observer"), WithLockObserver(observer))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var holdsInHook int
	if err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
		var batch Batch
		batch.Queue(Read("select 1"))
		batch.Queue(Lock(KeyIntakeGiveUpNotice, "typed-batch-observer"))
		results := tx.SendBatch(ctx, &batch)
		if err := results.Close(); err != nil {
			return err
		}
		var held bool
		if err := tx.QueryRow(ctx, Observe("select exists (select from pg_locks where pid = pg_backend_pid() and locktype = 'advisory')")).Scan(&held); err != nil {
			return err
		}
		if !held || !slices.Equal(observer.takes, []string{"give_up_notice"}) || len(observer.holds) != 0 {
			return fmt.Errorf("open transaction: PostgreSQL holds lock = %t, takes = %v and ended holds = %v", held, observer.takes, observer.holds)
		}
		OnCommit(ctx, func() { holdsInHook = len(observer.holds) })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if holdsInHook != 1 || !slices.Equal(observer.holds, []string{"give_up_notice"}) {
		t.Fatalf("hold count at commit hook = %d, ended holds = %v", holdsInHook, observer.holds)
	}
}

func TestPerRowLockKeepsItsPublicResultShape(t *testing.T) {
	dsn := testdb.Database(t, "typed_per_row_lock")
	ctx := Track(t.Context(), ClassAPI)
	for _, observed := range []bool{false, true} {
		t.Run(fmt.Sprintf("observed=%v", observed), func(t *testing.T) {
			var options []Option
			observer := &testLockObserver{}
			if observed {
				options = append(options, WithLockObserver(observer))
			}
			pool, err := Open(ctx, dsn, options...)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			err = pool.Write(ctx, func(ctx context.Context, tx Tx) error {
				if _, err := tx.Exec(ctx, Write("create temporary table outbox (id bigint, issue text, kind text, payload jsonb)")); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, Write(`insert into outbox values (1, 'LEGION-208', 'notice', '{"kind":"catch-up"}')`)); err != nil {
					return err
				}
				lock := LockEach(KeyOutboxCatchUp, int64(1), "notice")
				if err := tx.QueryRow(ctx, lock).Scan(nil); err != nil {
					return fmt.Errorf("scanning the one public lock result: %w", err)
				}
				rows, err := tx.Query(ctx, lock)
				if err != nil {
					return err
				}
				fields := len(rows.FieldDescriptions())
				if !rows.Next() {
					rows.Close()
					return fmt.Errorf("expected the matching lock row: %v", rows.Err())
				}
				values, err := rows.Values()
				if fields != 1 || len(values) != 1 || len(rows.RawValues()) != 1 {
					rows.Close()
					return fmt.Errorf("per-row lock exposed %d fields and %d values, want one void result", fields, len(values))
				}
				if err == nil {
					err = rows.Scan(nil)
				}
				rows.Close()
				if err != nil {
					return err
				}
				var batch Batch
				batch.Queue(lock)
				results := tx.SendBatch(ctx, &batch)
				if err := results.QueryRow().Scan(nil); err != nil {
					_ = results.Close()
					return fmt.Errorf("scanning the one public batched lock result: %w", err)
				}
				return results.Close()
			})
			if err != nil {
				t.Fatal(err)
			}
			if observed && (!slices.Equal(observer.takes, []string{"catch_up"}) || !slices.Equal(observer.holds, observer.takes)) {
				t.Fatalf("one row locked three times: takes=%v holds=%v, want one of each", observer.takes, observer.holds)
			}
		})
	}
}
