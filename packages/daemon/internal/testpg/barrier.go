package testpg

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// BarrierWaitBound is how long WaitsBehindTheBarrier looks for a writer's wait, and
// ReturnsUnheld for a writer's return: a writer reaches its take after reads of its own.
const BarrierWaitBound = 10 * time.Second

// WaitsBehindTheBarrier holds Project's barrier exclusive in a transaction of pool's own, holding
// what an exclusive write holds, with the key every project's exclusive holders share
// (treelock.HoldExclusiveForTests), runs write on a goroutine of its own, and answers whether a
// transaction of write's waited behind that holder's backend (pg_blocking_pids) within
// BarrierWaitBound. Then it ends write's context and lets the barrier go, so write ends at its wait
// or runs on and returns, and waits for that return. A writer that returned while the barrier was
// held is logged with what it answered, and a panic in write is answered as its error.
func WaitsBehindTheBarrier(t testing.TB, pool store.TxPool, write func(context.Context) error) bool {
	t.Helper()
	ctx := context.Background()
	holder, err := pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	released := false
	release := func() {
		if !released {
			released = true
			_ = holder.Rollback(context.Background())
		}
	}
	defer release()
	if err := treelock.HoldExclusiveForTests(ctx, holder, Project); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	writing, cancel := context.WithCancel(ctx)
	defer cancel()
	done := running(writing, write)
	var returned error
	early := false
	waited := testwait.Holds(BarrierWaitBound, testwait.Poll, func() bool {
		select {
		case returned = <-done:
			early = true
			return true
		default:
		}
		var blocked bool
		// pg_locks is read live; pg_stat_activity would answer the snapshot this transaction took at
		// its first read of it.
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Errorf("read the waits behind the barrier: %v", err)
			return true
		}
		return blocked
	})
	if early {
		t.Logf("the writer returned while the barrier was held: %v", returned)
		return false
	}
	cancel()
	release()
	select {
	case err := <-done:
		t.Logf("the writer answered, once its context ended and the barrier was let go: %v", err)
	case <-time.After(30 * time.Second):
		t.Fatal("the writer did not return once its context ended and the barrier was let go")
	}
	return waited
}

// ReturnsUnheld runs write with no barrier held and answers whether it returned within
// BarrierWaitBound, whatever it answered, which it logs: the control that the wait
// WaitsBehindTheBarrier saw was the barrier's.
func ReturnsUnheld(t testing.TB, write func(context.Context) error) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	select {
	case err := <-running(ctx, write):
		t.Logf("the writer answered with no barrier held: %v", err)
		return true
	case <-time.After(BarrierWaitBound):
		return false
	}
}

// running runs write on a goroutine of its own and answers its result, a panic answered as an
// error: a writer whose body reads state its rig lacks may panic once it runs, after the barrier.
func running(ctx context.Context, write func(context.Context) error) <-chan error {
	done := make(chan error, 1)
	go func() {
		defer func() {
			if p := recover(); p != nil {
				done <- fmt.Errorf("panic: %v", p)
			}
		}()
		done <- write(ctx)
	}()
	return done
}
