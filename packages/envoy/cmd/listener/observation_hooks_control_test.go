//go:build envoy_observation_test

package main

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
)

// moveWaitContext reports when the move waiter has selected a run's context. It does not
// cancel it: these rows end runs only by closing their returned boundary.
type moveWaitContext struct {
	context.Context
	once sync.Once
	read chan struct{}
}

func (c *moveWaitContext) Done() <-chan struct{} {
	c.once.Do(func() { close(c.read) })
	return c.Context.Done()
}

// A held move applies its queued cache records when the latest run returns, even if that
// run's context remains live. Replacing the run while the hold waits transfers that wait to
// the replacement, rather than applying the records at the old run's return.
func TestAHeldObservationMoveEndsWhenItsLatestRunReturns(t *testing.T) {
	t.Parallel()
	for _, replace := range []bool{false, true} {
		name := "the held run returns"
		if replace {
			name = "the replacement returns"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sessionID := t.Name()
			ctx, cancel := context.WithCancel(context.Background())
			t.Cleanup(cancel)
			old := &moveWaitContext{Context: bus.WithPullOrigin(ctx, bus.PullOrigin{SessionID: sessionID, RunID: "old"}), read: make(chan struct{})}
			oldDone := make(chan struct{})
			observeRunStart(old, sessionID, oldDone)
			t.Cleanup(func() {
				observedRuns.Lock()
				delete(observedRuns.bySession, sessionID)
				observedRuns.Unlock()
			})
			hold, err := listenerObservation.arm(barrierRelayBeforeMoveHeard, observationPoint{SessionID: sessionID})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = listenerObservation.release(hold.ID) })
			applied := make(chan int, 2)
			if !beforeMoveHeard(sessionID, func() { applied <- 1 }) || !beforeMoveHeard(sessionID, func() { applied <- 2 }) {
				t.Fatal("the move hold did not keep both cache records")
			}
			testwait.Receive(t, "the move to wait on the original run", old.read)
			if replace {
				next := &moveWaitContext{Context: bus.WithPullOrigin(ctx, bus.PullOrigin{SessionID: sessionID, RunID: "new"}), read: make(chan struct{})}
				nextDone := make(chan struct{})
				observeRunStart(next, sessionID, nextDone)
				close(oldDone)
				testwait.Receive(t, "the move to follow the replacement run", next.read)
				select {
				case n := <-applied:
					t.Fatalf("cache record %d applied at the old run's return, before the replacement returned", n)
				default:
				}
				close(nextDone)
			} else {
				close(oldDone)
			}
			for want := 1; want <= 2; want++ {
				if got := testwait.Receive(t, "the held cache records to apply at the run's return", applied); got != want {
					t.Fatalf("cache record %d applied, want %d in watcher order", got, want)
				}
			}
			if ctx.Err() != nil {
				t.Fatal("the return regression canceled the run's context")
			}
			events, _ := listenerObservation.eventsAfter(0)
			canceled := 0
			for _, event := range events {
				if event.Hold == hold.ID && event.Kind == observationCanceled {
					canceled++
				}
			}
			if canceled != 1 {
				t.Fatalf("the held move ended canceled %d times, want once at the run's return", canceled)
			}
		})
	}
}
