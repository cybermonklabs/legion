package testpg

import (
	"context"
	"runtime/debug"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

const BarrierWaitBound = 10 * time.Second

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
	var returned writerResult
	early := false
	waited := testwait.Holds(BarrierWaitBound, testwait.Poll, func() bool {
		select {
		case returned = <-done:
			early = true
			return true
		default:
		}
		var blocked bool
		if err := holder.QueryRow(ctx, `select exists (select from pg_locks where not granted and $1::int = any(pg_blocking_pids(pid)))`, pid).Scan(&blocked); err != nil {
			t.Errorf("read the waits behind the barrier: %v", err)
			return true
		}
		return blocked
	})
	cancel()
	release()
	if early {
		returned.report(t, "the writer returned while the barrier was held")
		return false
	}
	select {
	case returned := <-done:
		if !returned.report(t, "the writer answered, once its context ended and the barrier was let go") {
			return false
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the writer did not return once its context ended and the barrier was let go")
	}
	return waited
}

func ReturnsUnheld(t testing.TB, write func(context.Context) error) bool {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := running(ctx, write)
	select {
	case returned := <-done:
		return returned.report(t, "the writer answered with no barrier held")
	case <-time.After(BarrierWaitBound):
		cancel()
		select {
		case returned := <-done:
			returned.report(t, "the writer answered once its unheld context ended")
		case <-time.After(30 * time.Second):
			t.Fatal("the writer did not return once its unheld context ended")
		}
		return false
	}
}

type writerResult struct {
	err        error
	panicValue any
	panicStack []byte
}

func (r writerResult) report(t testing.TB, what string) bool {
	t.Helper()
	if r.panicStack != nil {
		t.Errorf("%s: panic: %v\n%s", what, r.panicValue, r.panicStack)
		return false
	}
	t.Logf("%s: %v", what, r.err)
	return true
}

func running(ctx context.Context, write func(context.Context) error) <-chan writerResult {
	done := make(chan writerResult, 1)
	go func() {
		var result writerResult
		returned := false
		defer func() {
			if !returned {
				result.panicValue = recover()
				result.panicStack = debug.Stack()
			}
			done <- result
		}()
		result.err = write(ctx)
		returned = true
	}()
	return done
}
