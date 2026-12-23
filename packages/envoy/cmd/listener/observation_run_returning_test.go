package main

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relay-after-exit-before-done holds a run that returned on its own, in a listener of the
// observation build with its relay log on: armed for a session whose relay delivers, the barrier
// reports the session's run reached, with the relay and run ids of its relay_start, once the test
// deletes the session's consumer, which ends the run with no consumer to restart. A registration of
// the session while the run is held makes the relay loop replace it: the listener writes
// run_replaced with cause returning, for the same relay and a new run, and no relay_end. At the
// release the replacement relays the session's next message, and the relay has that one
// replacement.
func TestARegistrationWhileARunReturnsReplacesItAsReturning(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine, held = "returning-barrier", "ses_returning_held"
	publisher := connectPublisher(t, uri)
	observed := startMoveListener(t, uri, machine, false, relayLogOn)
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), held, listenertest.Done)
	registerMoveSession(t, observed, held)
	requireFrameOf(t, standIn, publisher, held, "before the barrier is armed")
	start := awaitLogRecords(t, observed, relayEventStart, map[string]any{"session_id": held}, 1)[0]

	hold := observed.Control.Arm(t, listenertest.BarrierRelayAfterExitBeforeDone, listenertest.Selector{SessionID: held})
	seq := observed.Control.Seq(t)
	name, _ := bus.SessionConsumerName(held)
	if err := publisher.JS().DeleteConsumer(bus.Stream, name, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete %s's consumer %s: %v", held, name, err)
	}
	reached := observed.Control.AwaitReached(t, seq, hold)
	if reached.Barrier != listenertest.BarrierRelayAfterExitBeforeDone || reached.SessionID != held ||
		reached.RelayID != start["relay_id"] || reached.RunID != start["run_id"] {
		t.Fatalf("the hold caught %+v at %s, want %s's run %v of relay %v at %s", reached.Point, reached.Barrier, held, start["run_id"], start["relay_id"], listenertest.BarrierRelayAfterExitBeforeDone)
	}

	registerMoveSession(t, observed, held)
	replaced := awaitLogRecords(t, observed, relayEventRunReplaced, map[string]any{"session_id": held}, 1)[0]
	if replaced["cause"] != string(runReplacedReturning) || replaced["relay_id"] != start["relay_id"] || replaced["run_id"] == start["run_id"] {
		t.Fatalf("the replacement of the held run %v, want cause %s, relay %v and a run other than %v", replaced, runReplacedReturning, start["relay_id"], start["run_id"])
	}
	if ends := listenerRecords(observed, relayEventEnd, map[string]any{"session_id": held}); len(ends) != 0 {
		t.Fatalf("%s's relay ended while its run was held: %v", held, ends)
	}

	observed.Control.Release(t, hold.ID)
	requireFrameOf(t, standIn, publisher, held, "after the release")
	if replacements := listenerRecords(observed, relayEventRunReplaced, map[string]any{"session_id": held}); len(replacements) != 1 {
		t.Fatalf("%s's run replacements %v, want the one of cause %s", held, replacements, runReplacedReturning)
	}
}
