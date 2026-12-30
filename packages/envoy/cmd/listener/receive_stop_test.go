package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A holder's graceful stop runs inside the share of the stop the shutdown gives the receive stop,
// the relays and the HTTP stop together (stopHTTPGrace): the grace, its cancel's wait, the flush,
// the release and the drain add up to handBackMax, which leaves the HTTP stop a part of it.
func TestTheHandBackFitsInsideTheReceiveStopsShareOfTheStop(t *testing.T) {
	t.Parallel()
	if handBackMax >= stopHTTPGrace {
		t.Fatalf("a graceful stop's hand-back takes up to %s, want less than the %s the shutdown gives the receive stop, the relays and the HTTP stop together", handBackMax, stopHTTPGrace)
	}
}

// A graceful stop gives the message in hand its grace and then cancels its handling, whose handler
// NAKs it with the hand-back delay (handBackCancel); it NAKs every message it has not handled with
// the same delay, in stream order, marks the lease released and unsettled, and drains its
// subscription. No message is due again while the subscription goes, so the server pushes none at
// a deliver subject with no subscriber, which would leave it to its ack wait: the standby takes the
// lease at its next poll, settles, and delivers the stopped pod's messages in the order they were
// published once the hand-back delay has run, with no ack wait.
func TestAGracefulStopHandsWhatItHeldBackAndReleasesTheLeaseToTheStandby(t *testing.T) {
	uri := testnats.URL(t)
	const machineID = "box-handover"
	acks := watchAcks(t, uri)
	inHand := make(chan context.Context, 1)
	var activeHandled atomic.Int32
	active := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		activeHandled.Add(1)
		inHand <- ctx
		<-ctx.Done()
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.retryAfter(durableRetryDelay)
	}, testReceiveTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})

	published := []string{"first", "second", "third"}
	sequences := make([]uint64, len(published))
	for i, data := range published {
		sequences[i] = publishDurable(t, active.client, data)
	}
	var handling context.Context
	select {
	case handling = <-inHand:
	case <-time.After(5 * time.Second):
		t.Fatal("the active pod never took the first message")
	}
	waitFor(t, "the active pod to hold all three messages", func() bool {
		info, err := active.client.JS().ConsumerInfo(bus.Stream, active.consumer)
		return err == nil && info.NumAckPending == 3
	})

	stopped := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	if took := time.Since(stopped); took > 3*time.Second {
		t.Fatalf("the stop took %s, want the 300 ms grace, the flush, the release and the drain", took)
	}
	if handling.Err() == nil {
		t.Fatal("the stop left the message in hand's handling running past its grace")
	}
	if status := active.lease.Status(); status.Holding {
		t.Fatal("the stopped pod still holds the lease")
	}
	end := handBackEnd(t, active)
	if end["handed_back"] != float64(2) {
		t.Fatalf("the stopped pod's hand-back ended %v, want the two messages it had not handled handed back", end)
	}
	for i, data := range published {
		if answer := acks.answer(t, active.consumer, sequences[i], 1); !answer.waited(handBackDelay) {
			t.Fatalf("the stopped pod answered %q with %s, want a NAK with the %s hand-back delay", data, answer, handBackDelay)
		}
	}

	for _, want := range published {
		message := awaitReceived(t, received, 5*time.Second, "the standby's "+want)
		if message.data != want || message.delivered < 2 {
			t.Fatalf("the standby received %q as delivery %d, want %q redelivered", message.data, message.delivered, want)
		}
		if after := message.at.Sub(stopped); after >= consumerAckWait {
			t.Fatalf("the standby received %q %s after the stop, want it after the hand-back delay rather than the ack wait", want, after)
		}
	}
	noneReceived(t, received, time.Second, "after the three messages")
	if status := standby.lease.Status(); !status.Holding || status.How != leaseTakenReleased || !status.Settle {
		t.Fatalf("the standby's lease after the stop: %+v, want held, taken from a released record, settling", status)
	}
	if got := activeHandled.Load(); got != 1 {
		t.Fatalf("the stopped pod handled %d messages, want only the first", got)
	}
}

// The retry a handler asks for of a message whose handling the receiver cancelled waits the delay
// the cancel carries (deliveryMessage.retryAfter, cancelledRetryDelay): a holder's graceful stop
// cancels with the hand-back delay (handBackCancel), any other shutdown with none, and a handling
// nobody cancelled keeps the delay its path asked for.
func TestARetryOfACancelledHandlingWaitsTheDelayItsCancelCarries(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	acks := watchAcks(t, uri)
	sub := ackBoundSubscription(t, uri)
	const consumer = "listener-box-retry"
	for _, row := range []struct {
		name   string
		stream uint64
		cancel func(context.CancelCauseFunc)
		want   time.Duration
	}{
		{"not cancelled", 1, func(context.CancelCauseFunc) {}, durableRetryDelay},
		{"cancelled by a shutdown", 2, func(cancel context.CancelCauseFunc) { cancel(nil) }, 0},
		{"cancelled by a hand-back", 3, func(cancel context.CancelCauseFunc) { cancel(handBackCancel{delay: handBackDelay}) }, handBackDelay},
	} {
		ctx, cancel := context.WithCancelCause(context.Background())
		row.cancel(cancel)
		deliveryMessage{mode: durableDelivery, msg: ackedDelivery(sub, consumer, row.stream, 1), ctx: ctx}.retryAfter(durableRetryDelay)
		cancel(nil)
		if answer := acks.answer(t, consumer, row.stream, 1); !answer.waited(row.want) {
			t.Errorf("%s: the retry answered %s, want a NAK with a delay of %s", row.name, answer, row.want)
		}
	}
}

// A term handing its messages back NAKs each message that reaches its intake from then on with the
// hand-back delay rather than queue it (receiveTerm.intake, handBackLocked): a stream sequence's
// first arrival counts as handed back and each repeat as renaked, up to handBackNaksMax NAKs of
// one sequence, and a repeat past that is dropped with neither ack nor NAK, to come back at its
// ack wait. It leaves nothing queued or unsettled.
func TestAHandingBackTermNaksWhatReachesItWithTheDelayUpToTheCap(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	acks := watchAcks(t, uri)
	sub := ackBoundSubscription(t, uri)
	const consumer = "listener-box-hand-back"
	term := &receiveTerm{queue: make(chan *natsgo.Msg, 8), unsettled: map[*natsgo.Msg]struct{}{}, closing: make(chan struct{})}
	term.handBack(handBackDelay)
	for delivered := uint64(1); delivered <= handBackNaksMax+1; delivered++ {
		term.intake(ackedDelivery(sub, consumer, 7, delivered))
	}
	term.intake(ackedDelivery(sub, consumer, 8, 1))
	if naked, renaked, dropped := term.handBackCounts(); naked != 2 || renaked != handBackNaksMax-1 || dropped != 1 {
		t.Fatalf("the term counts %d handed back, %d renaked and %d dropped, want 2, %d and 1", naked, renaked, dropped, handBackNaksMax-1)
	}
	if queued, unsettled := len(term.queue), term.unsettledCount(); queued != 0 || unsettled != 0 {
		t.Fatalf("the term left %d messages queued and %d unsettled, want none", queued, unsettled)
	}
	if answer := acks.answer(t, consumer, 8, 1); !answer.waited(handBackDelay) {
		t.Fatalf("the term answered stream sequence 8 with %s, want a NAK with the %s hand-back delay", answer, handBackDelay)
	}
	answers := acks.of(consumer, 7)
	if len(answers) != handBackNaksMax {
		t.Fatalf("the term answered stream sequence 7 %d times (%v), want %d NAKs and the repeat past them dropped", len(answers), answers, handBackNaksMax)
	}
	for i, answer := range answers {
		if answer.delivered != uint64(i+1) || !answer.waited(handBackDelay) {
			t.Fatalf("the term's answer %d to stream sequence 7 is %s, want a NAK of delivery %d with the %s hand-back delay", i+1, answer, i+1, handBackDelay)
		}
	}
}

//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestATermWritesOneLineForEachAnswerItSends(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "hand-back", time.Hour)
	uri := testnats.URL(t)
	client := connectStreamOwner(t, uri)
	sub := ackBoundSubscription(t, uri)
	const durable = "listener-box-lines"
	term := &receiveTerm{
		receiver:  &durableReceiver{durableReceiverOptions: durableReceiverOptions{client: client, consumer: durable}},
		queue:     make(chan *natsgo.Msg, 8),
		unsettled: map[*natsgo.Msg]struct{}{},
		closing:   make(chan struct{}),
	}
	requireOutcomes := func(what string, stream, delivered uint64, want ...string) {
		t.Helper()
		if got := durableOutcomesOf(t, lines, durable, stream, delivered); !slices.Equal(got, want) {
			t.Errorf("%s has the outcomes %v in the lines, want %v", what, got, want)
		}
	}

	queued := ackedDelivery(sub, durable, 6, 1)
	term.intake(queued)
	if err := term.answer(queued, durableProgress, 0); err != nil {
		t.Fatalf("send a progress note: %v", err)
	}
	requireOutcomes("a progress note", 6, 1)
	term.handBack(handBackDelay)
	if err := term.answer(queued, durableAck, 0); !errors.Is(err, natsgo.ErrMsgAlreadyAckd) {
		t.Fatalf("answer a message already handed back: %v, want %v", err, natsgo.ErrMsgAlreadyAckd)
	}
	requireOutcomes("a queued message handed back once", 6, 1, "nak")

	for delivered := uint64(1); delivered <= handBackNaksMax+1; delivered++ {
		term.intake(ackedDelivery(sub, durable, 7, delivered))
	}
	for delivered := uint64(1); delivered <= handBackNaksMax; delivered++ {
		requireOutcomes("a repeat handed back", 7, delivered, "nak")
	}
	requireOutcomes("a repeat dropped past the cap", 7, handBackNaksMax+1)

	client.Close()
	term.intake(ackedDelivery(sub, durable, 8, 1))
	requireOutcomes("a hand-back that a closed connection did not send", 8, 1)
}

func ackBoundSubscription(t *testing.T, uri string) *natsgo.Subscription {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("receive-test.answers")
	if err != nil {
		t.Fatalf("subscribe for the answers' connection: %v", err)
	}
	return sub
}

func TestAStopHandsBackAnUndecidedMessagePastItsTwentiethDelivery(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	acks := watchAcks(t, uri)
	pod := newUndecidedPod(t, uri, "pod-a")
	pod.read(t, "session")
	pod.ahead.Store(int64(2 * undecidedDelayMax))
	inHand := make(chan struct{})
	decide := pod.handler
	pod.handler = func(ctx context.Context, msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the delivery's metadata: %v", err)
			return
		}
		if meta.NumDelivered <= consumerMaxDeliver {
			if err := msg.Nak(); err != nil {
				t.Errorf("send delivery %d back: %v", meta.NumDelivered, err)
			}
			return
		}
		close(inHand)
		<-ctx.Done()
		decide(ctx, msg)
	}
	pod.start(t)
	handle, received := recordingHandler()
	next := startReceiverRig(t, uri, undecidedMachine, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	waitFor(t, "the next pod to read the lease", func() bool { return next.lease.Status().ActiveInstance == "pod-a" })

	sequence := pod.publish(t, followedTeamTopic, "past-20-at-the-stop")
	testwait.Receive(t, "the pod to have the message's 21st delivery in hand", inHand)
	stopReceiver(pod.receiverRig)
	if answer := acks.answer(t, pod.consumer, sequence, consumerMaxDeliver+1); !answer.waited(handBackDelay) {
		t.Fatalf("the stopping pod answered %s, want the message handed back for %s", answer, handBackDelay)
	}
	if message := awaitReceived(t, received, 2*consumerAckWait, "the next pod"); message.delivered < consumerMaxDeliver+2 {
		t.Fatalf("the next pod received delivery %d, want delivery %d or later", message.delivered, consumerMaxDeliver+2)
	}
}

func TestAStoppedSessionsWakeIsStoredOnceWhenTheStandbyTakesItsWaitingCopy(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	harness := unplaceableHarness(t)
	acks := watchAcks(t, uri)
	const machineID, target = "box-waiting-wake", "ses_waiting_takeover"
	const window = time.Hour
	var ahead atomic.Int64
	start := func(instance string) *receiverRig {
		cfg := harness.config
		cfg.unplaceableRetryWindow = window
		cfg.deferredUnplaceable = newUnplaceableDeferrals(window)
		cfg.undecided = newUndecidedMessages(&firstReadiness{})
		cfg.now = func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) }
		timing := testReceiveTiming()
		timing.settleCap = 100 * time.Millisecond
		rig := newReceiverRig(t, uri, machineID, instance, jetStreamDeliveryHandler(cfg), timing, patientLeaseTiming())
		rig.receiver.undecided = cfg.undecided
		rig.lease.Start(t.Context(), nil)
		rig.receiver.Start(nil)
		return rig
	}
	active := start("pod-a")
	active.awaitState(t, receiveActive, 10*time.Second)
	standby := start("pod-b")
	waitFor(t, "the standby to read the active pod's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})
	item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "waiting-takeover")
	stored, err := harness.client.PublishAckWithin(testwait.Context(t), item)
	if err != nil {
		t.Fatal(err)
	}
	first := acks.answer(t, active.consumer, stored.Sequence, 1)
	if !first.waited(window) {
		t.Fatalf("the active pod answered %s, want the agent wait %s", first, window)
	}
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Fatalf("the stream holds %d wake reports while the message waits, want none", got)
	}
	stopReceiver(active)
	standby.awaitState(t, receiveActive, 10*time.Second)
	ahead.Store(int64(2 * window))
	acks.redeliverNow(t, first)
	if answer := acks.answer(t, standby.consumer, stored.Sequence, 2); !answer.acknowledged() {
		t.Fatalf("the standby answered %s after the wait, want an acknowledgement", answer)
	}
	awaitDurableState(t, harness.client, standby.consumer, 0, stored.Sequence)
	if got := storedWakeCount(t, harness.client); got != 1 {
		t.Fatalf("the stream holds %d wake reports after the standby decided the waiting copy, want one", got)
	}
	cfg := harness.config
	if err := cfg.wakeStore.storeAgentWake(cfg.clk(), cfg.client, cfg.logger, target, bus.MsgIDKey(item), wakeProject{}); err != nil {
		t.Fatal(err)
	}
	if got := storedWakeCount(t, harness.client); got != 1 {
		t.Fatalf("the stream holds %d wake reports after the same message was decided again, want one", got)
	}
}

func ackedDelivery(sub *natsgo.Subscription, consumer string, stream, delivered uint64) *natsgo.Msg {
	return &natsgo.Msg{Sub: sub, Reply: fmt.Sprintf("$JS.ACK.%s.%s.%d.%d.%d.0.0", bus.Stream, consumer, delivered, stream, delivered)}
}

func handBackEnd(t *testing.T, rig *receiverRig) map[string]any {
	t.Helper()
	return rig.logRecord(t, "handed the durable's messages back to the next holder", 5*time.Second)
}

func (rig *receiverRig) logRecord(t *testing.T, msg string, within time.Duration) map[string]any {
	t.Helper()
	var found map[string]any
	testwait.WithinPolling(t, within, 50*time.Millisecond, "the log record "+msg, func() bool {
		for line := range strings.SplitSeq(rig.logs.String(), "\n") {
			var record map[string]any
			if json.Unmarshal([]byte(line), &record) == nil && record["msg"] == msg {
				found = record
				return true
			}
		}
		return false
	})
	return found
}

func TestAGracefulStopAfterConnectionReplacementHandsQueuedMessagesBackOnTheCurrentConnection(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machineID = "box-replaced-handback"
	const inHand = "in hand before replacement"
	timing := testReceiveTiming()
	timing.inProgressEvery = 250 * time.Millisecond
	entered := make(chan struct{})
	markEntered := sync.OnceFunc(func() { close(entered) })
	active := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		markEntered()
		<-ctx.Done()
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.retryAfter(durableRetryDelay)
	}, timing, patientLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})
	publisher := connectStreamOwner(t, uri)
	published := []string{inHand, "queued first", "queued second"}
	publishDurable(t, publisher, inHand)
	testwait.Receive(t, "the active pod to take the first message", entered)
	publishDurable(t, publisher, "queued first")
	publishDurable(t, publisher, "queued second")
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "every message to reach the old connection's queue", func() bool {
		return active.unsettledCount() == len(published)
	})
	replaceTheReceiveConnection(t, active, func() {
		awaitPushBound(t, publisher, active.consumer, false, "the closed connection's binding to end")
	})
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the same term to subscribe on the replacement connection", func() bool {
		report := active.receiver.report()
		return report.State == receiveActive && report.SubscriptionValid
	})
	stopped := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	for _, want := range published {
		message := awaitReceived(t, received, 2*consumerAckWait, "the standby's "+want)
		if message.data != want || message.delivered < 2 {
			t.Fatalf("the standby received %q as delivery %d, want %q redelivered", message.data, message.delivered, want)
		}
		if after := message.at.Sub(stopped); after >= consumerAckWait-time.Second {
			t.Fatalf("the standby received %q %s after the stop, want it after the %s hand-back delay rather than the %s ack wait", want, after, handBackDelay, consumerAckWait)
		}
	}
}

type stopLeaseWrite struct {
	jetstream.KeyValue
	first   sync.Once
	release func()
}

func (k *stopLeaseWrite) Update(ctx context.Context, key string, value []byte, revision uint64) (uint64, error) {
	if record, err := decodeLeaseRecord(value); err == nil && record.Released {
		k.first.Do(k.release)
	}
	return k.KeyValue.Update(ctx, key, value, revision)
}

type stopAnswerAcker struct {
	bus.SessionAcker
	answered func()
}

func (a stopAnswerAcker) Ack() error {
	err := a.SessionAcker.Ack()
	if err == nil {
		a.answered()
	}
	return err
}

func receiverForStopWrites(t *testing.T, rig *relayRig, release func()) *receiverRig {
	t.Helper()
	receiver := newReceiverRig(t, rig.url, rig.relays.machineID, "pod-writing", func(_ context.Context, msg *natsgo.Msg) {
		_ = msg.Ack()
	}, testReceiveTiming(), patientLeaseTiming())
	receiver.receiver.relays = rig.relays
	kv := receiver.lease.bucket()
	receiver.lease.kv = bus.NewKeyValue(kv.Legacy(), &stopLeaseWrite{KeyValue: kv.WatchHandle(), release: release}, kv.Streams())
	receiver.lease.now = clocktest.New(time.Now()).Now
	receiver.lease.Start(context.Background(), nil)
	receiver.receiver.Start(nil)
	receiver.awaitState(t, receiveActive, 10*time.Second)
	return receiver
}

func startStopWrites(t *testing.T, rig *receiverRig) <-chan struct{} {
	t.Helper()
	stopped := make(chan struct{})
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), stopHTTPGrace)
		defer cancel()
		rig.receiver.Stop(ctx)
		close(stopped)
	}()
	t.Cleanup(func() {
		select {
		case <-stopped:
		case <-time.After(stopHTTPGrace + time.Second):
			t.Error("the receiver's clean stop did not return")
		}
	})
	return stopped
}

func finishStopWriteBeforeRelease(t *testing.T, relays *sessionRelays, released <-chan bool, finish func()) {
	t.Helper()
	select {
	case <-relays.loopDone:
	case complete := <-released:
		t.Fatalf("the lease release began before the relays stopped, write complete: %t", complete)
	case <-time.After(5 * time.Second):
		t.Fatal("the clean stop neither stopped the relays nor released the lease")
	}
	finish()
	if complete := testwait.Receive(t, "the lease release after the relay write", released); !complete {
		t.Fatal("the clean stop released its lease before the answered frame's write and acknowledgement completed")
	}
}

func TestACleanStopWaitsForAnOwedRoleReceiptBeforeReleasingTheLease(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_stop_receipt", "stop-receipt", "legion-outbox:1239"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	writing, resume, answered := make(chan struct{}), make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(writing) })
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	next := rig.relays.cfg.publishDeadLetter
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, topic string, item contracts.Envelope, id string) error {
		entered()
		<-resume
		return next(ctx, topic, item, id)
	}
	released := make(chan bool, 1)
	receiver := receiverForStopWrites(t, rig, func() {
		select {
		case <-answered:
			released <- true
		default:
			released <- false
		}
	})
	standIn := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	withHeldRelayFrame(t, rig, frame, func(held *relayFrame) {
		held.acker = stopAnswerAcker{SessionAcker: held.acker, answered: sync.OnceFunc(func() { close(answered) })}
	})
	standIn.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the owed role receipt to reach its blocked publisher", writing)
	stopped := startStopWrites(t, receiver)
	finishStopWriteBeforeRelease(t, rig.relays, released, finish)
	testwait.Receive(t, "the clean stop to return", stopped)
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}

//nolint:paralleltest // The lease release must complete within two seconds while the receipt write is held.
func TestACleanStopBoundsAHungRoleReceiptBeforeTheStandbyTakesOver(t *testing.T) {
	const holder, role, key = "ses_stop_receipt_hung", "stop-receipt-hung", "legion-outbox:1240"
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	writing, resume := make(chan struct{}), make(chan struct{})
	entered := sync.OnceFunc(func() { close(writing) })
	finish := sync.OnceFunc(func() { close(resume) })
	defer finish()
	next := rig.relays.cfg.publishDeadLetter
	rig.relays.cfg.publishDeadLetter = func(ctx context.Context, topic string, item contracts.Envelope, id string) error {
		entered()
		<-resume
		return next(ctx, topic, item, id)
	}
	released := make(chan struct{}, 1)
	receiver := receiverForStopWrites(t, rig, func() { released <- struct{}{} })
	standIn := startSessionStandIn(t, rig.url, holder, nil)
	rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
	item, header, id := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig, holder, item, header)
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	standIn.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the owed role receipt to block", writing)
	started := time.Now()
	stopped := startStopWrites(t, receiver)
	select {
	case <-rig.relays.loopDone:
	case <-released:
		t.Fatal("the clean stop released the lease without stopping the relays and waiting for the blocked receipt")
	case <-time.After(2 * time.Second):
		t.Fatal("the clean stop neither stopped the relays nor released the lease")
	}
	select {
	case <-released:
	case <-time.After(2 * time.Second):
		t.Fatal("a hung role receipt held the lease release for more than two seconds")
	}
	if waited := time.Since(started); waited < 100*time.Millisecond {
		t.Errorf("the lease release began after %s with the receipt still blocked; want a short grace for its write", waited)
	}
	handle, received := recordingHandler()
	standby := startReceiverRigOnHeldLeaseClock(t, rig.url, rig.relays.machineID, "pod-next", handle, testReceiveTiming(), patientLeaseTiming())
	standby.awaitState(t, receiveActive, 5*time.Second)
	if status := standby.lease.Status(); status.How != leaseTakenReleased {
		t.Fatalf("the standby took the lease by %s, want a clean release", status.How)
	}
	publishDurable(t, standby.client, "after the hung receipt")
	if message := awaitReceived(t, received, 5*time.Second, "the standby after the bounded write wait"); message.data != "after the hung receipt" {
		t.Fatalf("the standby received %q", message.data)
	}
	testwait.Receive(t, "the bounded clean stop to return", stopped)
	if pending, err := rig.consumers.Info(testwait.Context(t), holder); err != nil || pending.NumAckPending != 1 {
		t.Fatalf("the blocked receipt's consumer = %+v, %v; want the answered frame still pending", pending, err)
	}
	finish()
	if !rig.relays.lines.wait(testwait.Context(t)) {
		t.Fatal("the receipt write did not finish after cleanup released it")
	}
	awaitAcked(t, rig.consumers, holder, seq)
	requireReceipt(t, rig, item, id, key, holder, role)
}
