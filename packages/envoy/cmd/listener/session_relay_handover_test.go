package main

import (
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const handOverPullExpires = 10 * time.Second

// handOverListener is one of two listeners of one machine id on one account, as a rolling
// deploy's two tasks are, whose session-consumer connection goes through a proxy of its own (link),
// and the client of that connection (consumersClient), through which a test reads the client id
// the server gave it.
type handOverListener struct {
	*relayRig
	link            *testnats.Proxy
	consumersClient *bus.Client
}

// startHandOverListener starts a listener of the machine id the relay rigs share, on the server
// at url, its relays unowned until the test hands it the durable binding. name names its
// session-consumer connection.
func startHandOverListener(t *testing.T, url, name string) *handOverListener {
	t.Helper()
	listener := &handOverListener{link: testnats.StartProxy(t, url)}
	dial := []bus.ConnectOption{bus.WithName(name), bus.WithPullExpires(handOverPullExpires), bus.WithStartCheck(func(c *bus.Client) error {
		listener.consumersClient = c
		return nil
	})}
	listener.relayRig = relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, listener.link.URL(), nil, dial), url, relayPauseFirst, relayPauseMax, nil)
	return listener
}

// pullsOf is each pull request the proxy of l read for consumer, from the index from on.
func (l *handOverListener) pullsOf(consumer string, from int) ([]testnats.PullRequest, <-chan struct{}) {
	traffic := l.link.Traffic()
	var pulls []testnats.PullRequest
	for _, pull := range traffic.PullRequests[min(from, len(traffic.PullRequests)):] {
		if strings.HasSuffix(pull.Subject, "."+consumer) {
			pulls = append(pulls, pull)
		}
	}
	return pulls, traffic.Changed
}

// awaitPull waits for the first pull request for consumer the proxy of l reads at index from or
// later whose connection keep says to take.
func (l *handOverListener) awaitPull(t *testing.T, what, consumer string, from int, keep func(testnats.PullRequest) bool) testnats.PullRequest {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (testnats.PullRequest, bool, <-chan struct{}) {
		pulls, changed := l.pullsOf(consumer, from)
		for _, pull := range pulls {
			if keep(pull) {
				return pull, true, changed
			}
		}
		return testnats.PullRequest{}, false, changed
	})
}

// awaitSessionOn waits for the session cache of l to hold sessionID on consumer delivery and
// on l's machine, so a gain of the durable binding starts its relay.
func (l *handOverListener) awaitSessionOn(t *testing.T, sessionID string) {
	t.Helper()
	testwait.Until(t, "the session cache of the listener the session moves to to hold "+sessionID+" on consumer delivery", func() (string, bool) {
		entry, err := l.harness.sessions.Get(sessionID)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == l.relays.machineID
	})
}

// keptTo counts the stream messages the server sent to inbox on the server's end of connection
// conn that the proxy kept once its client had gone (testnats.Proxy.KeepServerEnds).
func keptTo(traffic testnats.Traffic, conn int, inbox string) int {
	kept := 0
	for _, delivery := range traffic.KeptDeliveries {
		if delivery.Conn == conn && delivery.Inbox == inbox {
			kept++
		}
	}
	return kept
}

// handOverMessagesLate is the assertion of TestAHandOverOfAPullLostToAnInPlaceReconnectLeavesNoMessageToTheAckWait
// that the message given back and the message stored after the next owner's restart reached that
// owner's session before the rig's ack wait passed.
const handOverMessagesLate = "were not both sent to the next owner's session before the rig's ack wait passed"

// After an in-place reconnect of a relay's session-consumer connection, the relay run that loses
// its session before its own restart hands its lost pull over (sessionRelays.handOver), and then
// neither the message it gives back nor a message stored once the next owner's restart has ended
// waits out the consumer's ack wait: both reach the next owner's session before the rig's ack wait
// passes, in store order, the stored one as its first delivery, and the server sends no stream
// message to the old pull request's inbox on the old connection.
//
// The old listener's session-consumer connection goes through a proxy that keeps the server's end
// of a connection whose client goes (testnats.Proxy.KeepServerEnds), so the server holds the old
// connection's subscription on the old pull's inbox, and with it the old pull request, until that
// request's life ends: L, which both listeners' session-consumer connections shorten to
// handOverPullExpires, 10 s (bus.WithPullExpires). The next owner is a second listener of the same
// machine id, which takes the durable binding while the test holds its session lock: its listing,
// made then, reads nothing awaiting an ack, and its relay waits for that lock before its first
// restart. The old relay then delivers one message the session receives and does not acknowledge,
// and its connection reconnects in place; the test holds the run just before it waits for its
// connection (sessionRelays.beforeReconnectWait), takes the old listener's binding away, which
// cancels the run, and lets it go: the run hands its lost pull over at the event handOverBegins
// names, inside the old request's life. Once the old listener has written its hand-over line, the
// test lets the next owner's restart take the lock, and stores a message once that owner's first
// pull request reaches the server, the last act of its restart.
//
// The rig's ack wait is the consumers' bus.SessionConsumerAckWait, 60 s, above L + D + 1 s and the
// slowest confirmation of a fence (10 + 5 + 1 + 1.9 s), counted from the hand-over's start. The
// count is of the deliveries the proxy read on the old connection's kept server end to the old
// pull's inbox, from the hand-over until both messages reach the next owner or the ack wait passes.
//
// The control is sessionRelays.resetHandedOver answering not ok at once, so the hand-over naks in
// place of its fence and RESET: the server sends the message given back to the old pull request,
// which still waits, and the row fails at its count of the deliveries to the old pull's inbox.
//
//nolint:paralleltest // a run that gives the message back to the old pull request waits out the consumer's ack wait, 60 s, and the old request must still stand at the server, inside the 10 s a pull request of the rig lasts (handOverPullExpires), when the run hands it over.
func TestAHandOverOfAPullLostToAnInPlaceReconnectLeavesNoMessageToTheAckWait(t *testing.T) {
	url := testnats.URL(t)
	direct := testnats.Connect(t, url)
	old := startHandOverListener(t, url, "old-owner-session-consumers")
	next := startHandOverListener(t, url, "next-owner-session-consumers")
	sessionID := "ses_relay_handover_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	consumer := fixedConsumerName(t, sessionID)

	// The old relay waits no receipt out: the session answers the message it holds unacknowledged
	// as received, and the run must not pause on it before its connection reconnects.
	old.relays.receiptWait = time.Hour
	var holdRun atomic.Bool
	runWaits, letRunGo := make(chan struct{}, 1), make(chan struct{})
	old.relays.beforeReconnectWait = func(id string) {
		if id != sessionID || !holdRun.Load() {
			return
		}
		select {
		case runWaits <- struct{}{}:
		default:
		}
		<-letRunGo
	}
	handOverBegan := make(chan time.Time, 1)
	old.relays.handOverBegins = func(id string, _ relayCancelReason) {
		if id == sessionID {
			select {
			case handOverBegan <- time.Now():
			default:
			}
		}
	}
	var heldFromOld atomic.Bool
	standIn := startSessionStandIn(t, url, sessionID, func(frame relayedFrame) []string {
		if heldFromOld.Load() && frame.listener() == old.relays.inbox {
			return []string{bus.RelayReplyReceived}
		}
		return answerDone(frame)
	})
	old.relays.setOwned(true)
	old.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	settled, settledSeq := old.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), settled)
	awaitAcked(t, old.consumers, sessionID, settledSeq)
	oldPull := old.awaitPull(t, "the old relay's pull request", consumer, 0, func(testnats.PullRequest) bool { return true })
	oldInbox := oldPull.Inbox
	oldCID, err := old.consumersClient.Connection().GetClientID()
	if err != nil {
		t.Fatalf("read the client id of the old session-consumer connection: %v", err)
	}

	// The next owner lists the consumer as it gains the binding, and its relay waits for the
	// session's lock, which the test holds, before its first restart.
	next.awaitSessionOn(t, sessionID)
	unlockNext := next.deps.consumers.locks.lock(sessionID)
	next.relays.setOwned(true)
	awaitLockUsers(t, &next.deps.consumers.locks, sessionID, 2)

	heldFromOld.Store(true)
	given, givenSeq := old.storeEvent(t, agent)
	if frame := standIn.receive(t, 1)[0]; frame.seq != givenSeq || frame.listener() != old.relays.inbox {
		t.Fatalf("the session was sent stream sequence %d by %s, want %d by the old relay", frame.seq, frame.listener(), givenSeq)
	}
	awaitAckState(t, old.consumers, sessionID, 1, settledSeq)
	// The old pull request is the last one the old relay sent before the reconnect.
	if pulls, _ := old.pullsOf(consumer, 0); len(pulls) > 0 {
		oldPull = pulls[len(pulls)-1]
	}
	oldInbox = oldPull.Inbox

	old.link.KeepServerEnds()
	holdRun.Store(true)
	if err := old.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the old session-consumer connection in place: %v", err)
	}
	testwait.Receive(t, "the old relay's run to wait for its connection after the in-place reconnect, before its restart", runWaits)
	old.relays.setOwned(false)
	close(letRunGo)
	handOverAt := testwait.Receive(t, "the old relay's run to begin its hand-over", handOverBegan)
	if since, latest := handOverAt.Sub(oldPull.At), handOverPullExpires*2/3; since >= latest {
		t.Fatalf("the old relay's run began its hand-over %s after the old pull request: at %s or more the server may drop the old request at its expiry, %s after it was sent, before a message reaches it, so this run cannot show the case it is about", since.Round(time.Millisecond), latest.Round(time.Millisecond), handOverPullExpires)
	}
	subscribed := testnats.Subscriptions(t, direct, oldInbox)
	t.Logf("the hand-over began %s after the old pull request; at it the server lists the old connection's (connection %d) subscription on the old pull's inbox %s: %t; it lists %v",
		handOverAt.Sub(oldPull.At).Round(time.Millisecond), oldCID, oldInbox, slices.ContainsFunc(subscribed, func(sub string) bool { return strings.HasSuffix(sub, fmt.Sprintf(" (connection %d)", oldCID)) }), subscribed)
	awaitLogLine(t, old.relayRig, "session relay stopped;")
	t.Logf("the old relay's hand-over line: %v", handOverLineNaming(t, old.harness.logs.String(), sessionID))

	nextPulls := len(next.link.Traffic().PullRequests)
	unlockNext()
	nextPull := next.awaitPull(t, "the next owner's first pull request, the last act of its restart", consumer, nextPulls, func(testnats.PullRequest) bool { return true })
	subscribed = testnats.Subscriptions(t, direct, oldInbox)
	t.Logf("the next owner's restart ended %s after the hand-over began; the server lists the old connection's subscription on the old pull's inbox: %t",
		nextPull.At.Sub(handOverAt).Round(time.Millisecond), slices.ContainsFunc(subscribed, func(sub string) bool { return strings.HasSuffix(sub, fmt.Sprintf(" (connection %d)", oldCID)) }))
	stored, storedSeq := old.storeEvent(t, agent)

	info, err := old.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	ackWait := info.Config.AckWait
	deadline := handOverAt.Add(ackWait)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	giveUp := testwait.Context(t)
	var got []relayedFrame
	for waiting := true; waiting; {
		traffic := old.link.Traffic()
		select {
		case frame := <-standIn.frames:
			if frame.listener() != next.relays.inbox || time.Now().After(deadline) {
				continue
			}
			got = append(got, frame)
			waiting = !slices.ContainsFunc(got, func(f relayedFrame) bool { return f.seq == givenSeq }) ||
				!slices.ContainsFunc(got, func(f relayedFrame) bool { return f.seq == storedSeq })
		case <-traffic.Changed:
		case <-timer.C:
			waiting = false
		case <-giveUp.Done():
			t.Fatalf("the shared give-up came while session %s waited for the next owner's frames", sessionID)
		}
	}
	kept := keptTo(old.link.Traffic(), oldPull.Conn, oldInbox)
	t.Logf("the proxy counted %d deliveries of stream messages to the old pull's inbox %s on the old connection %d; the next owner was sent %v within the rig's ack wait of %s from the hand-over",
		kept, oldInbox, oldPull.Conn, frameEvents(got), ackWait)
	var givenFrame, storedFrame *relayedFrame
	for i := range got {
		switch got[i].seq {
		case givenSeq:
			givenFrame = firstFrame(givenFrame, &got[i])
		case storedSeq:
			storedFrame = firstFrame(storedFrame, &got[i])
		}
	}
	if givenFrame == nil || storedFrame == nil {
		t.Fatalf("the message given back (%d) and the one stored after the next owner's restart (%d) %s (%s from the hand-over): the next owner was sent %v, and the proxy counted %d deliveries to the old pull's inbox on the old connection",
			givenSeq, storedSeq, handOverMessagesLate, ackWait, frameEvents(got), kept)
	}
	requireFrames(t, []relayedFrame{*givenFrame, *storedFrame}, given, stored)
	if delivered := storedFrame.msg.Header.Get(bus.RelayHeaderDelivered); delivered != "1" {
		t.Fatalf("the message stored after the next owner's restart was sent with %s %q, want 1, its first delivery", bus.RelayHeaderDelivered, delivered)
	}
	if kept != 0 {
		t.Fatalf("the proxy counted %d deliveries of stream messages to the old pull's inbox %s on the old connection, want none", kept, oldInbox)
	}
}

// firstFrame is first where it is set, else next: the first frame of a message, a later one being
// a redelivery.
func firstFrame(first, next *relayedFrame) *relayedFrame {
	if first != nil {
		return first
	}
	return next
}

// twoRelaysDeleted is the assertion of TestTwoRelaysOfOneSessionDeleteNoConsumerUnderEachOtherAcrossAnInPlaceReconnect
// that the two relays sent no consumer delete during their overlap.
const twoRelaysDeleted = "consumer deletes during their overlap, want none"

// Two relays of one session run at once, as during a move between listeners, after the session has
// acked every message, and one relay's session-consumer connection reconnects in place, so that
// relay's pull is lost and its restart after a lost pull runs while the other relay's pull request
// is live and waiting. Neither relay deletes the session's consumer during the overlap, and a
// message stored once that restart has ended reaches the session before the rig's ack wait passes.
//
// Each listener's session-consumer connection goes through a proxy of its own; the first one's
// keeps the server's end of a connection whose client goes (testnats.Proxy.KeepServerEnds), so the
// server still holds the lost pull's request through the old connection's subscription. Both
// listeners, of the same machine id, take the durable binding while no pull request waits on the
// session's consumer, and each relay's first restart waits on its listener's session lock until
// both listings are made. Each first restart then keeps the consumer its listing read with no
// consumer call (bus.SessionConsumers.KeepListed), so the one restart that runs under the other
// relay's live pull request is the one after the reconnect. The reconnect comes once the server
// reports both relays' pull requests waiting: the proxy records a pull request as it reads it,
// before the server holds it. The deletes are counted from the JetStream API requests on the
// server: a subscription of the test's own on the consumer's delete subject, from before the relays
// take the binding until the message reaches the session. The store point is the first relay's
// first pull request on a new connection after the reconnect, the last act of its restart. Both
// listeners' session-consumer connections shorten L, the expiry of each pull request, to
// handOverPullExpires, 10 s (bus.WithPullExpires). The rig's ack wait is the consumers'
// bus.SessionConsumerAckWait, 60 s, above L + D + 1 s and the slowest confirmation of a fence
// (10 + 5 + 1 + 1.9 s).
//
// The control is bus.SessionConsumers.RestartAtFloor deleting the consumer and creating it again
// at its ack floor wherever its read reports a pull request waiting: the restart after the lost
// pull deletes the consumer under the second relay's live pull request, and the row fails at its
// count of the deletes.
//
//nolint:paralleltest // a fence of a waiting request holds the session's messages about 18 s, L + D + 1 s and the slowest confirmation of a fence with the rig's L (handOverPullExpires).
func TestTwoRelaysOfOneSessionDeleteNoConsumerUnderEachOtherAcrossAnInPlaceReconnect(t *testing.T) {
	url := testnats.URL(t)
	direct := testnats.Connect(t, url)
	first := startHandOverListener(t, url, "first-relay-session-consumers")
	second := startHandOverListener(t, url, "second-relay-session-consumers")
	sessionID := "ses_two_relays_" + id.New()
	agent := contracts.LegacyAgentSubject(sessionID)
	consumer := fixedConsumerName(t, sessionID)
	standIn := startSessionStandIn(t, url, sessionID, answerDone)
	first.relays.setOwned(true)
	first.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	settled, settledSeq := first.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), settled)
	awaitAcked(t, first.consumers, sessionID, settledSeq)
	// A relay's first restart keeps the consumer with no call only where its listing reads no
	// waiting pull request, so the first relay's pull ends before either listener lists it.
	first.relays.setOwned(false)
	awaitWaitingRequests(t, first.consumers, sessionID, 0)

	var deletesMu sync.Mutex
	var deletes []time.Time
	deleteSubject := "$JS.API.CONSUMER.DELETE." + bus.Stream + "." + consumer
	if _, err := direct.Subscribe(deleteSubject, func(*natsgo.Msg) {
		deletesMu.Lock()
		defer deletesMu.Unlock()
		deletes = append(deletes, time.Now())
	}); err != nil {
		t.Fatalf("subscribe to the consumer's delete requests: %v", err)
	}
	if err := direct.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription to the consumer's delete requests: %v", err)
	}
	sentDeletes := func() []time.Time {
		deletesMu.Lock()
		defer deletesMu.Unlock()
		return slices.Clone(deletes)
	}
	second.awaitSessionOn(t, sessionID)
	firstFrom, secondFrom := len(first.link.Traffic().PullRequests), len(second.link.Traffic().PullRequests)
	unlockFirst := first.deps.consumers.locks.lock(sessionID)
	unlockSecond := second.deps.consumers.locks.lock(sessionID)
	first.relays.setOwned(true)
	second.relays.setOwned(true)
	awaitLockUsers(t, &first.deps.consumers.locks, sessionID, 2)
	awaitLockUsers(t, &second.deps.consumers.locks, sessionID, 2)
	unlockFirst()
	unlockSecond()
	info := awaitWaitingRequests(t, first.consumers, sessionID, 2)
	firstLive := latestPullOf(t, first, "the first relay", consumer, firstFrom)
	secondLive := latestPullOf(t, second, "the second relay", consumer, secondFrom)
	t.Logf("both relays pull: the consumer reports %d waiting pull requests and %d awaiting an ack; the first relay's pull request %s, which the server lists as %v; the second relay's %s, which the server lists as %v",
		info.NumWaiting, info.NumAckPending, describePull(firstLive), testnats.Subscriptions(t, direct, firstLive.Inbox), describePull(secondLive), testnats.Subscriptions(t, direct, secondLive.Inbox))

	beforeReconnect := len(sentDeletes())
	first.link.KeepServerEnds()
	read := len(first.link.Traffic().PullRequests)
	reconnectAt := time.Now()
	if err := first.deps.consumers.consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect the first relay's session-consumer connection in place: %v", err)
	}
	restarted := first.awaitPull(t, "the first relay's pull request on a new connection after the in-place reconnect, the last act of its restart after the lost pull", consumer, read,
		func(pull testnats.PullRequest) bool { return pull.Conn != firstLive.Conn })
	t.Logf("the first relay's restart after its lost pull ended %s after its old pull request, with its pull request %s; its connection reconnected at %s",
		restarted.At.Sub(firstLive.At).Round(time.Millisecond), describePull(restarted), reconnectAt.Format(time.RFC3339Nano))
	stored, storedSeq := first.storeEvent(t, agent)
	deadline := time.Now().Add(info.Config.AckWait)
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	giveUp := testwait.Context(t)
	var frame *relayedFrame
	for frame == nil {
		select {
		case got := <-standIn.frames:
			if got.seq == storedSeq && time.Now().Before(deadline) {
				frame = &got
			}
		case <-timer.C:
			frame = &relayedFrame{}
		case <-giveUp.Done():
			t.Fatalf("the shared give-up came while session %s waited for the message stored after the restart", sessionID)
		}
	}
	sent := sentDeletes()
	fromReconnect := make([]string, len(sent))
	for i, at := range sent {
		fromReconnect[i] = at.Sub(reconnectAt).Round(time.Millisecond).String()
	}
	secondPulls, _ := second.pullsOf(consumer, secondFrom)
	secondRequests := make([]string, len(secondPulls))
	for i, pull := range secondPulls {
		secondRequests[i] = describePull(pull)
	}
	t.Logf("the relays sent %d consumer deletes during their overlap, %d of them before the reconnect, at %v from the reconnect; the second relay sent the pull requests %v",
		len(sent), beforeReconnect, fromReconnect, secondRequests)
	if len(sent) != 0 {
		t.Fatalf("the two relays of session %s sent %d %s", sessionID, len(sent), twoRelaysDeleted)
	}
	if frame.msg == nil {
		t.Fatalf("session %s was not sent the message stored after the restart (%d) before the rig's ack wait (%s) passed", sessionID, storedSeq, info.Config.AckWait)
	}
	requireFrames(t, []relayedFrame{*frame}, stored)
}

// awaitWaitingRequests waits for the server to report n pull requests waiting on sessionID's
// consumer, and returns the info that reported them.
func awaitWaitingRequests(t *testing.T, consumers *bus.SessionConsumers, sessionID string, n int) *jetstream.ConsumerInfo {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("the server to report %d pull requests waiting on the consumer of %s", n, sessionID), func() (*jetstream.ConsumerInfo, bool) {
		info, err := consumers.Info(testwait.Context(t), sessionID)
		return info, err == nil && info.NumWaiting == n
	})
}

// latestPullOf is the last pull request for consumer that the proxy of l read at index from or
// later.
func latestPullOf(t *testing.T, l *handOverListener, who, consumer string, from int) testnats.PullRequest {
	t.Helper()
	pulls, _ := l.pullsOf(consumer, from)
	if len(pulls) == 0 {
		t.Fatalf("the proxy of %s read no pull request for consumer %s", who, consumer)
	}
	return pulls[len(pulls)-1]
}

// describePull names pull by its proxy connection, its inbox and when the proxy read it.
func describePull(pull testnats.PullRequest) string {
	return fmt.Sprintf("on proxy connection %d to inbox %s at %s", pull.Conn, pull.Inbox, pull.At.Format(time.RFC3339Nano))
}
