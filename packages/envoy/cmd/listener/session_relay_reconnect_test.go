package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A reconnect of the session-consumer connection costs the sessions this listener relays nothing
// but the restart itself. The pull's request is lost with the connection it was sent on
// (bus.ErrSessionPullReconnected), which says nothing about the session or its consumer, so the
// relay restarts at the session's ack floor at once rather than waiting out the retry backoff its
// run's earlier failures had raised (sessionRelays.relay, relayReconnected).
//
// Before the reconnect, a run's wait doubles to relayRetryMax and starts again from
// relayRetryFirst only when the run's pull last heard the server at least relayRetryMax after its
// restart took the session's lock, which this row's fake clock never reaches. A registration
// under a new epoch cancels the relay's current run (relayCancelNewEpoch) and starts a new one
// (sessionRelays.apply). All three failed restarts happen in the run the epoch-2 registration
// started, so its wait has doubled to 8 s by the reconnect. relayReconnected also starts the
// wait again from relayRetryFirst: without that, a run that had met a few failed restarts would
// cost its session up to relayRetryMax, 30 s, at every later reconnect.
func TestASessionRelayRestartsAtOnceWhenItsPullsConnectionReconnects(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_reconnect_")
	agent := contracts.LegacyAgentSubject(sessionID)

	// Three failed restarts raise this run's retry wait: it waits relayRetryFirst, then 2 s, then
	// 4 s, each on the relay's fake clock, which the row moves to each wait's end, so the wait
	// standing when the reconnect comes is 8 s. Each restart RESETs the consumer, whose held
	// message awaits an ack, and the fault fails that RESET.
	failed := failResets(t, rig, sessionID, 3)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	awaitResetFailure(t, failed)
	retry := fake.Now()
	for i, wait := range []time.Duration{relayRetryFirst, 2 * relayRetryFirst, 4 * relayRetryFirst} {
		retry = retry.Add(wait)
		fake.AwaitArmedAt(t, fmt.Sprintf("the relay's retry %d after its failed RESET", i+1), retry)
		fake.Set(retry)
		if i < 2 {
			awaitResetFailure(t, failed)
		}
	}
	// The fourth restart RESETs the consumer to the floor it read, and the relay pulls it: the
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

// lastPullInbox is the reply subject of the last pull request of consumer that requests holds,
// waiting for the first: a pull's inbox, on which the server holds that pull's subscription.
func lastPullInbox(t *testing.T, consumer string, requests <-chan *natsgo.Msg) string {
	t.Helper()
	inbox := testwait.Receive(t, "a pull request of "+consumer, requests).Reply
	for {
		select {
		case later := <-requests:
			inbox = later.Reply
		default:
			return inbox
		}
	}
}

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
// connection answers is the main one let back. The relay enters its first reconnect wait only once
// the server holds no subscription of the old session-consumer connection on the first pull's
// inbox, so the restart's fence call (bus.SessionConsumers.Fence) reads no request waiting from it
// and holds back no delivery.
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
	sessionID := "ses_relay_main_reconnect_" + id.New()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("session %s names no session consumer", sessionID)
	}
	// The first pull's inbox is the reply subject of its pull request, which the test reads on a
	// connection of its own.
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	requests := make(chan *natsgo.Msg, 16)
	if _, err := direct.ChanSubscribe("$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+consumer, requests); err != nil {
		t.Fatalf("watch the pull requests of %s: %v", consumer, err)
	}
	if err := direct.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watch of %s's pull requests: %v", consumer, err)
	}
	entered := make(chan struct{})
	release := make(chan struct{})
	var held sync.Once
	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id != sessionID {
			return
		}
		if strings.Contains(rig.harness.logs.String(), "session relay lost its NATS connection to read the session's interests") {
			select {
			case waiting <- struct{}{}:
			default:
			}
			return
		}
		held.Do(func() {
			close(entered)
			select {
			case <-release:
			case <-t.Context().Done():
			}
		})
	}
	rig.relays.setOwned(true)
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
	// The session's done reply reaches the relay on the session-consumer connection, and the relay
	// acks the frame with a publish on that connection that waits for no answer (onReply,
	// bus.sessionAck). Until the server holds that ack, the reconnect below can lose the reply or the
	// ack with the connection: the restart then finds the message awaiting an ack and sends it again
	// from the floor, the at-least-once resend a session dedupes, and this row would read that resend
	// in place of the message stored during the cut (#10275's run 50266726028).
	awaitAcked(t, rig.consumers, sessionID, firstSeq)
	waitFor(t, "the relay's restart to have let go of its turn", func() bool { return len(rig.relays.restarts) == 0 })
	inbox := lastPullInbox(t, consumer, requests)
	old := testnats.Subscriptions(t, direct, inbox)
	if len(old) != 1 {
		t.Fatalf("the server lists %v on the first pull's inbox %s, want the one subscription of the session-consumer connection", old, inbox)
	}

	hub.Cut()
	waitFor(t, "the main connection to be down", func() bool { return !client.Connected() })
	logged := len(rig.harness.logs.String())
	since := func() string { return rig.harness.logs.String()[logged:] }
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	testwait.Receive(t, "the relay of session "+sessionID+" to enter its reconnect wait after its pull was lost", entered)
	testwait.Until(t, "the server to hold no subscription of the old connection on the first pull's inbox "+inbox, func() ([]string, bool) {
		subscribed := testnats.Subscriptions(t, direct, inbox)
		return subscribed, !slices.Contains(subscribed, old[0])
	})
	close(release)
	// The restart returns for the main connection's loss before entering this wait, holding
	// neither its turn nor the session's lock.
	testwait.Receive(t, "the relay to wait after its restart lost the main connection", waiting)
	infoCtx, cancelInfo := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancelInfo()
	if _, err := rig.deps.consumers.consumers.Info(infoCtx, sessionID); err != nil {
		t.Fatalf("the session-consumer connection did not answer after its reconnect: %v", err)
	}
	if client.Connection().IsConnected() {
		t.Fatal("the main connection is back while the proxy is cut")
	}
	if strings.Contains(since(), interestsUnread) {
		t.Fatalf("the restart failed reading the session's interests while the main connection was reconnecting, want it waiting for that connection:\n%s", since())
	}
	if held := len(rig.relays.restarts); held != 0 {
		t.Fatalf("the relay holds %d restart turn(s) while waiting for the main connection, want 0:\n%s", held, since())
	}
	testwait.Returns(t, "the session lock to be free while the relay waits for the main connection", func() {
		rig.deps.consumers.locks.lock(sessionID)()
	})

	// Stored while the main connection is down, by a connection of the test's own: only the
	// restart's pull can deliver it.
<<<<<<< conflict 1 of 1
%%%%%%% diff from: rmyollwo 3d2dda5d "fix(dispatch): the check states settler stores SHA-256 heads and drops a settle Postgres refuses for good (INFRA-9323) (#10171)"
\\\\\\\        to: zkwxsnnv ddd8540e "Merge main into infra-6469/infra-8447-handover-delivery"
-	direct := testnats.Connect(t, url)
-	t.Cleanup(direct.Close)
 	js, err := direct.JetStream()
+++++++ snqyzqpo a6c09492 "test(bus): the remote-NATS tests run in a loopback-only sandbox, and bus_test asks no resolver (INFRA-8755) (#10818)"
	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
	js, err := direct.JetStream(testnats.MaxWait(t))
>>>>>>> conflict 1 of 1 ends
	if err != nil {
		t.Fatalf("open JetStream on the test's connection: %v", err)
	}
	second := listenerTestEnvelope(agent, "relay-test-"+id.New())
	if _, err := js.Publish(agent, marshalListenerEnvelope(t, second), natsgo.Context(testwait.Context(t))); err != nil {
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

// A message stored once a session's relay has restarted after an in-place reconnect of the
// session-consumer connection reaches the session before the consumer's ack wait
// (bus.SessionConsumerAckWait, 60 s) has passed, as its first delivery.
//
// The reconnect ends the relay's pull (bus.ErrSessionPullReconnected). The relay keeps the pull
// (relayRun.lost), detaches it on the connection that came back and restarts at the ack floor
// (sessionRelays.restart). nats-server keeps a waiting pull request while its account still has
// interest on the request's reply subject, and hands the next message to the first such request in
// its queue (nats-server v2.15.1 server/consumer.go, nextWaiting). The old connection's
// subscription on the old pull's inbox counts until the server reads that connection's close: the
// detach on the connection that came back removes only the subscription nats.go sent again on
// reconnect. A TCP proxy or load balancer that keeps the server's end of the old connection open
// holds that close off. So the restart after a lost pull first makes the fence call
// (bus.SessionConsumers.Fence): it reads the old request waiting and pauses the consumer until
// L + D past the read, which outlasts that request's expiry, so the server hands the old request
// nothing; the restart then keeps the consumer, nothing awaiting an ack, and once the pause ends
// the message goes to the relay's new pull request, about 35 s after the read and inside the 60 s
// ack wait.
//
// The test puts the session-consumer connection behind such a proxy
// (testnats.Proxy.KeepServerEnds), reconnects that connection in place, and stores a message once
// the relay has sent its first pull request on the new connection, the last act of its restart. It
// asserts that the session is sent that message, as its first delivery, before the ack wait has
// passed; that a message stored after it reaches the session after it; and that the server
// delivered nothing to the old pull's inbox on the connection the proxy kept. It runs in each
// consumer-names mode, since the fresh mode restarts at the floor through a path of its own
// (bus.SessionConsumers.RestartAtFloorAfter's fresh form).
func TestAMessageStoredAfterAnInPlaceReconnectReachesTheSessionAtOnce(t *testing.T) {
	// Not parallel: each consumer-names mode holds its message about 35 s behind the restart's
	// fence, and the old pull request must still stand at the server, inside the 30 s a pull
	// request lasts (bus's sessionPullExpires), when the restart reads the consumer.
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			giveUp := testwait.Context(t)
			url := testnats.URL(t)
			// The session-consumer connection goes through the proxy. The listener's main
			// connection, the test's view of the session consumers, the session's stand-in and the
			// test's reads of the server's subscriptions reach the server directly.
			link := testnats.StartProxy(t, url)
			direct := testnats.Connect(t, url)
			if mode == consumernames.ModeFresh {
				// The fresh mode names each session's consumer through the selection bucket, which
				// the operator's create-bucket makes before a listener in that mode starts.
				if _, err := consumernames.CreateSessionBucket(giveUp, direct, bus.ConnRequester{Conn: direct}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatalf("create the selection bucket: %v", err)
				}
			}
			client := relayRigClient(t, url, bus.WithConsumerNames(mode))
			// The client of the session-consumer connection, through which the test reads the
			// client id the server gave the old connection.
			var consumersClient *bus.Client
			dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
				consumersClient = c
				return nil
			})}
			rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, link.URL(), []bus.ConnectOption{bus.WithConsumerNames(mode)}, dial), url, relayPauseFirst, relayPauseMax, nil)
			rig.relays.setOwned(true)
			sessionID := "ses_relay_inplace_" + id.New()
			agent := contracts.LegacyAgentSubject(sessionID)
			readConsumer := func() *jetstream.ConsumerInfo {
				t.Helper()
				info, err := rig.consumers.Info(giveUp, sessionID)
				if err != nil {
					t.Fatalf("read the consumer of %s: %v", sessionID, err)
				}
				return info
			}
			standIn := startSessionStandIn(t, url, sessionID, answerDone)
			rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
			first, firstSeq := rig.storeEvent(t, agent)
			requireFrames(t, standIn.receive(t, 1), first)
			// The session wrote the first message, so nothing awaits an ack when the relay's
			// restart reads the consumer.
			awaitAcked(t, rig.consumers, sessionID, firstSeq)

			// The relay's pull request for the consumer, sent as the relay started, stands at the
			// server: the old pull request, sent on the old connection and answered on the old
			// pull's inbox.
			before := readConsumer()
			var oldPull testnats.PullRequest
			for _, pull := range link.Traffic().PullRequests {
				if strings.HasSuffix(pull.Subject, "."+before.Name) {
					oldPull = pull
				}
			}
			if oldPull.Conn == 0 {
				t.Fatalf("the proxy of the session-consumer connection read no pull request for consumer %s of session %s", before.Name, sessionID)
			}
			oldInbox := oldPull.Inbox
			oldCID, err := consumersClient.Connection().GetClientID()
			if err != nil {
				t.Fatalf("read the client id of the session-consumer connection: %v", err)
			}

			link.KeepServerEnds()
			read := len(link.Traffic().PullRequests)
			if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect the session-consumer connection in place: %v", err)
			}
			// The store point: the relay's first pull request for the session on the new
			// connection, the last act of its restart, whatever the restart did to the consumer.
			pulls := "$JS.API.CONSUMER.MSG.NEXT." + bus.Stream + "."
			restartPull := testwait.UntilChanged(t, fmt.Sprintf("the relay of session %s to send a pull request on a new session-consumer connection after the in-place reconnect", sessionID), func() (testnats.PullRequest, bool, <-chan struct{}) {
				traffic := link.Traffic()
				later := traffic.PullRequests[read:]
				i := slices.IndexFunc(later, func(pull testnats.PullRequest) bool {
					return pull.Conn != oldPull.Conn && strings.HasPrefix(pull.Subject, pulls)
				})
				if i < 0 {
					return testnats.PullRequest{}, false, traffic.Changed
				}
				return later[i], true, traffic.Changed
			})
			if since := time.Since(oldPull.At); since >= 20*time.Second {
				t.Fatalf("the relay of session %s sent its first pull request after the reconnect, and the test reached its store, %s after the old pull request: at 20 s or more the server may drop the old request at its expiry, 30 s after it was sent, before the message reaches it, so this run cannot show the case it is about", sessionID, since.Round(time.Millisecond))
			}
			t.Logf("the relay's first pull request after the reconnect went on connection %d to %s, %s after the old pull request on connection %d to %s", restartPull.Conn, restartPull.Subject, restartPull.At.Sub(oldPull.At).Round(time.Millisecond), oldPull.Conn, oldPull.Subject)
			subscribed := testnats.Subscriptions(t, direct, oldInbox)
			oldHolds := slices.ContainsFunc(subscribed, func(sub string) bool { return strings.HasSuffix(sub, fmt.Sprintf(" (connection %d)", oldCID)) })
			t.Logf("the server lists the old connection's (connection %d) subscription on the old pull's inbox %s: %t; it lists %v", oldCID, oldInbox, oldHolds, subscribed)
			after := readConsumer()
			if after.Name == before.Name && after.Created.Equal(before.Created) {
				t.Logf("the restart kept the consumer %s, created %s", after.Name, after.Created.Format(time.RFC3339Nano))
			} else {
				t.Logf("the restart replaced the consumer %s, created %s, with %s, created %s", before.Name, before.Created.Format(time.RFC3339Nano), after.Name, after.Created.Format(time.RFC3339Nano))
			}

			// keptToOldInbox counts the stream messages the server sent to the old pull's inbox on
			// the old connection after its client had gone.
			keptToOldInbox := func(traffic testnats.Traffic) int {
				kept := 0
				for _, delivery := range traffic.KeptDeliveries {
					if delivery.Conn == oldPull.Conn && delivery.Inbox == oldInbox {
						kept++
					}
				}
				return kept
			}
			start := time.Now()
			stored, storedSeq := rig.storeEvent(t, agent)
			deadline := start.Add(bus.SessionConsumerAckWait)
			ackWait := time.NewTimer(time.Until(deadline))
			defer ackWait.Stop()
			var frame relayedFrame
			sent, keptLogged := false, false
			for waiting := true; waiting; {
				traffic := link.Traffic()
				if !keptLogged && keptToOldInbox(traffic) > 0 {
					keptLogged = true
					t.Logf("%s after the store the server delivered to the old pull's inbox %s on the kept connection %d; the consumer's NumAckPending is %d", time.Since(start).Round(time.Millisecond), oldInbox, oldPull.Conn, readConsumer().NumAckPending)
				}
				select {
				case frame = <-standIn.frames:
					// A frame that the timer raced, received once the ack wait had passed, is the
					// redelivery the ack wait made, not the message sent before it.
					sent, waiting = time.Now().Before(deadline), false
				case <-traffic.Changed:
				case <-ackWait.C:
					waiting = false
				case <-giveUp.Done():
					t.Fatalf("the shared give-up came while session %s waited for the message stored after the relay's restart", sessionID)
				}
			}
			traffic := link.Traffic()
			kept := keptToOldInbox(traffic)
			t.Logf("the wait ended %s after the store: %d kept deliveries to the old pull's inbox %s on connection %d; the consumer's NumAckPending is %d", time.Since(start).Round(time.Millisecond), kept, oldInbox, oldPull.Conn, readConsumer().NumAckPending)
			t.Logf("the proxy read the pull requests %+v, and the kept deliveries %+v", traffic.PullRequests, traffic.KeptDeliveries)
			if frame.msg != nil {
				t.Logf("the session was sent stream sequence %d (the message stored after the restart is %d) with %s %q", frame.seq, storedSeq, relayHeaderDelivered, frame.msg.Header.Get(relayHeaderDelivered))
			}
			if !sent {
				t.Fatalf("session %s was not sent the message stored after the relay's restart before the consumer's ack wait passed (%s): the server made %d deliveries to the old pull's inbox %s, on the old connection the proxy kept open, where nothing reads them", sessionID, bus.SessionConsumerAckWait, kept, oldInbox)
			}
			if frame.seq != storedSeq {
				t.Fatalf("session %s was sent stream sequence %d first after the relay's restart, want %d, the message stored after it", sessionID, frame.seq, storedSeq)
			}
			if delivered := frame.msg.Header.Get(relayHeaderDelivered); delivered != "1" {
				t.Fatalf("session %s was sent the message stored after the relay's restart with %s %q, want 1, its first delivery", sessionID, relayHeaderDelivered, delivered)
			}
			next, _ := rig.storeEvent(t, agent)
			requireFrames(t, []relayedFrame{frame, standIn.receive(t, 1)[0]}, stored, next)
			if kept := keptToOldInbox(link.Traffic()); kept != 0 {
				t.Fatalf("the server made %d deliveries to the old pull's inbox %s on the old connection the proxy kept open, want none", kept, oldInbox)
			}
		})
	}
}
