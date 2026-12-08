package main

import (
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reconnect of the session-consumer connection costs the sessions this listener relays nothing
// but the restart itself. The pull's request is dropped with the connection it was sent on
// (bus.ErrSessionPullReconnected), which says nothing about the session or its consumer, so the
// relay restarts at the session's ack floor at once rather than waiting out the retry backoff its
// run's earlier failures had raised (sessionRelays.relay, relayReconnected).
//
// A run's wait only ever doubles, to relayRetryMax, and a registration under a new epoch
// restarts the running relay rather than replacing its run (sessionRelays.registered), so the
// backoff that run had reached is the one the reconnect meets: without this, a run that had met
// a few failed restarts would cost its session 30 s at every later reconnect, which is what the
// fragment pr2404-session-pull-reconnect.yaml and relayReconnected's comment say it does not.
func TestASessionRelayRestartsAtOnceWhenItsPullsConnectionReconnects(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_reconnect_")
	agent := contracts.LegacyAgentSubject(sessionID)

	// Three failed restarts raise this run's retry wait: it waits relayRetryFirst, then 2 s, then
	// 4 s, each on the relay's fake clock, which the row moves to each wait's end, so the wait
	// standing when the reconnect comes is 8 s.
	failed := failCreates(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitCreateFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed create", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitCreateFailure(t, failed)
		}
	}
	// The fourth restart creates the consumer at the floor it read, and the relay pulls it: the
	// message the session was holding comes again, and the session writes it this time, so the
	// consumer's floor covers it and the restart after the reconnect sends it no third time.
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	// The fake clock does not move from here on, so only a restart that waits out no retry
	// backoff delivers the next message: one that waited the 8 s its earlier failures had raised,
	// or even relayRetryFirst, would wait on the fake for good.
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	item, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), item)
}

// interestsUnread is the line a relay restart writes when it could not read the session's stored
// topics (sessionRelays.storedFilter).
const interestsUnread = "session relay could not read the session's interests"

// The restart a reconnect of the session-consumer connection starts waits for the main
// connection, the one the session's stored topics are read through, when that one is still
// reconnecting: the two connections reconnect on their own, so the session-consumer one can be
// back first, and a read sent on a connection that is reconnecting fails at once, the reconnect
// buffer being off. Failed, the restart cost the session a retry backoff, 1 s or more, for a main
// connection that was back a moment later (sessionRelays.storedFilter).
//
// The test owns the order: the main connection goes through a proxy it cuts, which refuses every
// reconnect until it is restored, and the session-consumer connection, straight to the server,
// reconnects while the cut holds. Only once the restart is under way and the session-consumer
// connection answers is the main one let back.
func TestASessionRelayRestartWaitsForTheMainConnectionRatherThanFailingOnIt(t *testing.T) {
	// Not parallel: the blocked-read barrier inspects this process's relay goroutines.
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, heldClient(t, bus.WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect the listener's main connection through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	rig.relays.setOwned(true)
	sessionID := "ses_relay_main_reconnect_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), first)
	testwait.Until(t, "the relay's restart to have let go of its turn", func() (int, bool) {
		turns := len(rig.relays.restarts)
		return turns, turns == 0
	})

	hub.Cut()
	testwait.Until(t, "the main connection to be down", func() (bool, bool) {
		connected := client.Connected()
		return connected, !connected
	})
	logged := len(rig.harness.logs.String())
	since := func() string { return rig.harness.logs.String()[logged:] }
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	// The reconnect ends the pull and the relay restarts: the restart holds its turn
	// (relayRestartLimit) until it returns, so a turn held is a restart under way, and one that
	// failed on the main connection has written its line.
	testwait.Until(t, "the relay to restart after the session-consumer reconnect", func() (string, bool) {
		logs := since()
		return logs, len(rig.relays.restarts) == 1 || strings.Contains(logs, interestsUnread)
	})
	if _, err := rig.deps.consumers.consumers.Info(testwait.Context(t), sessionID); err != nil {
		t.Fatalf("the session-consumer connection did not answer after its reconnect: %v", err)
	}
	// A parked storedFilter inside awaitConnected has reached the main-connection read, not
	// merely taken the restart's turn. A failed read also ends the wait so its assertion below
	// reports the failure rather than waiting for the successful branch.
	testwait.Until(t, "the restart's stored-topic read to wait for the cut main connection", func() (string, bool) {
		if logs := since(); strings.Contains(logs, interestsUnread) {
			return logs, true
		}
		for _, trace := range goroutinetest.Traces() {
			header, _, _ := strings.Cut(trace, "\n")
			if strings.Contains(header, "[select") &&
				strings.Contains(trace, ".(*sessionRelays).storedFilter(") &&
				strings.Contains(trace, "/bus.awaitConnected(") {
				return trace, true
			}
		}
		return "no relay stored-topic read is waiting for the connection", false
	})
	if client.Connected() {
		t.Fatal("the main connection is back while the proxy is cut")
	}
	if strings.Contains(since(), interestsUnread) {
		t.Fatalf("the restart failed reading the session's interests while the main connection was reconnecting, want it waiting for that connection:\n%s", since())
	}
	if len(rig.relays.restarts) != 1 {
		t.Fatalf("the restart is no longer under way while the main connection is down:\n%s", since())
	}

	// Stored while the main connection is down, by a connection of the test's own: only the
	// restart's pull can deliver it.
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream on the test's connection: %v", err)
	}
	second := listenerTestEnvelope(agent, "relay-test-"+id.New())
	if _, err := js.Publish(agent, marshalListenerEnvelope(t, second)); err != nil {
		t.Fatalf("store a message on %s: %v", agent, err)
	}
	back := client.Connection().StatusChanged(natsgo.CONNECTED)
	hub.Restore()
	// nats.go waits its ReconnectWait (1 s, bus's connect.go) between dials of a connection that
	// is reconnecting; the row ends that wait so the main connection dials the restored proxy now.
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatalf("have nats.go reconnect the main connection: %v", err)
	}
	testwait.Receive(t, "the main connection to reconnect after the proxy's restore", back)
	// Nothing advances the retry clock, so even relayRetryFirst would prevent this exact
	// frame from arriving. Receipt without any advance proves the restart took no backoff.
	retryAt := fake.Now()
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, second)
	if at := fake.Now(); !at.Equal(retryAt) {
		t.Fatalf("the session needed the retry clock to move from %s to %s before receiving the message stored during the cut, want no retry advance:\n%s", retryAt, at, since())
	}
	if strings.Contains(since(), interestsUnread) {
		t.Fatalf("the restart failed reading the session's interests:\n%s", since())
	}
}
