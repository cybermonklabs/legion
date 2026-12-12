package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestTheFactGateLetsEightSharedFactsInAndHoldsTheNinth(t *testing.T) {
	t.Parallel()
	pool := newCommitRig(t).pool
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var releases []func()
	for range 8 {
		release, err := pool.FactGate(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, release)
	}
	acquired := make(chan func(), 1)
	errs := make(chan error, 1)
	go func() {
		release, err := pool.FactGate(ctx, false)
		if err != nil {
			errs <- err
			return
		}
		acquired <- release
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the ninth shared waiter", func() bool {
		select {
		case release := <-acquired:
			release()
			t.Fatal("ninth shared holder entered while eight held the gate")
		default:
		}
		pool.gate.mu.Lock()
		defer pool.gate.mu.Unlock()
		return pool.gate.waitingReaders > 0
	})
	releases[0]()
	releases[0]() // release is idempotent
	select {
	case release := <-acquired:
		release()
	case err := <-errs:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, release := range releases[1:] {
		release()
	}
}

func TestAFactGateWaiterWhoseContextEndsHoldsNothing(t *testing.T) {
	t.Parallel()
	pool := newCommitRig(t).pool
	ctx, stop := context.WithTimeout(context.Background(), 2*time.Second)
	defer stop()
	release, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		got, err := pool.FactGate(cancelled, false)
		if got != nil {
			got()
		}
		done <- err
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the cancelled gate waiter", func() bool {
		pool.gate.mu.Lock()
		defer pool.gate.mu.Unlock()
		return pool.gate.waitingReaders > 0
	})
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled waiter: %v, want context canceled", err)
	}
	release()
	release, err = pool.FactGate(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	release()
}

func TestAnExclusiveFactWaitsForSharedFactsAndHoldsBackNewOnes(t *testing.T) {
	t.Parallel()
	pool := newCommitRig(t).pool
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	first, err := pool.FactGate(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	defer first()
	exclusive := make(chan func(), 1)
	shared := make(chan func(), 1)
	errs := make(chan error, 2)
	go func() {
		release, err := pool.FactGate(ctx, true)
		if err != nil {
			errs <- err
			return
		}
		exclusive <- release
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the exclusive gate waiter", func() bool {
		pool.gate.mu.Lock()
		defer pool.gate.mu.Unlock()
		return pool.gate.waitingWriters > 0
	})
	go func() {
		release, err := pool.FactGate(ctx, false)
		if err != nil {
			errs <- err
			return
		}
		shared <- release
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the later shared gate waiter", func() bool {
		select {
		case release := <-shared:
			release()
			t.Fatal("later shared holder entered while an exclusive was waiting")
		default:
		}
		pool.gate.mu.Lock()
		defer pool.gate.mu.Unlock()
		return pool.gate.waitingReaders > 0
	})
	first()
	select {
	case release := <-exclusive:
		select {
		case later := <-shared:
			later()
			release()
			t.Fatal("later shared holder entered while exclusive held the gate")
		default:
		}
		release()
	case later := <-shared:
		later()
		t.Fatal("later shared holder entered before the waiting exclusive")
	case err := <-errs:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	select {
	case release := <-shared:
		release()
	case err := <-errs:
		t.Fatal(err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
}

func TestTheRunnerReleasesItsSharedGateBeforeItAsksForTheExclusiveGate(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	pool.UseProject("project")
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var releases []func()
	for range 7 {
		release, err := pool.FactGate(ctx, false)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
		releases = append(releases, release)
	}
	refused := make(chan struct{})
	succeeded := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		attempt := 0
		done <- TransactScoped(pg.InClass(ctx, pg.ClassFacts), pool, "test", treelock.ForTrees("A"), func(ctx context.Context, tx pgx.Tx) error {
			attempt++
			if attempt == 1 {
				close(refused)
				return treelock.ErrNeedsExclusive
			}
			close(succeeded)
			return nil
		})
	}()
	select {
	case <-refused:
	case err := <-done:
		t.Fatalf("runner returned before the first attempt: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	for _, release := range releases {
		release()
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("runner after other holders released: %v", err)
		}
		select {
		case <-succeeded:
		default:
			t.Fatal("runner did not retry the refused write")
		}
	case <-ctx.Done():
		t.Fatalf("runner did not release its shared gate before retry: %v", ctx.Err())
	}
}

// A hook registered with pg.OnCommitBeforeRelease runs while its transaction still holds the fact
// gate: the next exclusive holder, already waiting for the gate, cannot enter while the hook runs.
// The hook holds for 300 ms and watches for that entry, so a hook that ran after the release
// (an ordinary commit hook) sees the second holder enter inside the window.
func TestBeforeReleaseHookRunsBeforeTheNextExclusiveHolder(t *testing.T) {
	t.Parallel()
	pool := migratedStore(t).Pool()
	pool.UseProject("project")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	held := make(chan struct{})
	finish := make(chan struct{})
	entered := make(chan struct{})
	enteredDuringHook := make(chan bool, 1)
	done := make(chan error, 1)
	go func() {
		done <- TransactScoped(pg.InClass(ctx, pg.ClassFacts), pool, "first", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			pg.OnCommitBeforeRelease(ctx, func() {
				select {
				case <-entered:
					enteredDuringHook <- true
				case <-time.After(300 * time.Millisecond):
					enteredDuringHook <- false
				}
			})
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
	case err := <-done:
		t.Fatalf("first transaction: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	second := make(chan error, 1)
	go func() {
		second <- TransactScoped(pg.InClass(ctx, pg.ClassFacts), pool, "second", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			close(entered)
			return nil
		})
	}()
	testwait.WithinPolling(t, 2*time.Second, testwait.Poll, "the second exclusive gate waiter", func() bool {
		pool.gate.mu.Lock()
		defer pool.gate.mu.Unlock()
		return pool.gate.waitingWriters > 0
	})
	close(finish)
	if err := <-done; err != nil {
		t.Fatalf("first transaction: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("second transaction: %v", err)
	}
	if <-enteredDuringHook {
		t.Fatal("the second exclusive holder entered while the first's before-release hook ran: the hook ran after the gate was released")
	}
}
