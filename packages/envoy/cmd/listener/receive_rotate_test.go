package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natslayout"
)

type releasedBuild struct {
	client   *bus.Client
	consumer string
	keep     string
	binding  *natsgo.Subscription
	handled  chan string
	kept     chan *natsgo.Msg
}

func connectStreamOwner(t *testing.T, uri string) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1), bus.WithReconnectWait(50*time.Millisecond))
	if err != nil {
		t.Fatalf("connect to %s: %v", uri, err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	return client
}

func connectReleasedBuild(t *testing.T, uri, consumer, keep string) *releasedBuild {
	t.Helper()
	return &releasedBuild{
		client: connectStreamOwner(t, uri), consumer: consumer, keep: keep,
		handled: make(chan string, 64), kept: make(chan *natsgo.Msg, 64),
	}
}

func startReleasedBuild(t *testing.T, uri, consumer, keep string) *releasedBuild {
	t.Helper()
	build := connectReleasedBuild(t, uri, consumer, keep)
	if err := build.start(); err != nil {
		t.Fatalf("start the old build on %s: %v", consumer, err)
	}
	awaitPushBound(t, build.client, consumer, true, "the old build's binding")
	return build
}

func leaveReleasedPolicy(t *testing.T, uri, consumer string) string {
	t.Helper()
	build := startReleasedBuild(t, uri, consumer, "")
	subject := build.binding.Subject
	bustest.Close(t, build.client)
	awaitPushBound(t, connectStreamOwner(t, uri), consumer, false, "the durable the old build left to be unbound")
	return subject
}

func releasedPolicy(config natsgo.ConsumerConfig) natsgo.ConsumerConfig {
	config.FilterSubject, config.FilterSubjects = "", bus.StreamSubjects()
	config.AckPolicy = natsgo.AckExplicitPolicy
	config.AckWait = time.Minute
	config.MaxAckPending = consumerMaxAckPending
	config.MaxDeliver = 20
	config.InactiveThreshold = consumerInactiveThreshold
	return config
}

func (b *releasedBuild) start() error {
	info, err := b.client.JS().ConsumerInfo(bus.Stream, b.consumer)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		config := releasedPolicy(natsgo.ConsumerConfig{Durable: b.consumer, DeliverSubject: natsgo.NewInbox(), DeliverPolicy: natsgo.DeliverNewPolicy})
		_, err = b.client.JS().AddConsumer(bus.Stream, &config)
	case err == nil:
		err = b.writePolicy(info.Config)
	}
	if err != nil {
		return err
	}
	return b.bind()
}

func (b *releasedBuild) writePolicy(read natsgo.ConsumerConfig) error {
	config := releasedPolicy(read)
	_, err := b.client.JS().UpdateConsumer(bus.Stream, &config)
	return err
}

func (b *releasedBuild) bind() error {
	binding, err := b.client.JS().Subscribe("", b.handle, natsgo.Bind(bus.Stream, b.consumer), natsgo.ManualAck())
	if err != nil {
		return err
	}
	b.binding = binding
	return b.client.Connection().FlushTimeout(5 * time.Second)
}

func (b *releasedBuild) finishBind(subject string) error {
	conn := b.client.Connection()
	binding, err := conn.Subscribe(subject, b.handle)
	if err != nil {
		return err
	}
	b.binding = binding
	return conn.FlushTimeout(5 * time.Second)
}

func (b *releasedBuild) bindElsewhere() error {
	info, err := b.client.JS().ConsumerInfo(bus.Stream, b.consumer)
	if err != nil {
		return err
	}
	config := info.Config
	config.DeliverSubject = natsgo.NewInbox()
	if _, err := b.client.JS().UpdateConsumer(bus.Stream, &config); err != nil {
		return err
	}
	return b.finishBind(config.DeliverSubject)
}

func (b *releasedBuild) writeCurrentPolicy() error {
	info, err := b.client.JS().ConsumerInfo(bus.Stream, b.consumer)
	if err != nil {
		return err
	}
	return b.writePolicy(info.Config)
}

func (b *releasedBuild) handle(msg *natsgo.Msg) {
	data := string(msg.Data)
	if data == b.keep {
		b.kept <- msg
		return
	}
	b.handled <- data
	_ = msg.Ack()
}

func cutInPlace(t *testing.T, client *bus.Client, relay *listenerRelay) (heal func()) {
	t.Helper()
	link := client.Connection()
	reconnects := link.Stats().Reconnects
	relay.cut(time.Hour)
	return func() {
		t.Helper()
		relay.cut(0)
		testwait.Until(t, "the cut connection to come back in place", func() (string, bool) {
			return link.Status().String(), link.Stats().Reconnects > reconnects && link.IsConnected()
		})
		if err := link.FlushTimeout(5 * time.Second); err != nil {
			t.Fatalf("flush the subscriptions nats.go sent again: %v", err)
		}
		if client.Connection() != link {
			t.Fatal("the client replaced its connection; the row needs it back in place")
		}
	}
}

func (b *releasedBuild) loseLink(t *testing.T, relay *listenerRelay) (heal func()) {
	t.Helper()
	back := cutInPlace(t, b.client, relay)
	return func() {
		t.Helper()
		back()
		if !b.binding.IsValid() {
			t.Fatal("the old build no longer has the subscription it bound with")
		}
	}
}

func (b *releasedBuild) requireSubscribed(t *testing.T, uri string) {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	const control = "straight to the old build's subject"
	if err := conn.Publish(b.binding.Subject, []byte(control)); err != nil {
		t.Fatalf("publish to the old build's subject: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the publish to the old build's subject: %v", err)
	}
	if got := testwait.Receive(t, "the old build's subscription to be back at the server", b.handled); got != control {
		t.Fatalf("the old build received %q on its subject, want %q", got, control)
	}
}

func publishNumbered(t *testing.T, client *bus.Client, what string) []string {
	t.Helper()
	var published []string
	for i := range 5 {
		data := fmt.Sprintf("%s %d", what, i+1)
		publishDurable(t, client, data)
		published = append(published, data)
	}
	return published
}

func requireEachHandledOnceBy(t *testing.T, want string, old <-chan string, received <-chan receivedMessage, messages []string) {
	t.Helper()
	handled := map[string][]string{}
	note := func(data, by string) {
		if !slices.Contains(messages, data) {
			t.Errorf("the %s build handled %q, which is not its message to handle", by, data)
			return
		}
		handled[data] = append(handled[data], by)
	}
	over, complete := time.After(15*time.Second), false
	for ended := false; !ended; {
		select {
		case data := <-old:
			note(data, "old")
		case message := <-received:
			note(message.data, "new")
		case <-over:
			ended = true
		}
		if !complete && len(handled) == len(messages) {
			over, complete = time.After(time.Second), true
		}
	}
	for _, data := range messages {
		if by := handled[data]; !slices.Equal(by, []string{want}) {
			t.Errorf("message %q was handled by %v, want once, by the %s build", data, by, want)
		}
	}
}

func (rig *receiverRig) requireReceivesWhereTheDurableDelivers(t *testing.T) string {
	t.Helper()
	info := awaitDurableInfo(t, rig.client, rig.consumer, true)
	if report := rig.receiver.report(); report.State != receiveActive || !report.SubscriptionValid || report.Subject != info.Config.DeliverSubject {
		t.Errorf("the pod is %s on %q (valid %t), want it receiving on the durable's deliver subject %q",
			report.State, report.Subject, report.SubscriptionValid, info.Config.DeliverSubject)
	}
	if info.Config.FilterSubject != consumerFilterAll || info.Config.AckWait != consumerAckWait {
		t.Errorf("the durable the pod receives filters %q %v with an ack wait of %s, want this build's policy",
			info.Config.FilterSubject, info.Config.FilterSubjects, info.Config.AckWait)
	}
	return info.Config.DeliverSubject
}

type rolledSession struct {
	id           string
	streamID     string
	old, next    *relayRig
	standIn      *sessionStandIn
	published    []contracts.Envelope
	publishedSeq []uint64
	last         uint64
	frames       []relayedFrame
	arrived      []time.Time
	overlap      bool
	repeatUntil  time.Time
	mayRepeat    []bool
}

func (s *rolledSession) resumeSeq() uint64 {
	received := make(map[string]struct{}, len(s.frames))
	for _, frame := range s.frames {
		received[frame.item.EventID] = struct{}{}
	}
	var floor uint64
	for i, item := range s.published {
		if _, ok := received[item.EventID]; !ok {
			break
		}
		floor = s.publishedSeq[i]
	}
	return floor
}

func startRolledSession(t *testing.T, uri, oldURI string) *rolledSession {
	t.Helper()
	rolled := &rolledSession{
		id:   "ses_two_builds",
		old:  newRelayRigUnownedOn(t, relayRigClient(t, oldURI), oldURI, relayPauseFirst, relayPauseMax),
		next: newRelayRigUnownedOn(t, relayRigClient(t, uri), uri, relayPauseFirst, relayPauseMax),
	}
	rolled.standIn = startSessionStandIn(t, uri, rolled.id, answerDone)
	rolled.old.relays.setOwned(true)
	registered := rolled.old.subscribe(t, consumerRegistration(rolled.id, "epoch-1"))
	if registered.Delivery == nil || registered.Delivery.StreamID == "" {
		t.Fatalf("registration answered %s, want a consumer delivery with a stream id", registered.raw)
	}
	rolled.streamID = registered.Delivery.StreamID
	testwait.Until(t, "the new build's session cache to hold the session", func() (string, bool) {
		entry, err := rolled.next.harness.sessions.Get(rolled.id)
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivery %q, machine %q", entry.Delivery, entry.MachineID),
			entry.Delivery == session.DeliveryConsumer && entry.MachineID == rolled.next.relays.machineID
	})
	return rolled
}

func (s *rolledSession) publishOne(t *testing.T, client *bus.Client, what string) []string {
	t.Helper()
	publishDurable(t, client, what)
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(s.id), what)
	body := marshalListenerEnvelope(t, item)
	ack, err := client.JS().Publish(item.Topic, body, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("publish %q to the session: %v", what, err)
	}
	s.published, s.publishedSeq, s.last = append(s.published, item), append(s.publishedSeq, ack.Sequence), ack.Sequence
	return []string{what, string(body)}
}

func (s *rolledSession) publish(t *testing.T, client *bus.Client, what string) []string {
	t.Helper()
	var messages []string
	for i := range 5 {
		messages = append(messages, s.publishOne(t, client, fmt.Sprintf("%s %d", what, i+1))...)
	}
	return messages
}

func (s *rolledSession) take(frame relayedFrame) {
	s.frames, s.arrived = append(s.frames, frame), append(s.arrived, time.Now())
	s.mayRepeat = append(s.mayRepeat, s.overlap && time.Now().Before(s.repeatUntil))
}

func (s *rolledSession) bothPulled(from, logged int) bool {
	for {
		select {
		case frame := <-s.standIn.frames:
			s.take(frame)
			continue
		default:
		}
		break
	}
	return strings.Contains(s.next.harness.logs.String()[logged:], "session relay pull ended; restarting at the ack floor") ||
		slices.ContainsFunc(s.frames[from:], func(frame relayedFrame) bool { return frame.listener() == s.old.relays.inbox })
}

func (s *rolledSession) publishWhileBothPull(t *testing.T, client *bus.Client) []string {
	t.Helper()
	from, logged := len(s.frames), len(s.next.harness.logs.String())
	ticker := time.NewTicker(200 * time.Millisecond)
	defer ticker.Stop()
	limit := time.After(15 * time.Second)
	var messages []string
	for i := 0; i < 20 || !s.bothPulled(from, logged); i++ {
		select {
		case <-ticker.C:
			messages = append(messages, s.publishOne(t, client, fmt.Sprintf("while both builds relay %d", i+1))...)
		case <-limit:
			t.Fatal("the old build's relay never pulled the session's consumer again after its link came back, so the row shows no overlap")
		}
	}
	return messages
}

func (s *rolledSession) requireMessages(t *testing.T) {
	t.Helper()
	seen := map[string]int{}
	for _, frame := range s.frames {
		seen[frame.item.EventID]++
	}
	over, complete := time.After(30*time.Second), false
	for ended := false; !ended; {
		if !complete && len(seen) == len(s.published) {
			over, complete = time.After(time.Second), true
		}
		select {
		case frame := <-s.standIn.frames:
			s.take(frame)
			seen[frame.item.EventID]++
		case <-over:
			ended = true
		}
	}
	repeats := 0
	expected := make(map[string]contracts.Envelope, len(s.published))
	for _, item := range s.published {
		expected[item.EventID] = item
		if n := seen[item.EventID]; n < 1 || n > 2 {
			t.Errorf("the session received %q %d times, want once or one repeat with the same id during overlap", item.DedupeKey, n)
		}
	}
	counts := map[string]int{}
	var previous uint64
	for i, frame := range s.frames {
		item, known := expected[frame.item.EventID]
		if !known || item.DedupeKey != frame.item.DedupeKey {
			t.Errorf("the session received an unknown id or changed dedupe key: %q %q", frame.item.EventID, frame.item.DedupeKey)
		}
		if counts[frame.item.EventID] == 0 {
			if previous > frame.seq {
				t.Errorf("the session first received stream sequence %d after %d", frame.seq, previous)
			}
			previous = frame.seq
		}
		counts[frame.item.EventID]++
		if counts[frame.item.EventID] > 1 {
			repeats++
			if !s.mayRepeat[i] || counts[frame.item.EventID] > 2 {
				t.Errorf("the session repeated %q outside the permitted single overlap repeat: count=%d overlap=%t",
					frame.item.DedupeKey, counts[frame.item.EventID], s.mayRepeat[i])
			}
		}
	}
	t.Logf("the session received %d messages with %d same-id overlap repeats", len(s.published), repeats)
}

func (s *rolledSession) logOrder(t *testing.T) {
	t.Helper()
	fromOld, broken := 0, 0
	var first, last time.Time
	for i, frame := range s.frames {
		if frame.listener() == s.old.relays.inbox {
			fromOld++
		}
		if i > 0 && frame.seq < s.frames[i-1].seq {
			broken++
			if first.IsZero() {
				first = s.arrived[i]
			}
			last = s.arrived[i]
		}
	}
	t.Logf("the session received %d frames, %d from the old build; %d came after a later one, over %s: %v",
		len(s.frames), fromOld, broken, last.Sub(first).Round(time.Millisecond), frameEvents(s.frames))
}

func TestTwoBuildsTheOldBuildsLinkDropDoublesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID   string
		drop, outstanding bool
	}{
		{name: "control: the old build keeps its link", machineID: "box-old-link-kept"},
		{name: "the link drops with nothing outstanding", machineID: "box-old-link-drop", drop: true},
		{name: "the link drops with a message outstanding", machineID: "box-old-link-outstanding", drop: true, outstanding: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			relay := startListenerRelay(t, uri)
			old := startReleasedBuild(t, relay.relayed, bus.ListenerDurable(row.machineID), "outstanding")
			rolled := startRolledSession(t, uri, relay.relayed)
			record, received := recordingHandler()
			handle := func(ctx context.Context, msg *natsgo.Msg) {
				if msg.Subject == bus.SessionResumeSubject(rolled.id) {
					deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
					return
				}
				record(ctx, msg)
			}
			next := newReceiverRig(t, uri, row.machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming())
			next.lease.now = clocktest.New(time.Now()).Now
			next.receiver.relays = rolled.next.relays
			next.lease.Start(context.Background(), nil)
			next.receiver.Start(nil)
			next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
			requireEachHandledOnceBy(t, "old", old.handled, received, rolled.publish(t, next.client, "before the drop"))
			rolled.requireMessages(t)
			awaitAcked(t, rolled.next.consumers, rolled.id, rolled.last)
			if !row.drop {
				if state := next.receiver.report().State; state != receiveAwaitingBinding || rolled.next.relays.owned.Load() {
					t.Fatalf("the new build is %s beside the old build's binding, relaying %t; want it waiting and relaying nothing", state, rolled.next.relays.owned.Load())
				}
				return
			}

			if row.outstanding {
				publishDurable(t, next.client, "outstanding")
				testwait.Receive(t, "the old build to hold a message it has not acknowledged", old.kept)
			}
			heal := old.loseLink(t, relay)
			if row.outstanding {
				publishDurable(t, next.client, "newer")
			}
			next.awaitState(t, receiveActive, consumerAckWait+10*time.Second)
			if row.outstanding {
				for _, want := range []string{"outstanding", "newer"} {
					if got := awaitReceived(t, received, consumerAckWait+5*time.Second, "the new build"); got.data != want {
						t.Fatalf("the new build handled %q, want %q: the message the old build left outstanding comes before the newer one", got.data, want)
					}
				}
			}
			requireEachHandledOnceBy(t, "new", old.handled, received, rolled.publish(t, next.client, "while the link is down"))
			rolled.requireMessages(t)
			awaitAcked(t, rolled.next.consumers, rolled.id, rolled.last)

			rolled.overlap = true
			rolled.repeatUntil = time.Now().Add(30 * time.Second)
			heal()
			old.requireSubscribed(t, uri)
			requireEachHandledOnceBy(t, "new", old.handled, received, rolled.publishWhileBothPull(t, next.client))
			rolled.requireMessages(t)
			if subject := next.requireReceivesWhereTheDurableDelivers(t); subject == old.binding.Subject {
				t.Errorf("the durable still delivers to %q, the subject the old build is subscribed on", subject)
			}
			rolled.old.relays.setOwned(false)
			if !rolled.old.relays.runs.wait(testwait.Context(t)) {
				t.Fatalf("the old build's relay of %s did not exit after losing ownership", rolled.id)
			}
			resumeSeq := rolled.resumeSeq()
			rolled.overlap = false
			requireEachHandledOnceBy(t, "new", old.handled, received, rolled.publish(t, next.client, "after the old build's relays ended"))
			rolled.next.subscribe(t, consumerResumeRegistration(rolled.id, "epoch-1", rolled.streamID, resumeSeq))
			rolled.requireMessages(t)
			rolled.logOrder(t)
		})
	}
}

func TestAnOldBuildBackInsideOneAckWaitAcknowledgesItsOwnMessage(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-old-link-back"
	relay := startListenerRelay(t, uri)
	old := startReleasedBuild(t, relay.relayed, bus.ListenerDurable(machineID), "outstanding")
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming())
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	publishDurable(t, next.client, "outstanding")
	kept := testwait.Receive(t, "the old build to hold a message it has not acknowledged", old.kept)

	heal := old.loseLink(t, relay)
	waitFor(t, "the new build to find the durable unbound", func() bool { return next.receiver.report().State != receiveAwaitingBinding })
	heal()
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	if err := kept.Ack(); err != nil {
		t.Fatalf("acknowledge the old build's message: %v", err)
	}
	awaitDurable(t, next.client, next.consumer, "the old build's acknowledgement to count", func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.NumAckPending == 0
	})
	if info := awaitDurableInfo(t, next.client, next.consumer, true); info.Config.DeliverSubject != old.binding.Subject {
		t.Fatalf("the durable delivers to %q while the old build is bound, want its subject %q", info.Config.DeliverSubject, old.binding.Subject)
	}
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, next.client, "after the link came back"))

	lost := time.Now()
	heal = old.loseLink(t, relay)
	next.awaitState(t, receiveActive, 10*time.Second)
	if waited := time.Since(lost); waited >= consumerAckWait {
		t.Fatalf("the new build received %s after the old build's link dropped with nothing outstanding, want under the %s ack wait", waited, consumerAckWait)
	}
	heal()
	old.requireSubscribed(t, uri)
	requireEachHandledOnceBy(t, "new", old.handled, received, publishNumbered(t, next.client, "after the second drop"))
}

func TestAnOldBuildWhoseLinkDropsTwiceGetsAWholeAckWaitEachTime(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-old-link-twice"
	relay := startListenerRelay(t, uri)
	old := startReleasedBuild(t, relay.relayed, bus.ListenerDurable(machineID), "outstanding")
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming())
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	publishDurable(t, next.client, "outstanding")
	kept := testwait.Receive(t, "the old build to hold a message it has not acknowledged", old.kept)

	heal := old.loseLink(t, relay)
	waitFor(t, "the new build to start the old build's first ack wait", func() bool {
		return strings.Contains(next.logs.String(), "another build left messages outstanding on the durable")
	})
	started := time.Now()
	heal()
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, next.client, "between the drops"))
	testwait.WithinPolling(t, 2*consumerAckWait, testwait.Poll, "the first ack wait to run out", func() bool { return time.Since(started) >= consumerAckWait })

	heal = old.loseLink(t, relay)
	noneReceived(t, received, consumerAckWait/2, "the new build inside the old build's second ack wait")
	heal()
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	if err := kept.Ack(); err != nil {
		t.Fatalf("acknowledge the old build's message: %v", err)
	}
	awaitDurable(t, next.client, next.consumer, "the old build's acknowledgement to count", func(info *natsgo.ConsumerInfo) bool {
		return info.PushBound && info.NumAckPending == 0
	})
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, next.client, "after the second drop"))
}

func TestARolledBackBuildsLinkDropDoublesNoMessageAfterTheRollForward(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-rolled-back"
	relay := startListenerRelay(t, uri)
	leaveReleasedPolicy(t, uri, bus.ListenerDurable(machineID))
	firstHandle, firstReceived := recordingHandler()
	first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-first", firstHandle, testReceiveTiming(), patientLeaseTiming())
	first.awaitState(t, receiveActive, 10*time.Second)
	requireEachHandledOnceBy(t, "new", nil, firstReceived, publishNumbered(t, first.client, "after the first roll"))
	moved := first.requireReceivesWhereTheDurableDelivers(t)
	stopReceiver(first)
	awaitPushBound(t, first.client, first.consumer, false, "the stopped pod to leave the durable")

	old := startReleasedBuild(t, relay.relayed, first.consumer, "")
	if old.binding.Subject != moved {
		t.Fatalf("the rolled back build is subscribed on %q, want the subject the first pod left the durable on, %q", old.binding.Subject, moved)
	}
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, next.client, "after the roll back"))

	heal := old.loseLink(t, relay)
	next.awaitState(t, receiveActive, 10*time.Second)
	heal()
	old.requireSubscribed(t, uri)
	requireEachHandledOnceBy(t, "new", old.handled, received, publishNumbered(t, next.client, "after the roll forward"))
	if subject := next.requireReceivesWhereTheDurableDelivers(t); subject == moved {
		t.Errorf("the durable still delivers to %q, the subject the rolled back build is subscribed on", subject)
	}
}

func TestAHandOverBetweenTwoPodsOfThisBuildLeavesTheDurableOnItsSubject(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-same-build"
	handle, _ := recordingHandler()
	first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-first", handle, testReceiveTiming(), patientLeaseTiming())
	first.awaitState(t, receiveActive, 10*time.Second)
	subject := first.requireReceivesWhereTheDurableDelivers(t)
	stopReceiver(first)
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	next.awaitState(t, receiveActive, 10*time.Second)
	if got := next.requireReceivesWhereTheDurableDelivers(t); got != subject {
		t.Fatalf("the hand-over moved the durable from %q to %q, want it left where it was", subject, got)
	}
}

func connectReleaseBefore(t *testing.T, uri, consumer string) *releasedBuild {
	t.Helper()
	before := connectReleasedBuild(t, uri, consumer, "")
	config := listenerDurableConfig(before.client, consumer)
	if !strings.HasPrefix(config.DeliverSubject, natsgo.InboxPrefix) {
		t.Fatalf("the release before takes its messages at %q, want an address under %s", config.DeliverSubject, natsgo.InboxPrefix)
	}
	if _, err := before.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("make the durable as the release before does: %v", err)
	}
	if err := before.finishBind(config.DeliverSubject); err != nil {
		t.Fatalf("subscribe the release before where the durable delivers: %v", err)
	}
	awaitPushBound(t, before.client, consumer, true, "the release before to receive")
	return before
}

func TestADurableKeptAtAnAddressWithoutItsStoresWordMovesWithoutARestart(t *testing.T) {
	t.Parallel()
	const held, during = "in hand the whole time", "during the try"
	for _, row := range []struct {
		name, machineID string
		inHand, stays   bool
	}{
		{name: "the-other-subscriber-leaves", machineID: "box-kept-leaves"},
		{name: "one-message-stays-in-hand", machineID: "box-kept-in-hand", inHand: true},
		{name: "the-other-subscriber-stays", machineID: "box-kept-stays", stays: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			consumer := bus.ListenerDurable(row.machineID)
			before := connectReleaseBefore(t, uri, consumer)
			bustest.Close(t, before.client)
			publisher := connectStreamOwner(t, uri)
			kept := awaitDurableInfo(t, publisher, consumer, false).Config.DeliverSubject
			other := testnats.Connect(t, uri)
			hearsAll, err := other.Subscribe(">", func(*natsgo.Msg) {})
			if err != nil {
				t.Fatalf("subscribe to everything: %v", err)
			}
			if err := other.Flush(); err != nil {
				t.Fatalf("flush the subscription to everything: %v", err)
			}
			record, received := recordingHandler()
			holding, release := make(chan struct{}, 8), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			defer letGo()
			handle := func(ctx context.Context, msg *natsgo.Msg) {
				if string(msg.Data) == held {
					holding <- struct{}{}
					<-release
				}
				record(ctx, msg)
			}
			timing := testReceiveTiming()
			next := startReceiverRigOnHeldLeaseClock(t, uri, row.machineID, "pod-new", handle, timing, patientLeaseTiming(),
				bus.WithStoreReplies(bus.Stream, natslayout.ListenerReplies(row.machineID)))
			next.awaitState(t, receiveActive, 20*time.Second)
			term := next.term()
			look := func(tryDue, lineDue bool) {
				t.Helper()
				next.receiver.mu.Lock()
				if tryDue {
					term.moveTried = time.Now().Add(-timing.moveAgain)
				}
				if lineDue {
					next.receiver.unnamedAt = time.Now().Add(-timing.unnamedEvery)
				}
				next.receiver.mu.Unlock()
				if err := next.receiver.probe(testwait.Context(t)); err != nil {
					t.Fatalf("the look at the durable: %v", err)
				}
			}
			requireErrors := func(want int) {
				t.Helper()
				lines := linesIn(next.logs.String(), durableUnnamedLine, map[string]any{"level": "ERROR", "deliver_subject": kept, "reason": durableHeardByAnother})
				if len(lines) != want {
					t.Fatalf("%d ERROR lines name the address %s, want %d", len(lines), kept, want)
				}
			}
			look(false, true)
			if got := next.requireReceivesWhereTheDurableDelivers(t); got != kept {
				t.Fatalf("the durable delivers to %q before a try is due, want %q", got, kept)
			}
			requireErrors(1)

			var messages []string
			if row.inHand {
				publishDurable(t, publisher, held)
				messages = append(messages, held)
				testwait.Receive(t, "the message to be in hand", holding)
			}
			var sent []string
			asked, err := publisher.Connection().Subscribe("$JS.API.CONSUMER.*."+bus.Stream+"."+consumer, func(*natsgo.Msg) {
				data := fmt.Sprintf("%s %d", during, len(sent)+1)
				if publisher.Connection().Publish(receiveTestSubject, []byte(data)) == nil {
					sent = append(sent, data)
				}
			})
			if err == nil {
				err = publisher.Connection().Flush()
			}
			if err == nil && !row.stays {
				if err = hearsAll.Unsubscribe(); err == nil {
					err = other.Flush()
				}
			}
			if err != nil {
				t.Fatalf("set up the try: %v", err)
			}
			messages = append(messages, publishNumbered(t, publisher, "before the try")...)
			longest := "notifications.team." + strings.Repeat("t", contracts.SubjectMaxBytes-len("notifications.team."))
			var long []string
			tried, published := make(chan struct{}), make(chan error, 1)
			go func() {
				var last uint64
				for i := range 20 {
					data := fmt.Sprintf("on the longest subject %d", i+1)
					sequence, err := next.client.PublishCursorAt(testwait.Context(t), longest, []byte(data), last)
					if err != nil {
						published <- err
						return
					}
					last, long = sequence, append(long, data)
					select {
					case <-tried:
						published <- nil
						return
					default:
					}
				}
				published <- nil
			}()
			look(true, true)
			close(tried)
			if err := testwait.Receive(t, "the publishes on the longest subject to be answered", published); err != nil {
				t.Fatalf("publish on the longest subject during the try: %v", err)
			}
			messages = append(messages, long...)
			ended := make(chan struct{})
			asked.SetClosedHandler(func(string) { close(ended) })
			if err := asked.Drain(); err != nil {
				t.Fatalf("end the messages of the try: %v", err)
			}
			testwait.Receive(t, "the last message of the try to be sent", ended)
			if len(sent) < 3 {
				t.Fatalf("%d messages were sent during the try, want one at each of its requests, the move included", len(sent))
			}
			messages = append(messages, sent...)
			messages = append(messages, publishNumbered(t, publisher, "after the try")...)
			subject := next.requireReceivesWhereTheDurableDelivers(t)
			letGo()
			requireEachHandledOnceBy(t, "new", nil, received, messages)
			if row.stays {
				requireErrors(2)
				look(true, false)
				requireErrors(2)
				look(true, true)
				requireErrors(3)
				if again := next.requireReceivesWhereTheDurableDelivers(t); subject != kept || again != kept {
					t.Fatalf("the durable delivers to %q and then to %q, want the refused moves to leave it at %q", subject, again, kept)
				}
			} else {
				requireErrors(1)
				if prefix := "_INBOX_envoy.listener." + row.machineID + ".notifications."; !strings.HasPrefix(subject, prefix) {
					t.Fatalf("the durable delivers to %q, want an address under %s", subject, prefix)
				}
			}
			if next.term() != term {
				t.Fatal("the pod began another receive term, want the one that it had")
			}
		})
	}
}

func TestACopyThatComesAfterALostAnswerIsAnsweredAndNotHandled(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID string
		answer          durableReplyKind
		end             func(*receiveTerm)
		numberAgain     bool
	}{
		{name: "acknowledged", machineID: "box-copy-ack", answer: durableAck},
		{name: "ended-for-good", machineID: "box-copy-give-up", answer: durableGiveUp},
		{name: "while-the-term-hands-back", machineID: "box-copy-hand-back", answer: durableAck, end: func(term *receiveTerm) { term.handBack(0) }},
		{name: "after-the-term-closed", machineID: "box-copy-closed", answer: durableAck, end: (*receiveTerm).close},
		{name: "beside-a-new-message-under-its-number", machineID: "box-copy-number", answer: durableAck, numberAgain: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			consumer := bus.ListenerDurable(row.machineID)
			holding, release := make(chan *natsgo.Msg, 8), make(chan struct{})
			letGo := sync.OnceFunc(func() { close(release) })
			defer letGo()
			var handled atomic.Int32
			handle := func(ctx context.Context, msg *natsgo.Msg) {
				handled.Add(1)
				holding <- &natsgo.Msg{Sub: msg.Sub, Subject: msg.Subject, Reply: msg.Reply, Data: msg.Data}
				<-release
				msg.Reply = strings.Replace(msg.Reply, "."+consumer+".", ".nobody.", 1)
				deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.answer(row.answer, 0)
			}
			timing := testReceiveTiming()
			timing.inProgressEvery = time.Hour
			rig := startReceiverRigOnHeldLeaseClock(t, uri, row.machineID, "pod-a", handle, timing, patientLeaseTiming())
			rig.awaitState(t, receiveActive, 20*time.Second)
			observer := testnats.Connect(t, uri)
			answers, err := observer.SubscribeSync("$JS.ACK." + bus.Stream + "." + consumer + ".>")
			if err != nil {
				t.Fatalf("watch the answers that reach the durable: %v", err)
			}
			if err := observer.Flush(); err != nil {
				t.Fatalf("flush the watch of the answers: %v", err)
			}
			publishDurable(t, rig.client, "its answer is lost")
			later := testwait.Receive(t, "the message to be in hand", holding)
			term := rig.term()
			term.noteInHand()()
			letGo()
			waitFor(t, "the handler to have answered", func() bool { return term.unsettledCount() == 0 })
			if info := awaitDurableInfo(t, rig.client, consumer, true); info.NumAckPending != 1 {
				t.Fatalf("UNKNOWN: %d messages wait for an answer once the first one was lost, want 1", info.NumAckPending)
			}
			if row.end != nil {
				row.end(term)
			}
			want := int32(1)
			if row.numberAgain {
				want = 2
				meta, err := later.Metadata()
				if err != nil {
					t.Fatalf("read when the message was stored: %v", err)
				}
				storedAt := func(at time.Time) string { return "." + strconv.FormatInt(at.UnixNano(), 10) + "." }
				later.Reply = strings.Replace(later.Reply, storedAt(meta.Timestamp), storedAt(meta.Timestamp.Add(time.Second)), 1)
				term.intake(later)
				testwait.WithinPolling(t, consumerAckWait, testwait.Poll, "the new message under the same number to be handled", func() bool { return handled.Load() == want })
			}
			testwait.WithinPolling(t, 3*consumerAckWait, testwait.Poll, "the copy of the message to be answered", func() bool {
				info, err := rig.client.JS().ConsumerInfo(bus.Stream, consumer)
				return err == nil && info.NumAckPending == 0
			})
			if err := observer.Flush(); err != nil {
				t.Fatalf("flush the answers: %v", err)
			}
			var bodies []string
			for {
				answer, err := answers.NextMsg(0)
				if err != nil {
					break
				}
				bodies = append(bodies, string(answer.Data))
			}
			if !slices.Equal(bodies, []string{string(durableAckBody)}) || handled.Load() != want {
				t.Fatalf("the durable got the answers %q and %d messages were handled, want one acknowledgement and %d handled", bodies, handled.Load(), want)
			}
		})
	}
}

func TestAListenerThatCannotHearItsDurablesAddressSaysSoAndMovesItOnceItCan(t *testing.T) {
	t.Parallel()
	const machineID = "box-kept-unheard"
	const prefix = "_INBOX_envoy.listener." + machineID + ".notifications."
	stores, clients := testnats.StorePlaces(prefix + ">")["in-the-account-of-the-clients"](t)
	consumer := bus.ListenerDurable(machineID)
	before := connectReleaseBefore(t, stores, consumer)
	bustest.Close(t, before.client)
	publisher := connectStreamOwner(t, stores)
	kept := awaitDurableInfo(t, publisher, consumer, false).Config.DeliverSubject
	other := testnats.Connect(t, stores)
	hearsAll, err := other.Subscribe(">", func(*natsgo.Msg) {})
	if err != nil {
		t.Fatalf("subscribe to everything in the stores' account: %v", err)
	}
	if err := other.Flush(); err != nil {
		t.Fatalf("flush the subscription to everything: %v", err)
	}
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, clients, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming(),
		bus.WithStoreReplies(bus.Stream, natslayout.ListenerReplies(machineID)))
	deps := openHealthzDeps(t, next.client, next.receiver)
	subscribeRoleLane(t, next.client)
	deps.roleLane = next.client
	var served atomic.Pointer[listenerDeps]
	served.Store(deps)
	probes := http.NewServeMux()
	registerProbeRoutes(probes, &served, nil, nil, newNATSStart(time.Minute), nil)
	ask := func(path string) *http.Response {
		recorder := httptest.NewRecorder()
		probes.ServeHTTP(recorder, httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, path, nil))
		return recorder.Result()
	}
	watched, stopWatching := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	var looks, ends atomic.Int32
	go func() {
		defer close(stopped)
		runSelfHealthMonitor(watched, clock.Real(), next.receiver.logger,
			func() error {
				looks.Add(1)
				return next.receiver.probe(watched)
			},
			func(error) bool { return true }, func() bool { return true },
			func() error { return next.receiver.resubscribe(watched) },
			func() { ends.Add(1) }, 20*time.Millisecond, 3)
	}()
	defer func() {
		stopWatching()
		<-stopped
	}()
	says := func() int {
		return len(linesIn(next.logs.String(), durableUnnamedLine, map[string]any{"level": "ERROR", "deliver_subject": kept, "reason": durableUnheard}))
	}
	testwait.Until(t, "the listener to say that it cannot hear "+kept, func() (string, bool) { return "it has not said so", says() > 0 })
	messages := publishNumbered(t, publisher, "while it hears nothing")
	enough := looks.Load() + 12
	testwait.Until(t, "four times the looks after which the self-health monitor ends a failing listener", func() (string, bool) {
		return fmt.Sprintf("%d of %d", looks.Load(), enough), looks.Load() >= enough
	})
	report := next.receiver.report()
	if report.State == receiveActive || report.Failing == 0 || !report.Refused || len(received) > 0 {
		t.Fatalf("the listener received %d messages at an address of another account and reports %+v, want it to report that it does not receive", len(received), report)
	}
	if code, body := firstReadyRead(t, ask("/healthz")); code != http.StatusServiceUnavailable || !strings.Contains(body.Error, kept+", which this listener cannot hear") {
		t.Fatalf("/healthz of a listener that cannot hear its durable = %d %+v, want 503 with that reason", code, body)
	}
	if live := ask("/livez"); live.StatusCode != http.StatusNoContent {
		t.Fatalf("/livez of a listener that cannot hear its durable = %d, want 204", live.StatusCode)
	}
	if lines := linesIn(next.logs.String(), "durable receiving", nil); len(lines) > 0 {
		t.Fatalf("the listener says that it receives: %v", lines)
	}
	if err := hearsAll.Unsubscribe(); err != nil {
		t.Fatalf("end the subscription to everything: %v", err)
	}
	if err := other.Flush(); err != nil {
		t.Fatalf("flush the end of the subscription to everything: %v", err)
	}
	next.awaitState(t, receiveActive, 30*time.Second)
	if subject := next.requireReceivesWhereTheDurableDelivers(t); !strings.HasPrefix(subject, prefix) {
		t.Fatalf("the durable delivers to %q, want an address under %s", subject, prefix)
	}
	requireEachHandledOnceBy(t, "new", nil, received, messages)
	if code, body := firstReadyRead(t, ask("/healthz")); code != http.StatusOK || body.Role != listenerwire.RoleActive {
		t.Fatalf("/healthz after the move = %d %+v, want 200 and active", code, body)
	}
	if ended := ends.Load(); ended != 0 {
		t.Fatalf("the self-health monitor ended the listener %d times, want it to stay up", ended)
	}
	if lines := says(); lines != 1 {
		t.Fatalf("%d ERROR lines say that the listener cannot hear %s, want one in each %s", lines, kept, testReceiveTiming().unnamedEvery)
	}
}

func TestADurableAtAnAddressWithoutItsStoresWordMovesAndNoMessageIsLost(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T, uri, machineID string) (*receiverRig, <-chan receivedMessage) {
		t.Helper()
		handle, received := recordingHandler()
		return startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming(),
			bus.WithStoreReplies(bus.Stream, natslayout.ListenerReplies(machineID))), received
	}
	requireNamed := func(t *testing.T, rig *receiverRig, machineID string) string {
		t.Helper()
		subject := rig.requireReceivesWhereTheDurableDelivers(t)
		if prefix := "_INBOX_envoy.listener." + machineID + ".notifications."; !strings.HasPrefix(subject, prefix) {
			t.Fatalf("the durable delivers to %q, want an address under %s", subject, prefix)
		}
		return subject
	}
	t.Run("the-release-before-has-gone", func(t *testing.T) {
		t.Parallel()
		const machineID = "box-address-gone"
		uri := testnats.URL(t)
		before := connectReleaseBefore(t, uri, bus.ListenerDurable(machineID))
		requireEachHandledOnceBy(t, "old", before.handled, nil, publishNumbered(t, before.client, "before the roll"))
		bustest.Close(t, before.client)
		publisher := connectStreamOwner(t, uri)
		waiting := publishNumbered(t, publisher, "while no listener runs")
		next, received := start(t, uri, machineID)
		next.awaitState(t, receiveActive, 10*time.Second)
		requireEachHandledOnceBy(t, "new", nil, received, waiting)
		requireNamed(t, next, machineID)
	})
	t.Run("the-release-before-still-receives", func(t *testing.T) {
		t.Parallel()
		const machineID = "box-address-beside"
		uri := testnats.URL(t)
		relay := startListenerRelay(t, uri)
		before := connectReleaseBefore(t, relay.relayed, bus.ListenerDurable(machineID))
		next, received := start(t, uri, machineID)
		next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
		requireEachHandledOnceBy(t, "old", before.handled, received, publishNumbered(t, next.client, "beside the release before"))
		if state := next.receiver.report().State; state != receiveAwaitingBinding {
			t.Fatalf("the new listener is %s beside the release before, want it waiting", state)
		}
		heal := before.loseLink(t, relay)
		next.awaitState(t, receiveActive, 10*time.Second)
		heal()
		before.requireSubscribed(t, uri)
		requireEachHandledOnceBy(t, "new", before.handled, received, publishNumbered(t, next.client, "once the release before is back on its old address"))
		requireNamed(t, next, machineID)
	})
	t.Run("the-release-before-comes-back", func(t *testing.T) {
		t.Parallel()
		const machineID = "box-address-back"
		uri := testnats.URL(t)
		next, received := start(t, uri, machineID)
		next.awaitState(t, receiveActive, 10*time.Second)
		subject := requireNamed(t, next, machineID)
		stopReceiver(next)
		before := connectReleasedBuild(t, uri, next.consumer, "")
		awaitPushBound(t, before.client, next.consumer, false, "the new listener to leave the durable")
		if delivers := awaitDurableInfo(t, before.client, next.consumer, false).Config.DeliverSubject; delivers != subject {
			t.Fatalf("the durable that the new listener left delivers to %q, want %q", delivers, subject)
		}
		if err := before.finishBind(subject); err != nil {
			t.Fatalf("subscribe the release before where the durable delivers: %v", err)
		}
		requireEachHandledOnceBy(t, "old", before.handled, received, publishNumbered(t, before.client, "after the way back"))
	})
}

func TestAnOldBuildThatStartsWhileTheDurableMovesCannotTakeItBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-old-start-move"
	relay := startListenerRelay(t, uri)
	leaveReleasedPolicy(t, uri, bus.ListenerDurable(machineID))
	late := connectReleasedBuild(t, uri, bus.ListenerDurable(machineID), "")
	stale := awaitDurableInfo(t, late.client, late.consumer, false)
	handle, received := recordingHandler()
	next := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming())
	next.lease.now = clocktest.New(time.Now()).Now
	answered, release := relay.holdClientWrite("receive-test pod-new", "consumer_create_response")
	defer release()
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)
	testwait.Receive(t, "the server's answer to the new build's policy update to be held", answered)

	writeErr := late.writePolicy(stale.Config)
	bindErr := late.bind()
	release()
	t.Logf("with the new build's answer held, the old build's late update = %v and its bind = %v", writeErr, bindErr)
	next.awaitState(t, receiveActive, 10*time.Second)
	requireEachHandledOnceBy(t, "new", late.handled, received, publishNumbered(t, next.client, "after both started"))
	next.requireReceivesWhereTheDurableDelivers(t)
}

func TestAnOldBuildThatBindsJustBeforeThisBuildSubscribesIsWaitedOut(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-old-start-subscribe"
	firstHandle, _ := recordingHandler()
	first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-first", firstHandle, testReceiveTiming(), patientLeaseTiming())
	first.awaitState(t, receiveActive, 10*time.Second)
	subject := first.requireReceivesWhereTheDurableDelivers(t)
	stopReceiver(first)
	awaitPushBound(t, first.client, first.consumer, false, "the stopped pod to leave the durable")

	old := connectReleasedBuild(t, uri, first.consumer, "")
	relay := startListenerRelay(t, uri)
	handle, received := recordingHandler()
	next := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	next.lease.now = clocktest.New(time.Now()).Now
	started := make(chan error, 1)
	relay.pause("SUB "+subject, 1, func() { started <- old.start() })
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)
	if err := testwait.Receive(t, "the old build to bind ahead of the new build's subscription", started); err != nil {
		t.Fatalf("start the old build ahead of the new build's subscription: %v", err)
	}
	waitFor(t, "the new build to judge the binding", func() bool {
		state := next.receiver.report().State
		return state == receiveActive || state == receiveAwaitingBinding
	})
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, first.client, "after both started"))
	if state := next.receiver.report().State; state != receiveAwaitingBinding {
		t.Errorf("the new build is %s beside the old build's binding, want it waiting", state)
	}
}

func TestARefusedMoveIsForgottenOnceABindingIsWaitedOut(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-refused-move"
	consumer := bus.ListenerDurable(machineID)
	leaveReleasedPolicy(t, uri, consumer)
	watcher := testnats.Connect(t, uri)
	t.Cleanup(watcher.Close)
	wildcard, err := watcher.Subscribe("_INBOX.*", func(*natsgo.Msg) {})
	if err != nil {
		t.Fatalf("subscribe to every inbox: %v", err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the subscription to every inbox: %v", err)
	}
	link := startListenerRelay(t, uri)
	old := connectReleasedBuild(t, link.relayed, consumer, "")
	relay := startListenerRelay(t, uri)
	timing := testReceiveTiming()
	timing.moveRetry = 2 * time.Second
	handle, received := recordingHandler()
	next := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-new", handle, timing, patientLeaseTiming())
	next.lease.now = clocktest.New(time.Now()).Now
	started := make(chan error, 1)
	relay.pause("$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer, 2, func() { started <- old.start() })
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)
	if err := testwait.Receive(t, "the old build to bind ahead of the new build's second move", started); err != nil {
		t.Fatalf("start the old build ahead of the new build's second move: %v", err)
	}
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	bound := time.Now()
	if err := wildcard.Unsubscribe(); err != nil {
		t.Fatalf("end the subscription to every inbox: %v", err)
	}
	if err := watcher.Flush(); err != nil {
		t.Fatalf("flush the end of the subscription to every inbox: %v", err)
	}
	requireEachHandledOnceBy(t, "old", old.handled, received, publishNumbered(t, next.client, "after the refused move"))
	testwait.WithinPolling(t, 2*timing.moveRetry, testwait.Poll, "the refusal to be older than a refused move is tried", func() bool { return time.Since(bound) >= timing.moveRetry })

	heal := old.loseLink(t, link)
	next.awaitState(t, receiveActive, 10*time.Second)
	heal()
	old.requireSubscribed(t, uri)
	requireEachHandledOnceBy(t, "new", old.handled, received, publishNumbered(t, next.client, "after the link came back"))
	if subject := next.requireReceivesWhereTheDurableDelivers(t); subject == old.binding.Subject {
		t.Errorf("the durable still delivers to %q, the subject the old build is subscribed on", subject)
	}
}

func TestAWildcardSubscriberLeavesTheDurableOnItsSubjectAndThePodReceiving(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		wildcard, machineID string
		transient           bool
	}{
		{wildcard: ">", machineID: "box-wildcard-all"},
		{wildcard: "_INBOX.*", machineID: "box-wildcard-once", transient: true},
	} {
		t.Run(row.wildcard, func(t *testing.T) {
			uri := testnats.URL(t)
			subject := leaveReleasedPolicy(t, uri, bus.ListenerDurable(row.machineID))
			watcher := testnats.Connect(t, uri)
			t.Cleanup(watcher.Close)
			wildcard, err := watcher.Subscribe(row.wildcard, func(*natsgo.Msg) {})
			if err != nil {
				t.Fatalf("subscribe to %s: %v", row.wildcard, err)
			}
			if row.transient {
				var once sync.Once
				if _, err := watcher.Subscribe("$JS.EVENT.ADVISORY.API", func(msg *natsgo.Msg) {
					var call struct {
						Subject  string `json:"subject"`
						Response string `json:"response"`
					}
					if json.Unmarshal(msg.Data, &call) == nil &&
						call.Subject == "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+bus.ListenerDurable(row.machineID) &&
						strings.Contains(call.Response, `"err_code":10013`) {
						once.Do(func() {
							_ = wildcard.Unsubscribe()
							_ = watcher.FlushTimeout(5 * time.Second)
						})
					}
				}); err != nil {
					t.Fatalf("watch the first refused move: %v", err)
				}
			}
			if err := watcher.Flush(); err != nil {
				t.Fatalf("flush the subscription to %s: %v", row.wildcard, err)
			}
			handle, received := recordingHandler()
			timing := testReceiveTiming()
			started := time.Now()
			next := startReceiverRigOnHeldLeaseClock(t, uri, row.machineID, "pod-new", handle, timing, patientLeaseTiming())
			next.awaitState(t, receiveActive, 20*time.Second)
			got := next.requireReceivesWhereTheDurableDelivers(t)
			warnings := linesIn(next.logs.String(), durableUnmovedLine, map[string]any{"level": "WARN", "deliver_subject": subject})
			if row.transient {
				if got == subject || len(warnings) != 0 {
					t.Fatalf("one refusal left the pod on the old subject %q with %d fallback warnings", got, len(warnings))
				}
				old := connectReleasedBuild(t, uri, next.consumer, "")
				if err := old.finishBind(subject); err != nil {
					t.Fatalf("restore the old build on its former subject: %v", err)
				}
				requireEachHandledOnceBy(t, "new", old.handled, received, publishNumbered(t, next.client, "after one refused move"))
			} else {
				if got != subject || len(warnings) != 1 || time.Since(started) < timing.moveRetry {
					t.Fatalf("persistent wildcard: deliver subject=%q want=%q warnings=%d elapsed=%s, want fallback after %s",
						got, subject, len(warnings), time.Since(started), timing.moveRetry)
				}
				requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, next.client, "beside the wildcard"))
			}
		})
	}
}

func TestAMoveTheGrantRefusesIsNamedAtErrorUntilTheGrantReturns(t *testing.T) {
	t.Parallel()
	const machineID = "box-move-refused"
	consumer := bus.ListenerDurable(machineID)
	update := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer
	seed, public := testnats.User(t)
	allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{">"}},
		Subscribe: testnats.GrantRules{Allow: []string{">"}},
	}}
	refusing := allowed
	refusing.Grant.Publish.Deny = []string{update}
	server := testnats.StartGranted(t, refusing)
	subject := leaveReleasedPolicy(t, server.AdminURL, consumer)
	timing := testReceiveTiming()
	handle, received := recordingHandler()
	next := newReceiverRigAs(t, server.URL(), server.URL(), seed, machineID, "pod-new", handle, timing, patientLeaseTiming())
	next.lease.now = clocktest.New(time.Now()).Now
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)

	const tries = 3
	waitFor(t, "the grant to refuse three moves of the durable", func() bool {
		return strings.Count(next.logs.String(), "move the durable consumer to a new deliver subject") >= tries
	})
	named := linesIn(next.logs.String(), durableGrantRefusedLine, map[string]any{"level": "ERROR", "subject": update})
	if len(named) < tries {
		t.Fatalf("the pod named %d of its first %d refused moves at ERROR with the subject %s, want every one:\n%s", len(named), tries, update, next.logs.String())
	}
	wait := timing.durablePoll
	for i, record := range named[:tries] {
		if record["retry_in"] != wait.String() {
			t.Errorf("refusal %d = %v, want retry_in %s", i+1, record, wait)
		}
		wait *= 2
	}

	server.Regrant(t, allowed)
	next.awaitState(t, receiveActive, 10*time.Second)
	requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, next.client, "after the grant returned"))
	if got := next.requireReceivesWhereTheDurableDelivers(t); got == subject {
		t.Errorf("the durable still delivers to %q, the old build's subject", got)
	}
}

var deliverSubjectField = regexp.MustCompile(`"deliver_subject":"[^"]*"`)

func relayKeepingTheSubjectOnce(t *testing.T, target, consumer, subject string) (uri string, kept <-chan struct{}) {
	t.Helper()
	server, err := url.Parse(target)
	if err != nil {
		t.Fatalf("parse NATS URL %q: %v", target, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the rewriting relay: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	relayed := *server
	relayed.Host = listener.Addr().String()
	rewritten := make(chan struct{})
	var once sync.Once
	rewrite := func(payload []byte) []byte {
		once.Do(func() {
			changed := deliverSubjectField.ReplaceAll(payload, []byte(`"deliver_subject":"`+subject+`"`))
			if len(changed) != len(payload) {
				t.Errorf("the update's deliver subject and %q differ in length, so the relay cannot swap them", subject)
				return
			}
			payload = changed
			close(rewritten)
		})
		return payload
	}
	forward := func(client, upstream net.Conn) {
		defer func() {
			_ = client.Close()
			_ = upstream.Close()
		}()
		lines := bufio.NewReader(client)
		for {
			line, payload, fields, err := testnats.ReadMessage(lines, "PUB", "HPUB")
			if err != nil {
				return
			}
			if len(payload) > 0 && fields[1] == "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+consumer {
				payload = rewrite(payload)
			}
			if _, err := upstream.Write(append(line, payload...)); err != nil {
				return
			}
		}
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			upstream, err := net.Dial("tcp", server.Host)
			if err != nil {
				_ = client.Close()
				return
			}
			go func() {
				_, _ = io.Copy(client, upstream)
				_ = client.Close()
			}()
			go forward(client, upstream)
		}
	}()
	return relayed.String(), rewritten
}

func TestAnUpdateAnsweredWithTheOldSubjectDoesNotCountAsTheMove(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-unmoved-answer"
	consumer := bus.ListenerDurable(machineID)
	subject := leaveReleasedPolicy(t, uri, consumer)
	relayed, kept := relayKeepingTheSubjectOnce(t, uri, consumer, subject)
	handle, received := recordingHandler()
	next := newReceiverRigVia(t, relayed, uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming())
	next.lease.now = clocktest.New(time.Now()).Now
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)
	testwait.Receive(t, "the update to reach the server with the durable's old subject", kept)
	next.awaitState(t, receiveActive, 10*time.Second)
	requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, next.client, "after the unmoved answer"))
	next.requireReceivesWhereTheDurableDelivers(t)
}

func TestAMoveWhoseAnswerIsLostHandlesNothingUntilTheDurableIsReadAgain(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-lost-answer"
	consumer := bus.ListenerDurable(machineID)
	subject := leaveReleasedPolicy(t, uri, consumer)
	publisher := connectStreamOwner(t, uri)
	hold := testnats.StartReplyHold(t, uri)
	t.Cleanup(hold.Restore)
	handle, received := recordingHandler()
	next := newReceiverRigVia(t, hold.URL(), uri, machineID, "pod-new", handle, testReceiveTiming(), patientLeaseTiming(), bus.WithReconnectWait(50*time.Millisecond))
	next.lease.now = clocktest.New(time.Now()).Now
	held := hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + "." + consumer)
	next.lease.Start(context.Background(), nil)
	next.receiver.Start(nil)
	testwait.Receive(t, "the answer to the new build's update to be withheld", held.Withheld())

	publishDurable(t, publisher, "while the answer is withheld")
	testwait.WithinPolling(t, 5*time.Second, testwait.Poll, "the durable to push the message to the pod whose update was applied", func() bool {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && info.PushBound && info.NumAckPending == 1
	})
	noneReceived(t, received, 500*time.Millisecond, "the pod that has not read where the durable delivers")
	testwait.WithinPolling(t, 15*time.Second, testwait.Poll, "the new build to give up on the withheld answer", func() bool {
		return strings.Contains(next.logs.String(), "durable subscribe failed; retrying")
	})
	hold.Release()
	next.awaitState(t, receiveActive, 15*time.Second)
	requireEachHandledOnceBy(t, "new", nil, received, []string{"while the answer is withheld"})
	if got := next.requireReceivesWhereTheDurableDelivers(t); got == subject {
		t.Errorf("the durable still delivers to %q, the old build's subject", got)
	}
}

func TestTheTakeoverBoundRunsAcrossEveryBindingTheNewBuildWaitsOut(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-old-link-flaps"
	old := startReleasedBuild(t, uri, bus.ListenerDurable(machineID), "outstanding")
	publishDurable(t, old.client, "outstanding")
	testwait.Receive(t, "the old build to hold a message it has not acknowledged", old.kept)
	timing := testReceiveTiming()
	timing.alarmAfter = 3 * time.Second
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-new", handle, timing, patientLeaseTiming())
	next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	for started := time.Now(); time.Since(started) < timing.alarmAfter; {
		if err := old.binding.Unsubscribe(); err != nil {
			t.Fatalf("end the old build's binding: %v", err)
		}
		if err := old.client.Connection().FlushTimeout(5 * time.Second); err != nil {
			t.Fatalf("flush the end of the old build's binding: %v", err)
		}
		waitFor(t, "the new build to find the durable unbound", func() bool { return next.receiver.report().State != receiveAwaitingBinding })
		if err := old.finishBind(old.binding.Subject); err != nil {
			t.Fatalf("bind the old build again: %v", err)
		}
		next.awaitState(t, receiveAwaitingBinding, 10*time.Second)
	}
	if !testwait.Holds(time.Second, 20*time.Millisecond, func() bool { return durableAlarms(next.logs) == 1 }) {
		t.Fatalf("the new build alarmed %d times within a second of the bound over bindings that each ended sooner, want once", durableAlarms(next.logs))
	}
	if handled := len(received); handled != 0 {
		t.Fatalf("the new build handled %d messages while the old build kept coming back, want none", handled)
	}
}

func replaceTheReceiveConnection(t *testing.T, rig *receiverRig, between func()) {
	t.Helper()
	rig.receiver.rebindMu.Lock()
	resume := sync.OnceFunc(rig.receiver.rebindMu.Unlock)
	defer resume()
	closed := rig.client.ConnectedConn()
	closed.Close()
	waitFor(t, "the receive loop to name a replacement connection", func() bool {
		replacement := rig.client.ConnectedConn()
		return replacement != nil && replacement != closed && rig.receiver.clientConn.Load() == replacement
	})
	between()
}

func TestAHolderWhoseDurableAnotherSubscriberTookEndsItsTermAndWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID string
		take            func(*releasedBuild) error
	}{
		{name: "an old build's policy on the term's subject", machineID: "box-rebind-policy", take: (*releasedBuild).start},
		{name: "this build's policy on another subject", machineID: "box-rebind-subject", take: (*releasedBuild).bindElsewhere},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			handle, received := recordingHandler()
			rig := newReceiverRig(t, uri, row.machineID, "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
			relays := &sessionRelays{delivery: &sessionDelivery{}, bindings: &bindEvidenceHolder{}, logger: rig.receiver.logger}
			rig.receiver.relays = relays
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(context.Background(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			waitFor(t, "control: the active holder to own the session relays before the takeover", relays.owned.Load)
			term := rig.lease.Status().Term
			other := connectReleasedBuild(t, uri, rig.consumer, "")
			replaceTheReceiveConnection(t, rig, func() {
				awaitPushBound(t, other.client, rig.consumer, false, "the durable to lose the closed connection's binding")
				if err := row.take(other); err != nil {
					t.Fatalf("take the durable while the pod has no subscription: %v", err)
				}
				awaitPushBound(t, other.client, rig.consumer, true, "the other subscriber's binding to stand")
			})
			waitFor(t, "the pod to judge the binding it found", func() bool {
				report := rig.receiver.report()
				return report.State == receiveAwaitingBinding || report.State == receiveActive && report.SubscriptionValid
			})
			requireEachHandledOnceBy(t, "old", other.handled, received, publishNumbered(t, other.client, "after the durable was taken"))
			if state := rig.receiver.report().State; state != receiveAwaitingBinding {
				t.Fatalf("the pod is %s beside another subscriber's binding, want it waiting", state)
			}
			if relays.owned.Load() {
				t.Fatal("the pod still owns session relays while waiting out another subscriber's binding")
			}
			rig.awaitRecord(t, "no subscription of the pod that waits", func(record leaseRecord) bool {
				return record.Holder == "pod-a" && !record.Released && !record.Subscribed && !record.StaleBinding
			})

			bustest.Close(t, other.client)
			rig.awaitState(t, receiveActive, 10*time.Second)
			waitFor(t, "the pod to own the session relays again after the other subscriber's binding ended", relays.owned.Load)
			requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, rig.client, "after the binding ended"))
			if status := rig.lease.Status(); !status.Holding || status.Term != term {
				t.Fatalf("the lease after the wait = %+v, want it held since term %d", status, term)
			}
		})
	}
}

func TestAHolderSubscribesAtOnceBesideItsOwnDeadConnection(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-rebind-own"
	leaseTiming := productionLeaseConfig()
	leaseTiming.renewEvery = 500 * time.Millisecond
	handle, received := recordingHandler()
	rig := newReceiverRig(t, uri, machineID, "pod-a", handle, testReceiveTiming(), leaseTiming)
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	subject, term := rig.receiver.report().Subject, rig.lease.Status().Term
	publisher := connectStreamOwner(t, uri)
	unnoticed := testnats.Connect(t, uri)
	t.Cleanup(unnoticed.Close)
	if _, err := unnoticed.Subscribe(subject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("leave the server a dead subscription on the term's subject: %v", err)
	}
	if err := unnoticed.Flush(); err != nil {
		t.Fatalf("flush the dead subscription: %v", err)
	}

	lost := time.Now()
	replaceTheReceiveConnection(t, rig, func() {
		if info := awaitDurableInfo(t, publisher, rig.consumer, true); info.Config.DeliverSubject != subject {
			t.Fatalf("the durable delivers to %q, want the term's subject %q still bound by the dead connection", info.Config.DeliverSubject, subject)
		}
	})
	waitFor(t, "the pod to judge its own dead binding", func() bool {
		report := rig.receiver.report()
		return report.State != receiveActive || report.SubscriptionValid
	})
	publishDurable(t, publisher, "after the silent cut")
	if got := awaitReceived(t, received, leaseReceiveLost, "the pod beside its own dead connection"); got.data != "after the silent cut" || got.delivered != 1 {
		t.Fatalf("the pod received %q as delivery %d, want the message published after the cut on its first delivery", got.data, got.delivered)
	}
	if took := time.Since(lost); took >= leaseReceiveLost {
		t.Fatalf("the pod delivered %s after its connection was lost, want under %s", took, leaseReceiveLost)
	}
	if status := rig.lease.Status(); !status.Holding || status.Term != term {
		t.Fatalf("the lease after the silent cut = %+v, want it held since term %d", status, term)
	}
}

func TestAReconnectInPlaceIsJudgedByTheDurablesPolicy(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machineID string
		during          func(*releasedBuild) error
		probe, refused  bool
		held, moved     bool
	}{
		{name: "control: nothing took the durable", machineID: "box-in-place-kept"},
		{name: "an old build bound it", machineID: "box-in-place-bound", during: (*releasedBuild).start, held: true},
		{name: "an old build bound it and the self-health probe reads it first", machineID: "box-in-place-probed", during: (*releasedBuild).start, probe: true, held: true},
		{name: "an old build bound it and the grant refuses the first read", machineID: "box-in-place-refused", during: (*releasedBuild).start, refused: true, held: true},
		{name: "an old build wrote its policy and has not bound", machineID: "box-in-place-policy", during: (*releasedBuild).writeCurrentPolicy, moved: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			seed, public := testnats.User(t)
			allowed := testnats.GrantedUser{Public: public, Grant: testnats.Grant{
				Publish:   testnats.GrantRules{Allow: []string{">"}},
				Subscribe: testnats.GrantRules{Allow: []string{">"}},
			}}
			server := testnats.StartGranted(t, allowed)
			relay := startListenerRelay(t, server.URL())
			handle, received := recordingHandler()
			rig := newReceiverRigAs(t, relay.relayed, server.URL(), seed, row.machineID, "pod-a", handle, testReceiveTiming(), patientLeaseTiming(), bus.WithReconnectWait(50*time.Millisecond))
			rig.lease.now = clocktest.New(time.Now()).Now
			rig.lease.Start(context.Background(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			subject, term, receiving := rig.requireReceivesWhereTheDurableDelivers(t), rig.lease.Status().Term, rig.term()
			other := connectReleasedBuild(t, server.AdminURL, rig.consumer, "")

			heal := cutInPlace(t, rig.client, relay)
			awaitPushBound(t, other.client, rig.consumer, false, "the durable to lose the cut connection's binding")
			if row.during != nil {
				if err := row.during(other); err != nil {
					t.Fatalf("run the old build while the pod's connection is down: %v", err)
				}
			}
			if row.refused {
				refusing := allowed
				refusing.Grant.Publish.Deny = []string{"$JS.API.CONSUMER.INFO." + bus.Stream + "." + rig.consumer}
				server.Regrant(t, refusing)
			}
			release := func() {}
			if row.probe {
				rig.receiver.rebindMu.Lock()
				release = sync.OnceFunc(rig.receiver.rebindMu.Unlock)
				defer release()
			}
			heal()
			if row.refused {
				waitFor(t, "the grant to refuse the read after the reconnect", func() bool {
					return len(linesIn(rig.logs.String(), "durable read after a reconnect failed; retrying", map[string]any{"level": "WARN"})) > 0
				})
				server.Regrant(t, allowed)
			}
			if row.probe {
				probed := make(chan error, 1)
				ctx := testwait.Context(t)
				go func() { probed <- rig.receiver.probe(ctx) }()
				select {
				case err := <-probed:
					t.Logf("the probe ahead of the reconnect's own check answered %v", err)
				case <-time.After(500 * time.Millisecond):
					t.Log("the probe waits for the reconnect's own check")
				}
				release()
			}

			switch {
			case row.held:
				testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return rig.receiver.report().State == receiveAwaitingBinding })
				requireEachHandledOnceBy(t, "old", other.handled, received, publishNumbered(t, other.client, "after the pod came back"))
				if state := rig.receiver.report().State; state != receiveAwaitingBinding {
					t.Fatalf("the pod is %s beside the old build's binding, want it waiting", state)
				}
				rig.awaitRecord(t, "no subscription of the pod that waits", func(record leaseRecord) bool {
					return record.Holder == "pod-a" && !record.Released && !record.Subscribed && !record.StaleBinding
				})
				bustest.Close(t, other.client)
				rig.awaitState(t, receiveActive, 10*time.Second)
			case row.moved:
				testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
					report := rig.receiver.report()
					return report.State == receiveActive && report.Subject != subject
				})
			}
			requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, rig.client, "once the pod receives alone"))
			got := rig.requireReceivesWhereTheDurableDelivers(t)
			if moved := got != subject; moved != (row.held || row.moved) {
				t.Errorf("the durable delivers to %q after %q, moved %t, want moved %t", got, subject, moved, row.held || row.moved)
			}
			if kept := rig.term() == receiving; kept == (row.held || row.moved) {
				t.Errorf("the pod kept its subscription %t, want kept %t", kept, !row.held && !row.moved)
			}
			if status := rig.lease.Status(); !status.Holding || status.Term != term {
				t.Errorf("the lease after the reconnect = %+v, want it held since term %d", status, term)
			}
		})
	}
}

func TestAnotherBuildsPolicyWithoutAReconnectIsCorrectedInTheSameTerm(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-policy-no-reconnect"
	handle, received := recordingHandler()
	rig := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", handle, testReceiveTiming(), patientLeaseTiming())
	rig.awaitState(t, receiveActive, 10*time.Second)
	subject, receiving := rig.requireReceivesWhereTheDurableDelivers(t), rig.term()
	rig.client.GateOnMarker(nil)
	if err := rig.client.MarkerUnread(); !errors.Is(err, bus.ErrMarkerUnread) {
		t.Fatalf("the marker gate that no reconnect hook has read for = %v, want it shut", err)
	}
	other := connectReleasedBuild(t, uri, rig.consumer, "")
	for try := 1; try <= 3; try++ {
		if err := other.start(); err == nil {
			t.Fatalf("try %d: the old build bound the durable the pod receives", try)
		}
		if info := awaitDurableInfo(t, rig.client, rig.consumer, true); info.Config.AckWait == consumerAckWait {
			t.Fatalf("try %d: the old build's refused start left this build's policy, so the row shows no correction", try)
		}
		if err := rig.receiver.probe(testwait.Context(t)); err != nil {
			t.Fatalf("try %d: the probe over the old build's policy = %v, want nil", try, err)
		}
		if got := rig.requireReceivesWhereTheDurableDelivers(t); got != subject || rig.term() != receiving {
			t.Fatalf("try %d: the durable delivers to %q after %q, same subscription %t; want the pod to keep both", try, got, subject, rig.term() == receiving)
		}
	}
	requireEachHandledOnceBy(t, "new", other.handled, received, publishNumbered(t, rig.client, "after the corrections"))
}

func TestACorrectionWhoseAnswerIsLostEndsTheTermsSubscription(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, machineID, record string }{
		{name: "the pod found no record", machineID: "box-correction-lost"},
		{name: "the pod took a record with a stale binding", machineID: "box-correction-stale", record: `{"holder":"pod-gone","boot":"0123456789abcdef","released":true,"stale_binding":true}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			uri := testnats.URL(t)
			hold := testnats.StartReplyHold(t, uri)
			t.Cleanup(hold.Restore)
			handle, received := recordingHandler()
			rig := newReceiverRigVia(t, hold.URL(), uri, row.machineID, "pod-a", handle, testReceiveTiming(), patientLeaseTiming(), bus.WithReconnectWait(50*time.Millisecond))
			rig.lease.now = clocktest.New(time.Now()).Now
			if row.record != "" {
				putLeaseRecord(t, uri, row.machineID, row.record)
			}
			rig.lease.Start(context.Background(), nil)
			rig.receiver.Start(nil)
			rig.awaitState(t, receiveActive, 10*time.Second)
			subject := rig.requireReceivesWhereTheDurableDelivers(t)
			other := connectReleasedBuild(t, uri, rig.consumer, "")
			if err := other.writeCurrentPolicy(); err != nil {
				t.Fatalf("write the old build's policy: %v", err)
			}
			held := hold.Hold("$JS.API.CONSUMER.CREATE." + bus.Stream + "." + rig.consumer)
			probed := make(chan error, 1)
			ctx := testwait.Context(t)
			go func() { probed <- rig.receiver.probe(ctx) }()
			testwait.Receive(t, "the answer to the probe's correction to be withheld", held.Withheld())
			hold.Cut()
			awaitPushBound(t, other.client, rig.consumer, false, "the durable to lose the cut connection's binding")
			if info := awaitDurableInfo(t, other.client, rig.consumer, false); info.Config.AckWait != consumerAckWait {
				t.Fatalf("the durable's ack wait is %s, want the probe's correction applied before the cut", info.Config.AckWait)
			}
			if err := other.finishBind(subject); err != nil {
				t.Fatalf("finish the bind that the old build looked up before the correction: %v", err)
			}
			awaitPushBound(t, other.client, rig.consumer, true, "the old build's binding under this build's policy")
			hold.Restore()
			t.Logf("the probe whose correction lost its answer = %v", testwait.Receive(t, "the probe to return", probed))

			testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool { return rig.receiver.report().State == receiveAwaitingBinding })
			requireEachHandledOnceBy(t, "old", other.handled, received, publishNumbered(t, other.client, "after the pod came back"))
			if state := rig.receiver.report().State; state != receiveAwaitingBinding {
				t.Fatalf("the pod is %s beside the old build's binding, want it waiting", state)
			}
			bustest.Close(t, other.client)
			rig.awaitState(t, receiveActive, 10*time.Second)
			requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, rig.client, "once the pod receives alone"))
			rig.requireReceivesWhereTheDurableDelivers(t)
		})
	}
}

func TestTheNextHolderWaitsOutAnOldBuildThatTookAKilledHoldersDurable(t *testing.T) {
	t.Parallel()
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken=%t", taken), func(t *testing.T) {
			uri := testnats.URL(t)
			machineID := fmt.Sprintf("box-killed-taken-%t", taken)
			handleFirst, _ := recordingHandler()
			first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-first", handleFirst, testReceiveTiming(), patientLeaseTiming())
			first.awaitState(t, receiveActive, 10*time.Second)
			first.awaitRecord(t, "the killed holder's subscription", func(record leaseRecord) bool { return record.Subscribed })
			old := connectReleasedBuild(t, uri, first.consumer, "")
			first.lease.bucket().Conn().Close()
			first.client.Close()
			awaitPushBound(t, old.client, old.consumer, false, "the killed holder's binding to end")
			if taken {
				if err := old.start(); err != nil {
					t.Fatalf("bind the old build after the holder died: %v", err)
				}
				awaitPushBound(t, old.client, old.consumer, true, "the old build's binding")
			}
			handle, received := recordingHandler()
			next := startReceiverRigTakingAnExpiredRecord(t, uri, machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
			wantState, wantBuild := receiveActive, "new"
			if taken {
				wantState, wantBuild = receiveAwaitingBinding, "old"
			}
			next.awaitState(t, wantState, 10*time.Second)
			requireEachHandledOnceBy(t, wantBuild, old.handled, received, publishNumbered(t, old.client, "after the holder died"))
			if taken {
				bustest.Close(t, old.client)
				next.awaitState(t, receiveActive, 10*time.Second)
				requireEachHandledOnceBy(t, "new", nil, received, publishNumbered(t, next.client, "after the old build ended"))
			}
		})
	}
}

func TestADurableWithAnOperatorBackoffStillDelivers(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-operator-backoff"
	handleFirst, _ := recordingHandler()
	first := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-first", handleFirst, testReceiveTiming(), patientLeaseTiming())
	first.awaitState(t, receiveActive, 10*time.Second)
	stopReceiver(first)
	operator := connectStreamOwner(t, uri)
	config := awaitDurableInfo(t, operator, first.consumer, false).Config
	config.BackOff = []time.Duration{10 * time.Second, 30 * time.Second}
	if _, err := operator.JS().UpdateConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("give the durable an operator backoff: %v", err)
	}
	handle, received := recordingHandler()
	next := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	publishDurable(t, operator, "after the operator update")
	if got := awaitReceived(t, received, 10*time.Second, "the pod to receive despite the operator's backoff"); got.data != "after the operator update" {
		t.Fatalf("the pod received %q, want the message stored after the operator update", got.data)
	}
	info := awaitDurableInfo(t, operator, first.consumer, true)
	if len(info.Config.BackOff) != 0 || info.Config.AckWait != consumerAckWait {
		t.Fatalf("the receiving durable retained backoff %v and ack wait %s", info.Config.BackOff, info.Config.AckWait)
	}
	next.requireReceivesWhereTheDurableDelivers(t)
}

func TestAPodLeavingTheDurableHandsItsQueuedMessagesBack(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	const machineID, inHand = "box-leave-queued", "the message in hand"
	entered, released := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	handler := func(ctx context.Context, msg *natsgo.Msg) {
		if string(msg.Data) == inHand {
			close(entered)
			<-released
		}
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.finalize(false)
	}
	rig := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", handler, testReceiveTiming(), patientLeaseTiming(), bus.WithReconnectWait(50*time.Millisecond))
	rig.lease.now = clocktest.New(time.Now()).Now
	rig.lease.Start(t.Context(), nil)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	old := connectReleasedBuild(t, uri, rig.consumer, "")
	publishDurable(t, old.client, inHand)
	testwait.Receive(t, "the first message to enter the held handler", entered)
	queued := publishNumbered(t, old.client, "queued before the reconnect")
	waitFor(t, "every other message to wait behind the held handler", func() bool { return rig.unsettledCount() == len(queued)+1 })
	heal := cutInPlace(t, rig.client, relay)
	awaitPushBound(t, old.client, rig.consumer, false, "the cut connection's binding to end")
	if err := old.start(); err != nil {
		t.Fatalf("bind the old build during the cut: %v", err)
	}
	heal()
	waitFor(t, "the pod to end its term and give its queue back", func() bool {
		return len(linesIn(rig.logs.String(), "listener receive term ended; stopped receiving the durable", nil)) > 0
	})
	rig.awaitState(t, receiveStandby, 5*time.Second)
	release()
	requireEachHandledOnceBy(t, "old", old.handled, nil, queued)
}
