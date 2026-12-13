package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// TestTheMinuteLineTimesAnExclusiveWaitFromItsGateRequest holds a shared write of tree A and
// runs an exclusive write on the same pool, as the daemon's one pool runs both. The exclusive
// write waits in the pool's fact gate, not at the database barrier, which is free once the gate
// admits it. While it waits, the minute reading's oldest exclusive wait grows; after it commits,
// the reading counts one wait at least as long as the age it read.
//
// Not parallel: the minute reading is process-wide, and a parallel test's exclusive take would
// count in it.
func TestTheMinuteLineTimesAnExclusiveWaitFromItsGateRequest(t *testing.T) {
	pool := migratedStore(t).Pool()
	pool.UseProject("project")
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	held, finish := make(chan struct{}), make(chan struct{})
	shared := make(chan error, 1)
	go func() {
		shared <- TransactScoped(ctx, pool, "shared", treelock.ForTrees("A"), func(ctx context.Context, tx pgx.Tx) error {
			close(held)
			select {
			case <-finish:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-held:
	case err := <-shared:
		t.Fatalf("the shared write ended before it was held: %v", err)
	}
	treelock.Minute(time.Now())

	exclusive := make(chan error, 1)
	go func() {
		exclusive <- TransactScoped(ctx, pool, "exclusive", treelock.Exclusive(), func(context.Context, pgx.Tx) error { return nil })
	}()
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the exclusive write waiting in the fact gate", func() bool {
		return gateWaiting(pool, true) == 1
	})
	var oldest time.Duration
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the minute reading's oldest exclusive wait to reach 20ms while the write waits in the gate", func() bool {
		oldest = treelock.Minute(time.Now()).ExclusiveWaitingOldest
		return oldest >= 20*time.Millisecond
	})
	close(finish)
	if err := <-shared; err != nil {
		t.Fatalf("shared write: %v", err)
	}
	if err := <-exclusive; err != nil {
		t.Fatalf("exclusive write: %v", err)
	}
	reading := treelock.Minute(time.Now())
	if reading.ExclusiveWaits != 1 || reading.ExclusiveWaitMax < oldest || reading.ExclusiveWaitingOldest != 0 {
		t.Fatalf("after the exclusive write committed: %d waits, longest %s, oldest still waiting %s; want 1 wait of at least %s and none waiting",
			reading.ExclusiveWaits, reading.ExclusiveWaitMax, reading.ExclusiveWaitingOldest, oldest)
	}
}
