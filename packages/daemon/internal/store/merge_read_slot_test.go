package store

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/poolguard"
	envoytestwait "github.com/sjawhar/envoy/testwait"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The merge read's slot is one for the whole database. Two readers, each a store of its own on one
// database as two projects' daemons are, never hold it at once: a reader that finds it held is
// answered false at once, and while each sends its requests only under the slot, at most one
// request to the far side stands. A holder whose context is cancelled while it holds the slot
// gives the slot back as its connection closes, and another reader takes it only then.
func TestAMergeReadHasOneDatabaseWideSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	first := emptyStore(t)
	second := secondStore(t, first, func(*pgxpool.Config) {})
	readers := []*Pool{first.Pool(), second.Pool()}

	held, ok, err := readers[0].TakeMergeReadSlot(ctx)
	if err != nil || !ok {
		t.Fatalf("the first reader's take of the free slot = %t, %v; want it taken", ok, err)
	}
	if other, ok, err := readers[1].TakeMergeReadSlot(ctx); err != nil || ok {
		if ok {
			other.Release(ctx)
		}
		t.Fatalf("the second reader's take while the first holds the slot = %t, %v; want false at once", ok, err)
	}
	held.Release(ctx)

	var standing, most, served atomic.Int32
	far := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		now := standing.Add(1)
		for {
			seen := most.Load()
			if now <= seen || most.CompareAndSwap(seen, now) {
				break
			}
		}
		select {
		case <-time.After(2 * time.Millisecond):
		case <-r.Context().Done():
		}
		standing.Add(-1)
		served.Add(1)
	}))
	defer far.Close()
	const each = 15
	var readersDone sync.WaitGroup
	failures := make(chan error, len(readers)*each)
	for _, reader := range readers {
		readersDone.Add(1)
		go func() {
			defer readersDone.Done()
			for range each {
				slot, err := takeWhenFree(t, ctx, reader)
				if err != nil {
					failures <- err
					return
				}
				response, err := http.Get(far.URL)
				if err == nil {
					err = response.Body.Close()
				}
				slot.Release(ctx)
				if err != nil {
					failures <- err
					return
				}
			}
		}()
	}
	testwait.Returns(t, "the two readers' slot-guarded requests to end", readersDone.Wait)
	close(failures)
	for err := range failures {
		t.Fatalf("a reader's request: %v", err)
	}
	if most.Load() != 1 || served.Load() != 2*each {
		t.Fatalf("the far side served %d requests with at most %d standing at once, want %d with one standing at a time", served.Load(), most.Load(), 2*each)
	}

	cancelled, cancel := context.WithCancel(ctx)
	holder, ok, err := readers[0].TakeMergeReadSlot(cancelled)
	if err != nil || !ok {
		t.Fatalf("the first reader's take before its cancellation = %t, %v; want it taken", ok, err)
	}
	cancel()
	if other, ok, err := readers[1].TakeMergeReadSlot(ctx); err != nil || ok {
		if ok {
			other.Release(ctx)
		}
		t.Fatalf("the second reader's take before the cancelled holder gave the slot back = %t, %v; want false", ok, err)
	}
	holder.Release(cancelled)
	var after *MergeReadSlot
	testwait.Eventually(t, "the second reader to take the slot the cancelled holder's closed connection gave back", func() bool {
		slot, ok, err := readers[1].TakeMergeReadSlot(ctx)
		if err != nil {
			t.Fatalf("the second reader's take after the cancellation: %v", err)
		}
		after = slot
		return ok
	})
	after.Release(ctx)
}

// takeWhenFree takes reader's merge read slot, trying again at testwait.Poll's pace while another
// reader holds it, for at most ten seconds or what is left of the test binary's deadline.
func takeWhenFree(t *testing.T, ctx context.Context, reader *Pool) (*MergeReadSlot, error) {
	t.Helper()
	var slot *MergeReadSlot
	var err error
	bound := envoytestwait.Bounded(t, 10*time.Second, time.Second)
	if envoytestwait.Holds(bound, envoytestwait.Poll, func() bool {
		var ok bool
		slot, ok, err = reader.TakeMergeReadSlot(ctx)
		return err != nil || ok
	}) {
		return slot, err
	}
	return nil, fmt.Errorf("the slot stayed held for %s", bound)
}

// TestMergeReadSlotMarksItsCallerAndReturnsItsConnection holds that the slot counts as a
// connection its caller holds, that a busy take and Release each clear that mark, and that the
// plain Release gives the connection back to the pool rather than closing it.
func TestMergeReadSlotMarksItsCallerAndReturnsItsConnection(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := emptyStore(t).Pool()

	held := poolguard.WithTransactionTracking(ctx)
	slot, ok, err := pool.TakeMergeReadSlot(held)
	if err != nil || !ok {
		t.Fatalf("the take of the free slot = %t, %v; want it taken", ok, err)
	}
	// A backstop so a failing assertion below does not leak the connection and block the pool's
	// close.
	defer slot.Release(held)
	// While the slot is held, its caller is refused a second pooled connection.
	if _, err := pool.Exec(held, "select 1"); !errors.Is(err, poolguard.ErrNestedAcquire) {
		t.Fatalf("a second connection while the slot is held = %v, want ErrNestedAcquire", err)
	}

	// A busy take answers false and clears its own caller's mark.
	busy := poolguard.WithTransactionTracking(ctx)
	if other, ok, err := pool.TakeMergeReadSlot(busy); err != nil || ok {
		if ok {
			other.Release(busy)
		}
		t.Fatalf("a take while the slot is held = %t, %v; want false", ok, err)
	}
	if _, err := pool.Exec(busy, "select 1"); err != nil {
		t.Fatalf("a connection after a busy take = %v, want it served: the busy take left the mark", err)
	}

	// Release clears the holder's mark.
	slot.Release(held)
	if _, err := pool.Exec(held, "select 1"); err != nil {
		t.Fatalf("a connection after Release = %v, want it served: Release left the mark", err)
	}

	// The plain Release gives the connection back to the pool and does not close it.
	before := pool.pg.Stat()
	kept := poolguard.WithTransactionTracking(ctx)
	slot, ok, err = pool.TakeMergeReadSlot(kept)
	if err != nil || !ok {
		t.Fatalf("the take of the free slot = %t, %v; want it taken", ok, err)
	}
	slot.Release(kept)
	after := pool.pg.Stat()
	if after.TotalConns() != before.TotalConns() {
		t.Fatalf("the pool holds %d connections after Release, want the %d before the take: Release closed the connection",
			after.TotalConns(), before.TotalConns())
	}
	if after.IdleConns() != before.IdleConns() {
		t.Fatalf("the pool holds %d idle connections after Release, want the %d before the take: Release did not give the connection back",
			after.IdleConns(), before.IdleConns())
	}
}

// TestMergeReadSlotReleasesTwiceWithoutPanic holds that a second Release does nothing rather than
// panicking on a connection pgx has already released, on the unlock path and the close path both.
func TestMergeReadSlotReleasesTwiceWithoutPanic(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := emptyStore(t).Pool()

	// The unlock path, released twice.
	plain, ok, err := pool.TakeMergeReadSlot(poolguard.WithTransactionTracking(ctx))
	if err != nil || !ok {
		t.Fatalf("the take of the free slot = %t, %v; want it taken", ok, err)
	}
	plain.Release(ctx)
	plain.Release(ctx)

	// The close path, released twice.
	cancelled, cancel := context.WithCancel(ctx)
	closed, ok, err := pool.TakeMergeReadSlot(poolguard.WithTransactionTracking(cancelled))
	if err != nil || !ok {
		t.Fatalf("the take before cancellation = %t, %v; want it taken", ok, err)
	}
	cancel()
	closed.Release(cancelled)
	closed.Release(cancelled)

	// Both paths gave the slot back, so it is free again.
	free, err := takeWhenFree(t, ctx, pool)
	if err != nil {
		t.Fatalf("the take of the slot after two double releases: %v", err)
	}
	free.Release(ctx)
}
