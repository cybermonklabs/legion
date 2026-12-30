package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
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
	requireFrames(t, standIn.receive(t, 1), held)
	awaitAckState(t, rig.consumers, sessionID, 0, floor+1)

	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
	item, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), item)
}

const interestsUnread = "session relay could not read the session's interests"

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
	waiting := make(chan struct{}, 1)
	rig.relays.beforeReconnectWait = func(id string) {
		if id == sessionID && strings.Contains(rig.harness.logs.String(), "session relay lost its NATS connection to read the session's interests") {
			select {
			case waiting <- struct{}{}:
			default:
			}
		}
	}
	rig.relays.setOwned(true)
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	first, firstSeq := rig.storeEvent(t, agent)
	requireFrames(t, standIn.collect(t, 1, 10*time.Second), first)
	awaitAcked(t, rig.consumers, sessionID, firstSeq)
	waitFor(t, "the relay's restart to have let go of its turn", func() bool { return len(rig.relays.restarts) == 0 })

	hub.Cut()
	waitFor(t, "the main connection to be down", func() bool { return !client.Connected() })
	logged := len(rig.harness.logs.String())
	since := func() string { return rig.harness.logs.String()[logged:] }
	if err := rig.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the session-consumer connection in place: %v", err)
	}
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

	direct := testnats.Connect(t, url)
	t.Cleanup(direct.Close)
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
//nolint:paralleltest // a run whose restart keeps the consumer with the old pull request waiting (bus.SessionConsumers.RestartAtFloor) waits out bus.SessionConsumerAckWait (60 s) for each consumer-names mode, and the old pull request must still stand at the server, inside the 30 s a pull request lasts (bus's sessionPullExpires), when the test stores its message.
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

func TestRelayRestartsKeepTheConsumerOfASessionWithAnUnconfirmedMessage(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	client := relayRigClient(t, url)
	var consumersClient *bus.Client
	dial := []bus.ConnectOption{bus.WithStartCheck(func(c *bus.Client) error {
		consumersClient = c
		return nil
	})}
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, client, url, url, nil, dial), url, relayPauseFirst, relayPauseMax, nil)
	rig.relays.setOwned(true)
	sessionID := "ses_relay_unconfirmed_" + id.New()
	standIn := startSessionStandIn(t, url, sessionID, answerReceived)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-0"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	last := standIn.receive(t, 1)
	requireFrames(t, last, held)
	readConsumer := func() *jetstream.ConsumerInfo {
		t.Helper()
		info, err := rig.consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Fatalf("read the consumer of %s: %v", sessionID, err)
		}
		return info
	}
	created := readConsumer().Created
	for round := range 3 {
		for _, restart := range []struct {
			cause string
			begin func()
		}{
			{"the session registered a new epoch", func() {
				rig.subscribe(t, consumerRegistration(sessionID, fmt.Sprintf("epoch-%d", round+1)))
			}},
			{"the server closed the listener's connection", func() {
				cid, err := consumersClient.Connection().GetClientID()
				if err != nil {
					t.Fatalf("read the client id of the session-consumer connection: %v", err)
				}
				srv.CloseConnection(t, cid)
			}},
		} {
			testwait.Until(t, "a pull request of the relay to wait at the server", func() (string, bool) {
				info := readConsumer()
				return fmt.Sprintf("NumWaiting %d, NumAckPending %d", info.NumWaiting, info.NumAckPending), info.NumWaiting > 0 && info.NumAckPending == 1
			})
			restart.begin()
			last = standIn.receive(t, 1)
			requireFrames(t, last, held)
			if delivered := last[0].msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
				t.Fatalf("round %d, after %s: the unconfirmed message came with %s %q, want 1", round, restart.cause, bus.RelayHeaderDelivered, delivered)
			}
			if now := readConsumer().Created; !now.Equal(created) {
				t.Fatalf("round %d, after %s: the consumer created at %s was created again at %s", round, restart.cause, created, now)
			}
		}
	}
	refused := time.Now()
	standIn.reply(last[0], bus.RelayReplyNak)
	last = standIn.receive(t, 1)
	requireFrames(t, last, held)
	if waited, longest := time.Since(refused), 5*time.Second; waited > longest {
		t.Fatalf("the first refusal after six restarts brought the message back after %s, want about %s, the first delay, and at most %s", waited, relayNakDelay, longest)
	}
	if delivered := last[0].msg.Header.Get(bus.RelayHeaderDelivered); delivered != "2" {
		t.Fatalf("the refused message came back with %s %q, want 2", bus.RelayHeaderDelivered, delivered)
	}
	standIn.reply(last[0], bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, heldSeq)
}

func pullAsAnEndedListener(t *testing.T, rig *relayRig, sessionID string, seq uint64) bus.SessionMessage {
	t.Helper()
	msg, err := pulledByAnEndedListener(testwait.Context(t), rig, sessionID, seq)
	if err != nil {
		t.Fatal(err)
	}
	return msg
}

func pulledByAnEndedListener(ctx context.Context, rig *relayRig, sessionID string, seq uint64) (bus.SessionMessage, error) {
	info, err := rig.consumers.Info(ctx, sessionID)
	if err != nil {
		return bus.SessionMessage{}, fmt.Errorf("read the consumer of %s: %w", sessionID, err)
	}
	ended, err := rig.consumers.Pull(ctx, sessionID, info.Name)
	if err != nil {
		return bus.SessionMessage{}, fmt.Errorf("pull as the listener that ends: %w", err)
	}
	defer ended.Stop()
	msg, err := ended.Next(ctx)
	if err != nil || msg.StreamSeq != seq {
		return bus.SessionMessage{}, fmt.Errorf("the ending listener pulled %d, %w; want %d", msg.StreamSeq, err, seq)
	}
	return msg, nil
}

func TestAMessageAnEndedListenerPulledDuringTheRestartComesAsAFirstDelivery(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_pulled_during_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	late := listenerTestEnvelope(topic, "relay-test-late")
	lateData := marshalListenerEnvelope(t, late)
	var pulled sync.Once
	rig.deps.consumers.consumers.SetRequeueFault(func() bool {
		pulled.Do(func() {
			ack, err := rig.harness.client.JS().Publish(topic, lateData)
			if err == nil {
				_, err = pulledByAnEndedListener(testwait.Context(t), rig, sessionID, ack.Sequence)
			}
			if err != nil {
				t.Error(err)
			}
		})
		return false
	})
	rig.relays.setOwned(true)
	frames := standIn.receive(t, 2)
	requireFrames(t, frames, held, late)
	for _, frame := range frames {
		if delivered := frame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Errorf("the message at %d, which no session was shown, came with %s %q, want 1", frame.seq, bus.RelayHeaderDelivered, delivered)
		}
	}
}

func TestACopyFromAConsumerMadeAgainUnderARunningPullCountsFromOne(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, []bus.ConnectOption{bus.WithPullExpires(time.Second)}), url, relayPauseFirst, relayPauseMax, nil)
	sessionID := "ses_relay_made_again_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerReceived)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	var restarted sync.Once
	rig.deps.consumers.consumers.SetBeforeNextPull(func(string) {
		restarted.Do(func() {
			start, err := rig.consumers.RestartAtFloor(testwait.Context(t), sessionID, []string{topic, "notifications.github.example.repository.pr.1"})
			if err != nil || !start.Created {
				t.Errorf("another listener's restart with a changed filter = %+v, %v; want the consumer made again", start, err)
			}
		})
	})
	rig.relays.setOwned(true)
	for copies := range 2 {
		frames := standIn.receive(t, 1)
		requireFrames(t, frames, held)
		if delivered := frames[0].msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
			t.Fatalf("copy %d of the message, the first of its consumer, came with %s %q, want 1", copies+1, bus.RelayHeaderDelivered, delivered)
		}
	}
}

func TestARelayRestartsAgainWhenTheServerPutNoUnconfirmedMessageBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_put_back_late_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { return asked.Add(1) == 1 })
	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the message back, want 2: the first put nothing back, so only a second brings the message before the ack wait of %s has passed", times, bus.SessionConsumerAckWait)
	}
}

func TestARelayRestartsAgainWhenTheServerPutOnlySomeUnconfirmedMessagesBack(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_put_back_some_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	missing, missingSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, missingSeq)
	returned, returnedSeq := rig.storeEvent(t, topic)
	if err := pullAsAnEndedListener(t, rig, sessionID, returnedSeq).NakWithDelay(0); err != nil {
		t.Fatalf("return the message at %d: %v", returnedSeq, err)
	}
	newer, _ := rig.storeEvent(t, topic)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { return asked.Add(1) == 1 })
	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 3), missing, returned, newer)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want 2: the first left one of them out", times)
	}
}

type heldFirstRequest struct {
	once            sync.Once
	asking, resumed chan struct{}
}

func (h *heldFirstRequest) BeforeRequest(context.Context, bus.PullRequest) {
	h.once.Do(func() {
		close(h.asking)
		<-h.resumed
	})
}

func (*heldFirstRequest) RequestSent(bus.PullRequest, error) {}

func TestARelayRestartsAgainWhereAnUnconfirmedMessageIsConfirmedMeanwhile(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_confirmed_meanwhile_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	_, confirmedSeq := rig.storeEvent(t, topic)
	confirmed := pullAsAnEndedListener(t, rig, sessionID, confirmedSeq)
	held, heldSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	request := &heldFirstRequest{asking: make(chan struct{}), resumed: make(chan struct{})}
	resume := sync.OnceFunc(func() { close(request.resumed) })
	t.Cleanup(resume)
	rig.deps.consumers.consumers.SetPullObserver(request)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { asked.Add(1); return false })
	rig.relays.setOwned(true)

	testwait.Receive(t, "the relay's first pull request after its restart", request.asking)
	if err := confirmed.Ack(); err != nil {
		t.Fatalf("confirm the message at %d: %v", confirmedSeq, err)
	}
	awaitAckState(t, rig.consumers, sessionID, 1, confirmedSeq)
	resume()
	requireFrames(t, standIn.receive(t, 1), held)
	if times := asked.Load(); times != 2 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want twice: the server does not say which of the two was confirmed", times)
	}
}

func TestARelayThatCannotAskWhatIsMissingCountsEachMessageThatDidNotCome(t *testing.T) {
	t.Parallel()
	const unread = "session relay could not read how many of the unconfirmed messages its restart had the server put back are missing, so it counts each one that did not come"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	start := bus.SessionConsumerStart{Name: "s-never-created", Requeued: 3}
	stopped, stop := context.WithCancel(testwait.Context(t))
	stop()
	for _, row := range []struct {
		name  string
		ctx   context.Context
		lines int
	}{
		{name: "the relay stops", ctx: stopped},
		{name: "the server does not know the consumer", ctx: testwait.Context(t), lines: 1},
	} {
		if missing := rig.relays.notReturned(row.ctx, "ses_relay_not_counted", start, []uint64{7}); missing != 2 {
			t.Errorf("%s: %d of three messages count as missing, want the two that did not come", row.name, missing)
		}
		if lines := linesIn(rig.harness.logs.String(), unread, map[string]any{"session_id": "ses_relay_not_counted"}); len(lines) != row.lines {
			t.Errorf("%s: the relay logged %d lines that it could not ask, want %d", row.name, len(lines), row.lines)
		}
	}
}

func TestARelayRestartsOnceWhereAnUnconfirmedMessageArrivesSlowly(t *testing.T) {
	t.Parallel()
	const size = 256 << 10
	url := testnats.URL(t)
	slow := testnats.StartProxy(t, url, testnats.ProxyRate(2*size))
	rig := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, slow.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, nil)
	sessionID := "ses_relay_slow_arrival_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	topic := contracts.LegacyAgentSubject(sessionID)
	first, firstSeq := rig.storeEvent(t, topic)
	pullAsAnEndedListener(t, rig, sessionID, firstSeq)
	large := listenerTestEnvelope(topic, "relay-test-large")
	ack, err := rig.harness.client.JS().Publish(topic, append(marshalListenerEnvelope(t, large), strings.Repeat(" ", size)...))
	if err != nil {
		t.Fatalf("store the large message: %v", err)
	}
	pullAsAnEndedListener(t, rig, sessionID, ack.Sequence)
	var asked atomic.Int32
	rig.deps.consumers.consumers.SetRequeueFault(func() bool { asked.Add(1); return false })
	rig.relays.setOwned(true)
	requireFrames(t, standIn.receive(t, 2), first, large)
	if times := asked.Load(); times != 1 {
		t.Fatalf("the relay asked the server %d times to put the messages back, want once: the second was on its way", times)
	}
}

func TestAMessageAnEndedListenerPulledAndNeverSentComesAsAFirstDelivery(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	sessionID := "ses_relay_never_sent_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	held, heldSeq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	pullAsAnEndedListener(t, rig, sessionID, heldSeq)
	rig.relays.setOwned(true)
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, held)
	if delivered := frames[0].msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
		t.Fatalf("the message the session was never shown came with %s %q, want 1: a session passes over a side question that comes with more", bus.RelayHeaderDelivered, delivered)
	}
	awaitAcked(t, rig.consumers, sessionID, heldSeq)
}
