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
