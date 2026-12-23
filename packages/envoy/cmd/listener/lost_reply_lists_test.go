package main

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const consumerListPrefix = "$JS.API.CONSUMER.LIST."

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

// The relays' list at gaining the durable binding (sessionRelays.listConsumers), whose connection
// was lost, lists again once the connection is back: it holds the session's consumer, so the relay
// that listing starts keeps that consumer with no call of its own (bus.SessionConsumers.KeepListed)
// and pulls it, rather than restarting it at the ack floor (RestartAtFloor), which deletes the
// consumer and creates it again. The row sees that through the consumer's creation time.
func TestARelayListTheDropCutOffListsAgainAndTheRelayKeepsItsConsumer(t *testing.T) {
	t.Parallel()
	rig, hold, url, client := heldReplyListener(t)
	relays, err := startSessionRelays(rig.deps.consumers, rig.harness.config)
	if err != nil {
		t.Fatalf("start the session relays: %v", err)
	}
	t.Cleanup(func() { relays.stop(testwait.Context(t)) })
	const sessionID = "ses_relay_lost_list"
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	name, _ := bus.SessionConsumerName(sessionID)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the server: %v", err)
	}
	before, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the session's consumer: %v", err)
	}

	held := hold.Hold(consumerListPrefix)
	listedAt := rig.deps.consumers.mark()
	answered := make(chan int, 1)
	var listedRun *relayRun
	go func() {
		listed := relays.listConsumers()
		if info := listed[sessionID]; info != nil {
			listedRun = &relayRun{sessionID: sessionID, done: make(chan struct{}), resume: make(chan uint64, 1), listed: info, listedAt: listedAt}
		}
		answered <- len(listed)
	}()
	awaitHeldList(t, held)
	cut := client.Connection()
	cutLife, cutReconnects := bus.CurrentLife(cut), cut.Stats().Reconnects
	hold.Drop()
	if n := testwait.Receive(t, "an answer of the relays' list", answered); listedRun == nil {
		t.Fatalf("the relays' list whose connection the drop cut off came back with %d consumers and not the session's, want it listed again on the new connection", n)
	}

	testwait.Until(t, "the listener's own client to read its connection back (the last read is nats.go's state of it)", func() (string, bool) {
		select {
		case <-cutLife:
		default:
			return "the connection's life before the drop has not ended", false
		}
		now := client.Connection()
		reconnects := now.Stats().Reconnects
		status := now.Status()
		return fmt.Sprintf("status %v, %d reconnect(s) where the connection before the drop had %d", status, reconnects, cutReconnects),
			status == nats.CONNECTED && (now != cut || reconnects > cutReconnects)
	})
	ctx := testwait.Context(t)
	_, pull, outcome := relays.restart(ctx, listedRun)
	if pull == nil {
		t.Fatalf("the relay started from the list did not pull the session's consumer (outcome %d)", outcome)
	}
	pull.Stop()
	after, err := js.ConsumerInfo(bus.Stream, name)
	if err != nil {
		t.Fatalf("read the session's consumer after the relay started: %v", err)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the relay created the session's consumer again (created %s, was %s), want it kept from the list with no call", after.Created, before.Created)
	}
}
