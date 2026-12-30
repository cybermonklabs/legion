package ctxlock_test

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"

	"github.com/sjawhar/envoy/internal/ctxlock"
)

func TestLockContextTakesAFreeLockAndWaitsForAHeldOneOnlyWhileItsContextLives(t *testing.T) {
	cases := []struct {
		name    string
		held    bool
		ended   bool
		release bool
		want    error
	}{
		{name: "a free lock is taken on an ended context", ended: true},
		{name: "a held lock on an ended context answers its error", held: true, ended: true, want: context.Canceled},
		{name: "a waiter gets the lock when its holder unlocks it", held: true, release: true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				var m ctxlock.Mutex
				if c.held {
					m.Lock()
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				if c.ended {
					cancel()
				}
				answered := make(chan error, 1)
				go func() { answered <- m.LockContext(ctx) }()
				synctest.Wait()
				if c.release {
					m.Unlock()
					synctest.Wait()
				}
				select {
				case err := <-answered:
					if !errors.Is(err, c.want) {
						t.Fatalf("LockContext = %v; want %v", err, c.want)
					}
				default:
					t.Fatal("LockContext is still waiting")
				}

				if c.held && !c.release {
					m.Unlock()
				}
				done, end := context.WithCancel(context.Background())
				end()
				holds := m.LockContext(done) != nil
				if !holds {
					m.Unlock()
				}
				if wantHolds := c.want == nil; holds != wantHolds {
					t.Fatalf("after LockContext answered %v, the caller holds m: %v; want %v", c.want, holds, wantHolds)
				}
			})
		})
	}
}

func TestTryLockTakesOnlyAFreeLock(t *testing.T) {
	var m ctxlock.Mutex
	for range 2 {
		if !m.TryLock() {
			t.Fatal("TryLock left a free lock")
		}
		if m.TryLock() {
			t.Fatal("TryLock took a held lock")
		}
		m.Unlock()
	}
}
