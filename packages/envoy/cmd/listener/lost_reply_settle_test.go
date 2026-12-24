package main

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestARestartWhoseSettleLostItsConnectionReturnsForTheWaitHoldingNothing(t *testing.T) {
	t.Parallel()
	rig, hold, _, client := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config, nil)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	relays.eventsMu.Lock()
	relays.term = endlessTerm()
	relays.eventsMu.Unlock()
	const sessionID = "ses_lost_settle"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	var held atomic.Pointer[testnats.HeldReplies]
	var armed atomic.Bool
	rig.deps.consumers.afterStoredRowRead = func() {
		if armed.CompareAndSwap(false, true) {
			held.Store(hold.Hold("$JS.API.DIRECT.GET.KV_" + bus.InterestBucket + "."))
		}
	}
	run := &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1)}
	type answer struct {
		pull    *bus.SessionPull
		outcome relayOutcome
	}
	answered := make(chan answer, 1)
	ctx := testwait.Context(t)
	go func() {
		_, pull, outcome := relays.restart(ctx, run)
		answered <- answer{pull, outcome}
	}()
	testwait.Until(t, "the restart to read a row (the last read is whether it had)", func() (bool, bool) {
		read := held.Load() != nil
		return read, read
	})
	testwait.Receive(t, "the restart's settle to read a row (the hold to withhold its reply)", held.Load().Withheld())
	dropped := time.Now()
	hold.Cut()
	got := testwait.Receive(t, "the return of the restart whose settle lost its connection", answered)
	if client.Connection().IsConnected() {
		t.Fatalf("the restart returned %s after the drop only once the listener was connected again", time.Since(dropped))
	}
	const settleLost, pullLost = "session relay lost its NATS connection to settle the session's filter", "session relay lost its NATS connection to pull the session's consumer"
	logs := rig.harness.logs.String()
	if got.pull != nil || got.outcome != relayReconnected || !errors.Is(run.connLost, bus.ErrRequestLostWithConnection) ||
		!strings.Contains(logs, settleLost) || strings.Contains(logs, pullLost) {
		t.Fatalf("the restart returned outcome %d, pull %t, lost %v %s after the drop; want relayReconnected for the settle's loss (%q in the listener log, and not %q)",
			got.outcome, got.pull != nil, run.connLost, time.Since(dropped), settleLost, pullLost)
	}
	t.Logf("the restart returned relayReconnected for its settle's loss %s after the drop, the listener still disconnected", time.Since(dropped))
	if held := len(relays.restarts); held != 0 {
		t.Fatalf("the returned restart holds %d turn(s), want 0 before reconnect", held)
	}
	testwait.Returns(t, "the session lock to be free before the settle's connection returns", func() {
		rig.deps.consumers.locks.lock(sessionID)()
	})

	rig.deps.consumers.afterStoredRowRead = nil
	hold.Restore()
	for {
		if !bus.Reconnected(ctx, run.connLost) {
			t.Fatalf("the connection the restart lost (%v) was not back by the test's deadline", run.connLost)
		}
		run.connLost = nil
		_, pull, outcome := relays.restart(ctx, run)
		if pull != nil {
			pull.Stop()
			return
		}
		if outcome != relayReconnected {
			t.Fatalf("the restart once the connection was back did not pull the session's consumer (outcome %d)", outcome)
		}
	}
}
