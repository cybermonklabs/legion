package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two callers of the session consumer list hold nothing while they list, the sweep's pass and
// the relays' list at gaining the durable binding. The session consumers' client answers a request
// whose connection is down with bus.ErrRequestLostWithConnection at once, so each makes its list
// again once the connection is back, inside the list's own budget (bus.Reconnected). The row below
// drops the connection while the sweep's list waits for its reply (testnats.ReplyHold); the list it
// makes again on the new connection is the one the pass then uses. The relays' list has its row in
// TestAConsumerCallLostWithItsConnectionIsMadeAgainByItsCaller. Every wait of the row is bounded by
// the test's deadline alone (testwait's give-up); the list's own budget, sessionConsumerCallTimeout
// (5 s), bounds the code's wait for the reconnect, which nats.go makes at its next attempt, one
// second on. A pass that does not list again logs the list as one it could not make and deletes
// nothing.

// consumerListPrefix is the subject a session consumer list is sent on.
const consumerListPrefix = "$JS.API.CONSUMER.LIST."

// awaitHeldList waits, up to testwait's give-up, until the hold has withheld the reply to a
// consumer list and forwarded the PONG of that list's flush (requestConfirmed flushes behind its
// publish), so the list is waiting for its reply.
func awaitHeldList(t *testing.T, held *testnats.HeldReplies) {
	t.Helper()
	for _, event := range []struct {
		ch   <-chan struct{}
		what string
	}{{held.Withheld(), "withheld the list's reply"}, {held.Flushed(), "forwarded the PONG of the list's flush"}} {
		testwait.Receive(t, "the hold to have "+event.what, event.ch)
	}
}

// A sweep pass whose consumer list lost its connection lists again once the connection is back,
// and deletes the consumer of a session that ended without deregistering, as a pass whose list
// answered does (TestTheSweepDeletesTheConsumerOfASessionThatEndedWithoutDeregistering).
func TestASweepWhoseListTheDropCutOffListsAgainOnTheNewConnection(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.ConnectOwningStream([]string{hold.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener through the hold: %v", err)
	}
	t.Cleanup(client.Close)
	now := &stateClock{}
	rig := sweepOver(newSessionConsumerRigAt(t, client, hold.URL(), now.Now, sweepSessionOptions(sweepRecordTTL)...), now)
	const sessionID = "ses_sweep_lost_list"
	rig.register(t, sessionID)
	rig.now.advance(sweepLapse)
	rig.requireState(t, sessionID, session.Gone)

	held := hold.Hold(consumerListPrefix)
	passed := make(chan struct{})
	go func() {
		rig.sweep.pass(context.Background())
		close(passed)
	}()
	awaitHeldList(t, held)
	hold.Drop()
	testwait.Receive(t, "the end of the sweep's pass", passed)
	if logs := rig.harness.logs.String(); strings.Contains(logs, "session consumer sweep could not list the session consumers") {
		t.Fatalf("the sweep's pass gave its list up at the drop rather than list again on the new connection:\n%s", logs)
	}
	name, _ := bus.SessionConsumerName(sessionID)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	if _, err := js.ConsumerInfo(bus.Stream, name); !errors.Is(err, nats.ErrConsumerNotFound) {
		t.Fatalf("read the consumer %s after the sweep: %v, want nats.ErrConsumerNotFound", name, err)
	}
}
