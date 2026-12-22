package pg

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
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
