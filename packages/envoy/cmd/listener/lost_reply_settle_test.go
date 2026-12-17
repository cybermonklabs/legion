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

// A relay restart that landed and whose settle then lost its connection - the read of the
// bucket's newest row the fence judges the restart's write by - returns relayReconnected at that
// loss, with the session's lock and its restart turn released, so the relay waits for the
// connection in its loop holding nothing (bus.Reconnected's rule) and restarts from the bucket's
// newest row once the connection is back. The hold cuts the connection and refuses every reconnect
// (testnats.ReplyHold.Cut) until the restart has returned, so a restart that waited for the
// connection inside itself, its turn held, could only end at its own budget's end and on the
// failure of what it did next, its pull. The row sees the order through the restart's own cause:
// the settle's loss, logged as such, while the listener is still disconnected. Once the connection
// is back the next restart pulls. Every wait is bounded by the test's deadline alone (testwait's
// give-up).
//
// The control is the same row at 7a49d38c1c: the restart waited in bus.Reconnected with its turn
// held until its budget, sessionConsumerCallTimeout (5 s), ended, then its pull failed on the
// connection the cut still refused, and it returned relayReconnected for the pull, not for the
// settle.
func TestARestartWhoseSettleLostItsConnectionReturnsForTheWaitHoldingNothing(t *testing.T) {
	t.Parallel()
	rig, hold, _, client := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	// The restart below acts under a live term, as a relay of the loop's acts under the receive
	// term's; the row holds that term without electing the relays (setOwned), so the loop starts no
	// run of the session itself (relayRigOver holds one so too).
	relays.eventsMu.Lock()
	relays.term = endlessTerm()
	relays.eventsMu.Unlock()
	const sessionID = "ses_lost_settle"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	// The restart reads the session's row once before its call (storedFilter) and once more to
	// settle the call it made (settleFilter, fenceFilterWrite); the hold is armed after the first
	// read, so it holds the settle's.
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

	// Once the connection is back, the relay's next restart settles and pulls. The listener's own
	// client and the session consumers' client reconnect each on its own wait, so the row restarts
	// as the relay's loop does: again after each relayReconnected, once that request's connection is
	// back.
	rig.deps.consumers.afterStoredRowRead = nil
	hold.Restore()
	// The restarts below run under ctx too, which ends where the row's waits give up.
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
