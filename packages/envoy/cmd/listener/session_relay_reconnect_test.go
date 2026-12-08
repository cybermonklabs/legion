package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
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
	// Not parallel: the message must reach the session within 500 ms of the reconnect.
	url := testnats.URL(t)
	hub := testnats.StartProxy(t, url)
	client, err := bus.ConnectOwningStream([]string{hub.URL()}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the listener's main connection through the proxy: %v", err)
	}
	t.Cleanup(client.Close)
	rig := newRelayRigUnownedOn(t, client, url, relayPauseFirst, relayPauseMax)
	rig.relays.setOwned(true)
	sessionID := "ses_relay_main_reconnect_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
	waitFor(t, "the relay's restart to have let go of its turn", func() bool { return len(rig.relays.restarts) == 0 })

	hub.Cut()
	waitFor(t, "the main connection to be down", func() bool { return !client.Connected() })
	logged := len(rig.harness.logs.String())
	since := func() string { return rig.harness.logs.String()[logged:] }
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	// The reconnect ends the pull and the relay restarts: the restart holds its turn
	// (relayRestartLimit) until it returns, so a turn held is a restart under way, and one that
	// failed on the main connection has written its line.
	waitFor(t, "the relay to restart after the session-consumer reconnect", func() bool {
		return len(rig.relays.restarts) == 1 || strings.Contains(since(), interestsUnread)
	})
	infoCtx, cancelInfo := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelInfo()
	if _, err := rig.deps.consumers.consumers.Info(infoCtx, sessionID); err != nil {
		t.Fatalf("the session-consumer connection did not answer after its reconnect: %v", err)
	}
	// The cut holds a while longer, so a restart that fails on the main connection has long
	// failed before it is let back.
	time.Sleep(500 * time.Millisecond)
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
	js, err := direct.JetStream()
	if err != nil {
		t.Fatalf("open JetStream on the test's connection: %v", err)
	}
	second := listenerTestEnvelope(agent, "relay-test-"+id.New())
	if _, err := js.Publish(agent, marshalListenerEnvelope(t, second)); err != nil {
		t.Fatalf("store a message on %s: %v", agent, err)
	}
	back := client.Connection().StatusChanged(natsgo.CONNECTED)
	hub.Restore()
	select {
	case <-back:
	case <-time.After(30 * time.Second):
		t.Fatal("the main connection did not reconnect within 30 s of the proxy's restore")
	}
	reconnectedAt := time.Now()
	frame := standIn.collect(t, 1, 10*time.Second)[0]
	// Read when collect hands the frame on, which is no earlier than its arrival, so the bound
	// below holds a late frame no less than an arrival stamp would.
	took := time.Since(reconnectedAt)
	requireFrames(t, []relayedFrame{frame}, second)
	if took > 500*time.Millisecond {
		t.Fatalf("the session had the message stored during the cut %s after the main connection reconnected, want within 500ms:\n%s", took.Round(time.Millisecond), since())
	}
	t.Logf("the session had the message stored during the cut %s after the main connection reconnected", took.Round(time.Millisecond))
	if strings.Contains(since(), interestsUnread) {
		t.Fatalf("the restart failed reading the session's interests:\n%s", since())
	}
}

// relayPullReadyWriter publishes a marker on the relay's own connection when its real logger
// writes pull-ready. One observer subscription receives that marker and the relay frames in
// wire order, even if the test or the session callback is scheduled much later.
type relayPullReadyWriter struct {
	io.Writer
	ctx       context.Context
	consumers *bus.SessionConsumers
	sessionID string
	marker    string
}

func (w relayPullReadyWriter) Write(line []byte) (int, error) {
	n, err := w.Writer.Write(line)
	if err != nil {
		return n, err
	}
	var record relayLifecycle
	if json.Unmarshal(line, &record) == nil && record.Message == relayPullReadyLine && record.SessionID == w.sessionID {
		if err := w.consumers.Publish(w.ctx, &natsgo.Msg{Subject: w.marker, Data: line}); err != nil {
			return n, err
		}
	}
	return n, nil
}

// A reconnect ends a real pull with its frame still held. The existing stored-row-read gate
// observes run.lost on that run's goroutine and holds the restart. On release, the pull-ready
// marker must precede the successor frame on NATS. The old token must cause no +ACK before a
// successor token proves itself live with +WPI. The frozen relay clock cannot pause or retry.
func TestARelayWhosePullWasLostRetiresItsTokensBeforeItsNextDelivery(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.clock = clocktest.New(time.Unix(0, 0))
	sessionID := "ses_lost_pull_retirement_" + id.New()
	ctx := testwait.Context(t)
	observer := rig.harness.client.Conn
	marker := bus.DeliverSubject("ses_pull_ready_marker_" + id.New())
	order, err := observer.SubscribeSync(bus.DeliverSubject("*"))
	if err != nil {
		t.Fatalf("watch pull-ready and delivery wire order: %v", err)
	}
	t.Cleanup(func() { _ = order.Unsubscribe() })
	acks := watchRelayAcks(t, observer, sessionID)
	rig.relays.logger = logging.NewWithWriter("test", relayPullReadyWriter{
		Writer: rig.harness.logs, ctx: ctx, consumers: rig.deps.consumers.consumers,
		sessionID: sessionID, marker: marker,
	})
	var armed atomic.Bool
	var original atomic.Pointer[relayRun]
	reached := make(chan bool, 1)
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	rig.deps.consumers.afterStoredRowRead = func() {
		if armed.CompareAndSwap(true, false) {
			run := original.Load()
			// The callback runs in this run's restart, so lost has no concurrent reader.
			reached <- run.lost != nil
			select {
			case <-release:
			case <-ctx.Done():
			}
		}
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, func(relayedFrame) []string {
		return []string{relayReplyReceived}
	})
	rig.relays.setOwned(true)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	old := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{old}, held)
	withHeldRelayFrame(t, rig, old, func(frame *relayFrame) { original.Store(frame.run) })
	requireStillPending(t, rig.consumers, sessionID, seq)
	awaitSessionConsumerStored(t, observer, sessionID)
	from := rig.deps.consumers.mark()
	armed.Store(true)
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the held frame's pull: %v", err)
	}
	if !testwait.Receive(t, "the lost pull's restart to reach its stored-row-read gate", reached) {
		t.Fatal("lost-pull control did not retain the original run's ended pull")
	}
	letGo()
	ready := false
	for {
		msg, err := order.NextMsgWithContext(ctx)
		if err != nil {
			t.Fatalf("lost-pull producer ordering: no successor delivery after pull-ready: %v", err)
		}
		if msg.Subject == marker {
			var record relayLifecycle
			if err := json.Unmarshal(msg.Data, &record); err != nil {
				t.Fatalf("decode the real pull-ready marker: %v", err)
			}
			if record.Run == original.Load().id && record.RestartedAt >= from {
				ready = true
			}
			continue
		}
		if msg.Subject != bus.DeliverSubject(sessionID) || msg.Reply == old.msg.Reply {
			continue
		}
		if !ready {
			t.Fatal("lost-pull producer ordering: successor delivery preceded its run's pull-ready restart mark")
		}
		break
	}
	current := awaitLiveRelayFrame(t, standIn, acks, []relayedFrame{old}, held)
	for _, frame := range current {
		withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
			if held.run != original.Load() {
				t.Fatal("lost-pull control replaced the run instead of restarting its lost pull")
			}
		})
		standIn.reply(frame, relayReplyDone)
	}
	awaitAcked(t, rig.consumers, sessionID, seq)
}
