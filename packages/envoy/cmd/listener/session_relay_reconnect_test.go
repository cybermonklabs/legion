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

func TestASessionRelayRestartsAtOnceWhenItsPullsConnectionReconnects(t *testing.T) {
	t.Parallel()
	rig, fake, sessionID, standIn, held, floor := sessionWithAHeldFrame(t, "ses_relay_reconnect_")
	agent := contracts.LegacyAgentSubject(sessionID)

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
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	item, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), item)
}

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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // the message must reach the session within 500 ms of the reconnect.
func TestASessionRelayRestartWaitsForTheMainConnectionRatherThanFailingOnIt(t *testing.T) {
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
	if err := direct.FlushWithContext(testnats.Context(t)); err != nil {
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
	testwait.Receive(t, "the relay to wait after its restart lost the main connection", waiting)
	read := func() error {
		infoCtx, cancelInfo := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancelInfo()
		_, err := rig.deps.consumers.consumers.Info(infoCtx, sessionID)
		return err
	}
	err = read()
	for bus.RequestUnsent(err) && bus.Reconnected(testwait.Context(t), err) {
		t.Logf("the premise read was refused unsent while the session-consumer connection reconnected; making it again: %v", err)
		err = read()
	}
	if err != nil {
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

	js, err := direct.JetStream(testnats.MaxWait(t))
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

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // each consumer-names mode holds its message about 35 s behind the restart's fence, and the old pull request must still stand at the server, inside the 30 s a pull request lasts (bus's sessionPullExpires), when the restart reads the consumer.
func TestAMessageStoredAfterAnInPlaceReconnectReachesTheSessionAtOnce(t *testing.T) {
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			giveUp := testwait.Context(t)
			url := testnats.URL(t)
			link := testnats.StartProxy(t, url)
			direct := testnats.Connect(t, url)
			if mode == consumernames.ModeFresh {
				if _, err := consumernames.CreateSessionBucket(giveUp, direct, bus.ConnRequester{Conn: direct}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
					t.Fatalf("create the selection bucket: %v", err)
				}
			}
			client := relayRigClient(t, url, bus.WithConsumerNames(mode))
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
			awaitAcked(t, rig.consumers, sessionID, firstSeq)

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
				t.Logf("the session was sent stream sequence %d (the message stored after the restart is %d) with %s %q", frame.seq, storedSeq, bus.RelayHeaderDelivered, frame.msg.Header.Get(bus.RelayHeaderDelivered))
			}
			if !sent {
				t.Fatalf("session %s was not sent the message stored after the relay's restart before the consumer's ack wait passed (%s): the server made %d deliveries to the old pull's inbox %s, on the old connection the proxy kept open, where nothing reads them", sessionID, bus.SessionConsumerAckWait, kept, oldInbox)
			}
			if frame.seq != storedSeq {
				t.Fatalf("session %s was sent stream sequence %d first after the relay's restart, want %d, the message stored after it", sessionID, frame.seq, storedSeq)
			}
			if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
				t.Fatalf("session %s was sent the message stored after the relay's restart with %s %q, want 1, its first delivery", sessionID, bus.RelayHeaderDelivered, delivered)
			}
			next, _ := rig.storeEvent(t, agent)
			requireFrames(t, []relayedFrame{frame, standIn.receive(t, 1)[0]}, stored, next)
			if kept := keptToOldInbox(link.Traffic()); kept != 0 {
				t.Fatalf("the server made %d deliveries to the old pull's inbox %s on the old connection the proxy kept open, want none", kept, oldInbox)
			}
		})
	}
}
