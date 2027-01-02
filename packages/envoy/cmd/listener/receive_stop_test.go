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

// A holder's graceful stop runs on two connections: the term's subscription is on the main client's
// (durableReceiver.subscribeLocked), and the clean-hand-back mark, the hand-back's last step, is
// written on the lease's own. stopListener closes neither until the hand-back has ended or
// handBackMax has run from the stop's start
// (TestTheStopClosesTheLeaseConnectionOnlyOnceTheHandBackEndsOrItsBoundRunsOut). That wait makes
// no stop longer than its worst case: before the main client's drain the stop spends at most
// stopHTTPGrace, which the receive stop shares with the relays and the HTTP stop, and then the role
// lane's stop on the lane's own connection, stopLaneGrace, and a worst-case hand-back fits inside
// those two budgets together.
func TestTheHandBackFitsTheStopBudgetBeforeTheMainClientsDrain(t *testing.T) {
	t.Parallel()
	if budget := stopHTTPGrace + stopLaneGrace; handBackMax >= budget {
		t.Fatalf("a graceful stop's hand-back takes up to %s, want less than the %s the stop spends at most before the main client's drain (stopHTTPGrace and stopLaneGrace)", handBackMax, budget)
	}
}

// A graceful stop whose hand-back outlasts the receive stop's budget (stopHTTPGrace) closes the
// lease's connection and drains the main client only once that hand-back has ended, or once
// handBackMax has run from the stop's start, whichever comes first, so a hand-back inside its bound
// writes its mark on an open connection however soon the steps between return. The rows run
// stopListener on a fake clock, with a role lane that has nothing to drain and returns at once, and
// a receiver whose loop, the hand-back, the row ends itself. In the first the hand-back is still
// running 10.5 s into the stop, and the stop, past every step before the drain, keeps the lease's
// connection open until the row ends the hand-back. In the second the hand-back never ends, and the
// stop closes the lease's connection at handBackMax and logs that the hand-back was still running.
func TestTheStopClosesTheLeaseConnectionOnlyOnceTheHandBackEndsOrItsBoundRunsOut(t *testing.T) {
	t.Parallel()
	const stillRunning = "the receive stop's hand-back still running at its bound; the lease's close and the main client's drain end it"
	for _, row := range []struct {
		name string
		ends bool
	}{
		{"a hand-back still running 10.5 s into the stop", true},
		{"a hand-back that outlasts handBackMax", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
			handBack, disconnected, lastDrain := make(chan struct{}), make(chan struct{}), make(chan struct{})
			var ended sync.Once
			endHandBack := func() { ended.Do(func() { close(handBack) }) }
			t.Cleanup(endHandBack)
			receiver := &durableReceiver{logger: rig.cfg.logger, stop: func() {}, done: handBack}
			receiver.lease.Store(&lease{disconnect: func() { close(disconnected) }})
			start := rig.clock.Now()
			stopped := make(chan struct{})
			go func() {
				defer close(stopped)
				parts := rig.parts(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() { close(lastDrain) })
				stopListener(rig.cfg.logger, parts, listenerLoops{receiver: receiver})
			}()
			rig.clock.AwaitArmedAt(t, "the receive stop's budget", start.Add(stopHTTPGrace))
			rig.clock.AwaitArmedAt(t, "the hand-back's bound", start.Add(handBackMax))
			rig.clock.Set(start.Add(10500 * time.Millisecond))
			testwait.Receive(t, "the stop to pass every step before the main client's drain", lastDrain)
			select {
			case <-disconnected:
				t.Fatalf("the stop closed the lease's connection 10.5 s into it, with the hand-back still running inside its %s bound", handBackMax)
			case <-time.After(200 * time.Millisecond):
			}
			if row.ends {
				endHandBack()
			} else {
				rig.clock.Set(start.Add(handBackMax))
			}
			testwait.Receive(t, "the stop to close the lease's connection", disconnected)
			testwait.Receive(t, "the stop to end", stopped)
			if warned := strings.Contains(rig.logs.String(), stillRunning); warned == row.ends {
				t.Fatalf("the stop logged %q: %t, want %t:\n%s", stillRunning, warned, !row.ends, rig.logs.String())
			}
		})
	}
}

// A graceful stop gives the message in hand its grace and then cancels its handling, whose handler
// NAKs it with the hand-back delay (handBackCancel); it NAKs every message it has not handled with
// the same delay, in stream order, and marks the lease released and unsettled, keeping its
// subscription until the standby receives. No message is due again before the hand-back delay, so
// none comes straight back to the stopping pod, which hands back only the two it had not handled:
// the standby takes the lease at its next poll, settles, and delivers the stopped pod's messages in
// the order they were published once the hand-back delay has run, with no ack wait.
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
	}, handBackTiming(), testLeaseTiming())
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
		t.Fatalf("the stop took %s, want the 300 ms grace, the release and the standby's take-over", took)
	}
	if handling.Err() == nil {
		t.Fatal("the stop left the message in hand's handling running past its grace")
	}
	if status := active.lease.Status(); status.Holding {
		t.Fatal("the stopped pod still holds the lease")
	}
	end := handBackEnd(t, active)
	if end["handed_back"] != float64(2) || end["linger_end"] != string(lingerEndReceiving) {
		t.Fatalf("the stopped pod's hand-back ended %v, want the two messages it had not handled handed back and the linger ended by the standby receiving", end)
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
	if err := cfg.wakeStore().storeAgentWake(cfg.clk(), cfg.client, cfg.logger, target, bus.MsgIDKey(item), wakeProject{}); err != nil {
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

var leaseLapseLines = []string{
	"listener lease lapsed: its renewals failed for the lease's validity",
	"listener lease lost: another listener holds it",
}

func requireOneLeaseTerm(t *testing.T, rigs ...*receiverRig) {
	t.Helper()
	for _, rig := range rigs {
		requireOneTermOf(t, rig.lease.instance, rig.logs)
	}
}

func requireOneTermOf(t *testing.T, instance string, logs fmt.Stringer) {
	t.Helper()
	t.Cleanup(func() {
		for _, line := range leaseLapseLines {
			if strings.Contains(logs.String(), line) {
				t.Errorf("UNARRANGED: %s logged %q during the row: one of its renewals came later than the lease's validity, so a term the row read is not the one it arranged, and its verdict says nothing of the defect it guards",
					instance, line)
			}
		}
	})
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
	awaitDurableState(t, receiver.client, receiver.consumer, 0, seq)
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
	awaitReceivedPastHandBacks(t, received, "after the hung receipt", 5*time.Second, "the standby after the bounded write wait")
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

// A graceful stop of a holder whose link delivers a second late, with messages the server has
// already pushed to it still on the wire: the stopping pod keeps its subscription, hands back each
// message that reaches it after the stop, and lets go only once the standby receives, so the
// standby delivers every one of them, in the order they were published and before a newer one,
// after the hand-back delay rather than an ack wait. Unsubscribing at the stop leaves those
// messages to come back one ack wait later, behind newer ones; a plain drain of the subscription
// loses one now and then to nats-server, which drops a message whose first delivery is still in its
// send queue when the deliver subject's last subscriber goes.
func TestAGracefulStopOverASlowLinkHandsBackWhatWasOnTheWire(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	uri := testnats.URL(t)
	const machineID = "box-slow-link"
	relay := startListenerRelay(t, uri)
	var activeHandled atomic.Int32
	active := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", func(_ context.Context, msg *natsgo.Msg) {
		activeHandled.Add(1)
		_ = msg.Ack()
	}, handBackTiming(), patientLeaseTiming())
	active.lease.Start(context.Background(), nil)
	active.receiver.Start(nil)
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	requireOneLeaseTerm(t, active, standby)
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})

	relay.delay(time.Second)
	published := []string{"wire one", "wire two", "wire three", "wire four", "wire five"}
	for _, data := range published {
		publishDurable(t, standby.client, data)
	}
	waitFor(t, "the server to have pushed all five to pod-a", func() bool {
		info, err := standby.client.JS().ConsumerInfo(bus.Stream, standby.consumer)
		return err == nil && info.NumAckPending == len(published) && info.NumPending == 0
	})

	stopped := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	t.Logf("pod-a's stop took %s", time.Since(stopped).Round(time.Millisecond))
	if got := activeHandled.Load(); got != 0 {
		t.Fatalf("pod-a handled %d messages, want none: the stop came while all five were on the wire", got)
	}
	end := handBackEnd(t, active)
	if end["handed_back"] != float64(len(published)) || end["linger_end"] != string(lingerEndReceiving) {
		t.Fatalf("pod-a's hand-back ended %v, want all five handed back and the linger ended by the standby receiving", end)
	}
	publishDurable(t, standby.client, "newer")

	for _, want := range append(published, "newer") {
		message := awaitReceived(t, received, 10*time.Second, "the standby's "+want)
		if message.data != want {
			t.Fatalf("the standby delivered %q, want %q: the messages in the order they were published", message.data, want)
		}
		if after := message.at.Sub(stopped); after >= consumerAckWait {
			t.Fatalf("the standby received %q %s after the stop, want it before an ack wait", want, after)
		}
	}
	noneReceived(t, received, time.Second, "after every message was delivered once")
}

// A graceful stop keeps the stopping pod's subscription until the standby's lease record says it
// receives, so the durable is push-bound at every instant of the hand-over, and ends its linger as
// soon as the record says so, well before its cap.
func TestAGracefulStopKeepsItsSubscriptionUntilTheStandbyReceives(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	uri := testnats.URL(t)
	const machineID = "box-linger"
	activeHandle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", activeHandle, handBackTiming(), patientLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
	requireOneLeaseTerm(t, active, standby)
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})
	observer := testnats.Connect(t, uri)
	t.Cleanup(func() { observer.Close() })
	js, err := observer.JetStream()
	if err != nil {
		t.Fatalf("observer JetStream: %v", err)
	}

	var samples, unbound atomic.Int32
	sampling, sampled := make(chan struct{}), make(chan struct{})
	stopSampling := sync.OnceFunc(func() { close(sampling) })
	t.Cleanup(stopSampling)
	go func() {
		defer close(sampled)
		tick := time.NewTicker(50 * time.Millisecond)
		defer tick.Stop()
		for {
			info, err := js.ConsumerInfo(bus.Stream, active.consumer)
			if err == nil {
				samples.Add(1)
				if !info.PushBound {
					unbound.Add(1)
				}
			}
			select {
			case <-sampling:
				return
			case <-tick.C:
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	stopSampling()
	<-sampled
	standby.awaitRecord(t, "pod-b's, subscribed", func(record leaseRecord) bool {
		return record.Holder == "pod-b" && !record.Released && record.Subscribed
	})
	standby.awaitState(t, receiveActive, time.Second)
	if samples.Load() == 0 {
		t.Fatal("the sampler read the durable's consumer info zero times during the hand-over, so the push-bound check proved nothing")
	}
	if got := unbound.Load(); got != 0 {
		t.Fatalf("the durable read not push-bound in %d of %d samples during the hand-over, want push-bound throughout", got, samples.Load())
	}
	info, err := js.ConsumerInfo(bus.Stream, active.consumer)
	if err != nil || !info.PushBound {
		t.Fatalf("the durable after pod-a stopped and pod-b became active: info %v, error %v; want it still push-bound", info, err)
	}
	end := handBackEnd(t, active)
	lingered, _ := end["lingered_ms"].(float64)
	if end["linger_end"] != string(lingerEndReceiving) || lingered >= float64(lingerMax.Milliseconds()) {
		t.Fatalf("pod-a's hand-back ended %v, want its linger ended by the standby receiving, before the %s cap", end, lingerMax)
	}
	if state := active.receiver.report().State; state != receiveStandby {
		t.Fatalf("pod-a's receive loop after its stop: %s, want standby", state)
	}
}

// A graceful stop whose hand-over went through marks it clean for the pod that takes its record:
// its own release wrote that record, its term had no lost node's binding open, its linger read
// the standby receiving, and the server confirmed its drain. The mark is the key
// handback.<durable>.<the released revision> in the listener state bucket, naming the pod that
// wrote it, and it is written after the drain - after the standby is receiving - so the standby
// reads it inside its settle hold rather than at its subscribe.
func TestAGracefulStopMarksTheHandBackForTheRecordItReleased(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	uri := testnats.URL(t)
	const machineID = "box-marked-stop"
	handle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", handle, handBackTiming(), patientLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	standbyHandle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", standbyHandle, testReceiveTiming(), patientLeaseTiming())
	requireOneLeaseTerm(t, active, standby)
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	end := handBackEnd(t, active)
	if end["linger_end"] != string(lingerEndReceiving) || end["hand_back_marked"] != true {
		t.Fatalf("pod-a's hand-back ended %v, want its linger ended by the standby receiving and the hand-over marked", end)
	}

	released := active.lease.current.released
	entry, err := active.lease.kv.Get(active.lease.handBackKey(released))
	if err != nil {
		t.Fatalf("read the mark for revision %d: %v", released, err)
	}
	var mark handBackMark
	if err := json.Unmarshal(entry.Value(), &mark); err != nil {
		t.Fatalf("decode the mark %s: %v", entry.Value(), err)
	}
	if mark.Instance != "pod-a" || mark.Boot != active.lease.boot || mark.Revision != released {
		t.Fatalf("the mark = %+v, want pod-a's boot vouching for revision %d", mark, released)
	}
	if status := standby.lease.Status(); !status.HandBack() || status.Replaced != released {
		t.Fatalf("the standby's lease = %+v, want a hand-back candidate over revision %d", status, released)
	}
	if marked, err := standby.lease.HandBackMarked(context.Background(), standby.lease.Status().Term); !marked || err != nil {
		t.Fatalf("the standby reads its term marked %v (%v), want marked", marked, err)
	}
}

// A stop whose handler ignores its cancel marks nothing, though every other part of the
// hand-over went through: the message that handler holds is settled by nobody and kept alive by
// nobody once the term stops, so it comes back at its ack wait, long after the successor's 3 s
// hold would have ended. The successor holds for the ack wait's cap instead, which is what the
// unwritten mark tells it, and the stop's own line says why it wrote none.
func TestAStopWhoseHandlerIgnoresItsCancelMarksNoHandBack(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	uri := testnats.URL(t)
	const machineID = "box-stuck-handler"
	stuck := make(chan struct{})
	defer close(stuck)
	inHand := make(chan struct{})
	active := startReceiverRig(t, uri, machineID, "pod-a", func(_ context.Context, _ *natsgo.Msg) {
		close(inHand)
		<-stuck
	}, handBackTiming(), patientLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	standbyHandle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", standbyHandle, testReceiveTiming(), patientLeaseTiming())
	waitFor(t, "the standby to read pod-a's lease", func() bool {
		return standby.lease.Status().ActiveInstance == "pod-a"
	})

	publishDurable(t, active.client, "held past its cancel")
	select {
	case <-inHand:
	case <-time.After(5 * time.Second):
		t.Fatal("pod-a never took the message")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	active.logRecord(t, "the message in hand was still being handled after its cancel", 5*time.Second)
	end := handBackEnd(t, active)
	if end["linger_end"] != string(lingerEndReceiving) || end["hand_back_marked"] != false ||
		end["no_mark"] != noMarkHandlerRunning {
		t.Fatalf("pod-a's hand-back ended %v, want its linger ended by the standby receiving, no mark written, and the handler still running as the reason", end)
	}
	released := active.lease.current.released
	if _, err := active.lease.kv.Get(active.lease.handBackKey(released)); !errors.Is(err, natsgo.ErrKeyNotFound) {
		t.Fatalf("the mark for revision %d reads %v, want no such key", released, err)
	}
	taken := standby.lease.Status()
	if !taken.HandBack() || taken.Replaced != released {
		t.Fatalf("the standby's lease = %+v, want a hand-back candidate over revision %d", taken, released)
	}
	hold := standby.logRecord(t, "settle hold ended; delivering the held messages in stream order", 15*time.Second)
	if now := standby.lease.Status(); now.Term != taken.Term {
		t.Fatalf("the standby's lease left term %d for term %d before its settle hold ended (its renewals failed for the lease's validity), so the hold that ended is not the candidate's and says nothing of the hand-back cap; the test holds one term",
			taken.Term, now.Term)
	}
	held, _ := hold["held_ms"].(float64)
	if hold["hand_back_marked"] != false || hold["outcome"] == "handed back" || hold["messages"] != float64(1) || held <= float64(handBackDelay.Milliseconds()+settleMargin.Milliseconds()) {
		t.Fatalf("the standby's settle hold ended %v, want it unmarked, held past the %s hand-back cap and holding the stuck message, which comes back at its ack wait",
			hold, handBackDelay+settleMargin)
	}
}

// A stop writes no mark unless the whole hand-over went through. A linger that ended because no
// other pod had taken the record, or at its cap with a taker that never received, let go of the
// deliver subject with nothing subscribed behind it; a term that subscribed beside a lost node's
// binding releases a record carrying stale_binding, whose messages come back only at their ack
// wait; and a drain whose wait ran out can have left messages the server had already sent
// unreceived. The last two reach their gate only with a successor receiving, which is what ends
// the linger the mark's first gate reads. In each case the pod that takes the record next must
// settle for an ack wait, and an unwritten mark is what tells it so.
func TestAStopMarksNoHandBackWhenItsLingerOrItsTermFellShort(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	for _, row := range []struct {
		name, machineID string
		lingerEnd       lingerEnd
		noMark          string
		taker           bool
		successor       bool
		binding         bool
		swallowDrain    bool
	}{
		{"the linger ended with no pod having taken the record", "box-unmarked-untaken", lingerEndUntaken, noMarkNoSuccessor, false, false, false, false},
		{"the linger ran to its cap with a taker that never received", "box-unmarked-mute", lingerEndTimeout, noMarkNoSuccessor, true, false, false, false},
		{"the term had a lost node's binding open", "box-unmarked-stale", lingerEndReceiving, noMarkRelease, false, true, true, false},
		{"the drain's wait ran out", "box-unmarked-drain", lingerEndReceiving, noMarkUndrained, false, true, false, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			handle, _ := recordingHandler()
			if row.binding {
				putLeaseRecord(t, uri, row.machineID, deadSubscribedHolderRecord)
				bindAsADeadHolder(t, uri, row.machineID)
			}
			busURI := uri
			var relay *listenerRelay
			if row.swallowDrain {
				relay = startListenerRelay(t, uri)
				busURI = relay.relayed
			}
			active := newReceiverRigVia(t, busURI, uri, row.machineID, "pod-a", handle, handBackTiming(), patientLeaseTiming())
			requireOneLeaseTerm(t, active)
			active.lease.Start(context.Background(), nil)
			active.receiver.Start(nil)
			active.awaitState(t, receiveActive, 10*time.Second)
			if row.taker {
				mute := newReceiverRig(t, uri, row.machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
				requireOneLeaseTerm(t, mute)
				mute.lease.Start(context.Background(), nil)
				waitFor(t, "pod-b to read pod-a's lease", func() bool {
					return mute.lease.Status().ActiveInstance == "pod-a"
				})
			}
			if row.successor {
				standbyHandle, _ := recordingHandler()
				standby := startReceiverRig(t, uri, row.machineID, "pod-b", standbyHandle, testReceiveTiming(), patientLeaseTiming())
				requireOneLeaseTerm(t, standby)
				waitFor(t, "pod-b to read pod-a's lease", func() bool {
					return standby.lease.Status().ActiveInstance == "pod-a"
				})
			}
			if relay != nil {
				relay.arm("UNSUB", 1)
			}

			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			active.receiver.Stop(ctx)
			end := handBackEnd(t, active)
			if end["linger_end"] != string(row.lingerEnd) || end["hand_back_marked"] != false || end["no_mark"] != row.noMark {
				t.Fatalf("pod-a's hand-back ended %v, want its linger ended %q and no mark written, stopped by %q", end, row.lingerEnd, row.noMark)
			}
			released := active.lease.current.released
			if _, err := active.lease.kv.Get(active.lease.handBackKey(released)); !errors.Is(err, natsgo.ErrKeyNotFound) {
				t.Fatalf("the mark for revision %d reads %v, want no such key", released, err)
			}
		})
	}
}

// A mark whose write outlasts its wait (handBackMarkWait, 250 ms) is not written, though every
// other part of the hand-over went through: the stop's line says the write failed, the bucket
// holds no mark, and the standby, a hand-back candidate that reads its term unmarked, holds for
// the ack wait's cap rather than ending its hold at the 3 s hand-back cap. Its hold is late, not
// lost: the message the probe leaves outstanding comes back at its ack wait and reaches it. The
// probe is a message pod-a's handler returned from without answering, which the server keeps
// outstanding until its ack wait; the control row, whose mark is written, ends its hold at the
// hand-back cap ahead of it, so the probe shows which cap the hold read.
func TestAMarkWriteThatOutlastsItsWaitMarksNothingAndTheNextHolderHoldsForTheAckWait(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	for _, row := range []struct {
		name     string
		dropMark bool
	}{
		{"the mark's write outlasts its wait", true},
		{"control: the mark is written", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			uri := testnats.URL(t)
			machineID := "box-slow-mark"
			if !row.dropMark {
				machineID = "box-quick-mark"
			}
			relay := startListenerRelay(t, uri)
			probed := make(chan struct{}, 1)
			active := newReceiverRigVia(t, uri, relay.relayed, machineID, "pod-a", func(context.Context, *natsgo.Msg) {
				probed <- struct{}{}
			}, handBackTiming(), patientLeaseTiming())
			active.lease.Start(context.Background(), nil)
			active.receiver.Start(nil)
			active.awaitState(t, receiveActive, 10*time.Second)
			handle, received := recordingHandler()
			standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), patientLeaseTiming())
			waitFor(t, "the standby to read pod-a's lease", func() bool {
				return standby.lease.Status().ActiveInstance == "pod-a"
			})
			answered := relay.dropRequests("receive-test-lease pod-a", "$KV."+bus.ListenerStateBucket+".")
			time.Sleep(3500 * time.Millisecond)
			answered()
			publishDurable(t, active.client, "outstanding")
			testwait.Receive(t, "pod-a's handler to return from the probe without answering it", probed)
			if row.dropMark {
				marks := "$KV." + bus.ListenerStateBucket + "." + bus.ListenerHandBackPrefix(bus.ListenerDurable(machineID))
				t.Cleanup(relay.dropRequests("receive-test-lease pod-a", marks))
			}

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			active.receiver.Stop(ctx)
			end := handBackEnd(t, active)
			released := active.lease.current.released
			_, markErr := standby.lease.kv.Get(active.lease.handBackKey(released))
			hold := standby.settleHoldEnd(t, settleMargin+consumerAckWait+5*time.Second)
			held, _ := hold["held_ms"].(float64)
			if !row.dropMark {
				if end["hand_back_marked"] != true || markErr != nil || hold["outcome"] != "handed back" || held >= float64((consumerAckWait).Milliseconds()) {
					t.Fatalf("control: pod-a's hand-back ended %v, the mark reads %v, and pod-b's hold ended %v; want the mark written and pod-b's hold ended at the hand-back cap, ahead of the probe", end, markErr, hold)
				}
				return
			}
			if end["linger_end"] != string(lingerEndReceiving) || end["hand_back_marked"] != false || end["no_mark"] != noMarkWriteFailed {
				t.Fatalf("pod-a's hand-back ended %v, want its linger ended by the standby receiving and no mark written because the write failed", end)
			}
			active.logRecord(t, "clean hand-back not marked; the next holder settles for an ack wait", time.Second)
			if !errors.Is(markErr, natsgo.ErrKeyNotFound) {
				t.Fatalf("the mark for revision %d reads %v, want no such key", released, markErr)
			}
			if status := standby.lease.Status(); !status.HandBack() || status.Replaced != released {
				t.Fatalf("pod-b's lease = %+v, want a hand-back candidate over revision %d", status, released)
			}
			if hold["hand_back_marked"] != false || hold["outcome"] == "handed back" || hold["messages"] != float64(1) || held <= float64((handBackDelay+settleMargin).Milliseconds()) {
				t.Fatalf("pod-b's settle hold ended %v, want it unmarked, held past the %s hand-back cap and holding the probe", hold, handBackDelay+settleMargin)
			}
			if message := awaitReceived(t, received, consumerAckWait+5*time.Second, "the probe at pod-b"); message.data != "outstanding" {
				t.Fatalf("pod-b delivered %q, want the probe pod-a left outstanding", message.data)
			}
		})
	}
}

// A graceful stop with no other pod to take the lease keeps its subscription for two standby polls
// after its release, then, the record still its own, drains it and returns, leaving the record
// released and unsettled, so whichever pod takes it next settles.
func TestAGracefulStopWithNoOtherPodEndsItsLingerUntaken(t *testing.T) {
	// Not parallel: the stop must end within 1 s past its lingerUntaken wait.
	uri := testnats.URL(t)
	const machineID = "box-alone"
	handle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", handle, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)

	stopped := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	took := time.Since(stopped)
	if took < lingerUntaken || took > lingerUntaken+time.Second {
		t.Fatalf("the stop took %s, want the %s wait for another pod to take the lease and a drain", took, lingerUntaken)
	}
	end := handBackEnd(t, active)
	lingered, _ := end["lingered_ms"].(float64)
	if end["linger_end"] != string(lingerEndUntaken) || lingered < float64(lingerUntaken.Milliseconds()) {
		t.Fatalf("pod-a's hand-back ended %v, want its linger ended by no pod taking the lease after %s", end, lingerUntaken)
	}
	active.awaitRecord(t, "released, unsettled, not subscribed", func(record leaseRecord) bool {
		return record.Holder == "pod-a" && record.Released && record.Unsettled && !record.Subscribed
	})
	if active.lease.Holding() {
		t.Fatal("the stopped pod still holds the lease")
	}
	waitFor(t, "the durable to have no subscriber left", func() bool {
		info, err := active.client.JS().ConsumerInfo(bus.Stream, active.consumer)
		return err == nil && !info.PushBound
	})
}

// A graceful stop whose released lease another pod takes but never receives on keeps its
// subscription to the linger cap, lingerMax after it handed its messages back, then drains it and
// returns.
func TestAGracefulStopLingersToItsCapForATakerThatNeverReceives(t *testing.T) {
	// Not parallel: the stop must end within 1 s past its 3 s linger cap (lingerMax).
	uri := testnats.URL(t)
	const machineID = "box-mute-taker"
	handle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", handle, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	mute := newReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
	mute.lease.Start(context.Background(), nil)
	waitFor(t, "pod-b to read pod-a's lease", func() bool {
		return mute.lease.Status().ActiveInstance == "pod-a"
	})

	stopped := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	active.receiver.Stop(ctx)
	took := time.Since(stopped)
	if took < lingerMax || took > lingerMax+time.Second {
		t.Fatalf("the stop took %s, want the %s linger cap and a drain", took, lingerMax)
	}
	end := handBackEnd(t, active)
	if end["linger_end"] != string(lingerEndTimeout) {
		t.Fatalf("pod-a's hand-back ended %v, want its linger to have run to the %s cap", end, lingerMax)
	}
	if !mute.lease.Holding() {
		t.Fatal("pod-b does not hold the lease pod-a released")
	}
}

// A linger whose cap has already run out when it starts - the deadline is set before the NAK
// batch, and a flush and a release that both ran to their bounds leave it in the past - still
// keeps the subscription for the floor it holds its successor's place with, lingerUntaken and a
// poll after the release: a standby takes a released record at its next poll and needs that long
// to subscribe, and a linger that returned "timeout" at its first read would leave the deliver
// subject to a lost node's binding, or to no subscriber at all, and mark nothing, so every stop
// of a busy machine would hand over at the 7 s cap.
func TestAStoppingPodsLingerHoldsItsFloorThoughItsCapHasRun(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	handle, _ := recordingHandler()
	active := newReceiverRig(t, uri, "box-linger-floor", "pod-a", handle, handBackTiming(), testLeaseTiming())
	timing := active.receiver.timing
	floor := timing.lingerUntaken + timing.lingerPoll
	lingered, how := active.receiver.linger(time.Now())
	if how != lingerEndTimeout || lingered < floor {
		t.Fatalf("a linger past its cap ended %q after %s, want it held for its %s floor first", how, lingered, floor)
	}
}

// A successor that takes the released record while the stopping pod still lingers, but subscribes
// only after that pod has let go, settles for the ack wait's cap. The stopping pod's linger cap is
// set to zero here, standing for a flush and a release that ran to their bounds, so it holds the
// deliver subject only for its floor and ends before it reads pod-b receiving: it writes no mark.
// What the durable pushes between that and the successor's subscribe reaches no subscriber of
// this machine's and comes back only at its ack wait, so the successor's unmarked 7 s hold is
// what keeps that message in its held batch, delivered in stream order before the newer one
// published after it subscribed.
func TestASuccessorThatSubscribesAfterTheLingerLetGoSettlesForTheAckWait(t *testing.T) {
	// Not parallel: pod-b's take must land in the 200 ms before pod-a's linger ends.
	uri := testnats.URL(t)
	const machineID = "box-late-subscriber"
	timing := handBackTiming()
	timing.lingerMax = 0
	active := startReceiverRig(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		<-ctx.Done()
		_ = msg.Nak()
	}, timing, testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	slow := startListenerRelay(t, uri)
	standby := newReceiverRigVia(t, uri, slow.relayed, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())

	published := []string{"in hand", "handed back"}
	for _, data := range published {
		publishDurable(t, active.client, data)
	}
	waitFor(t, "pod-a to hold both messages", func() bool {
		info, err := active.client.JS().ConsumerInfo(bus.Stream, active.consumer)
		return err == nil && info.NumAckPending == len(published)
	})

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		active.receiver.Stop(ctx)
	}()
	released := awaitReleased(t, active)

	takeAt := released.Add(850 * time.Millisecond)
	testwait.WithinPolling(t, timing.lingerUntaken, time.Millisecond, "the late window inside pod-a's linger", func() bool {
		select {
		case <-stopped:
			t.Fatal("pod-a finished stopping before pod-b could take its lease inside the linger")
		default:
		}
		return !time.Now().Before(takeAt)
	})
	time.AfterFunc(300*time.Millisecond, slow.dropRequests("receive-test-lease pod-b", "$KV."+bus.ListenerStateBucket+"."))
	standby.lease.Start(context.Background(), nil)
	testwait.WithinPolling(t, 2*time.Second, 50*time.Millisecond, "pod-b to take the released lease", standby.lease.Holding)
	if took := standby.lease.Status(); !took.HandBack() {
		t.Fatalf("pod-b took the record as %+v: the row needs a hand-back candidate, which only a mark could confirm", took)
	}
	<-stopped
	releasedAt := recordTime(t, active.logRecord(t, "listener lease released", time.Second), "time")
	end := handBackEnd(t, active)
	lingered, _ := end["lingered_ms"].(float64)
	lingerEnded := releasedAt.Add(time.Duration(lingered) * time.Millisecond)
	if took := recordTime(t, standby.logRecord(t, "listener lease acquired", time.Second), "time"); !took.Before(lingerEnded) {
		t.Fatalf("UNARRANGED: pod-b took the released record %s after pod-a released it, and pod-a's linger had ended %s after the release (%v): the row needs the take while pod-a still lingers",
			took.Sub(releasedAt), lingerEnded.Sub(releasedAt), end)
	}
	pushToALostBinding(t, uri, active.client, active.consumer, "lost", len(published)+1)

	standby.receiver.Start(nil)
	subscribed := standby.awaitState(t, receiveActive, 10*time.Second)
	if subscribed.Before(released) {
		t.Fatalf("pod-b subscribed before the release at %s: the row needs it after pod-a let go", released)
	}
	publishDurable(t, standby.client, "newer")

	for _, want := range append(append([]string{}, published...), "lost", "newer") {
		message := awaitReceived(t, received, consumerAckWait+5*time.Second, "pod-b's "+want)
		if message.data != want {
			t.Fatalf("pod-b delivered %q, want %q: the messages in the order they were published", message.data, want)
		}
	}
	noneReceived(t, received, time.Second, "after every message was delivered once")
	if end["hand_back_marked"] != false {
		t.Fatalf("pod-a's hand-back ended %v, want no mark: it let go of the deliver subject before pod-b subscribed", end)
	}
	if end := standby.settleHoldEnd(t, time.Second); end["outcome"] != "settled" || end["messages"] != float64(4) || end["hand_back_marked"] != false {
		t.Fatalf("pod-b's settle hold ended %v, want settled holding all four messages, with no mark seen", end)
	}
}

// A successor whose first subscribe the server never got - its SUB still unsent when the flush
// timed out - is not receiving until a later subscribe lands; then it settles for the ack wait's
// cap and goes on owing its own successor one, though it took a record that reads as a clean
// hand-back. No mark vouches for that hand-over: a stopping pod writes one only once it has read
// its successor receiving, and a subscribe the server never read records nothing. So the hold,
// which starts at the subscribe that landed, does not end at the hand-back delay. A resubscribe
// after that records the term receiving again, which clears no debt, so the record this term
// releases tells the pod after it to wait an ack wait out too.
func TestASuccessorWhoseSubscribeTheServerNeverGotSettlesForTheAckWait(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 1.5 s late.
	uri := testnats.URL(t)
	const machineID = "box-unflushed-sub"
	relay := startListenerRelay(t, uri)
	leaveARetryOutstanding(t, uri, machineID, "retry")
	handle, _ := recordingHandler()
	timing := testReceiveTiming()
	timing.settleCap = 15 * time.Second
	standby := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-b", handle, timing, patientLeaseTiming())
	requireOneLeaseTerm(t, standby)
	if _, err := standby.client.JS().ConsumerInfo(bus.Stream, standby.consumer); err != nil {
		t.Fatalf("read the durable on pod-b's connection: %v", err)
	}
	relay.arm("SUB ", 1)
	putLeaseRecord(t, uri, machineID, `{"holder":"pod-gone","boot":"0123456789abcdef","released":true,"unsettled":true}`)
	standby.lease.Start(context.Background(), nil)
	standby.receiver.Start(nil)

	if acquired := standby.logRecord(t, "listener lease acquired", 15*time.Second); acquired["hand_back"] != true {
		t.Fatalf("pod-b took the record %v, want it taken as a hand-back candidate: the row is about a candidate with no mark", acquired)
	}
	settling := standby.logRecord(t, "listener lease term must settle; receiving at once and holding what arrives until the durable's outstanding messages are in hand", 5*time.Second)
	if settling["cap"] != timing.settleCap.String() {
		t.Fatalf("pod-b's hold = %v, want the ack wait's cap %s: a candidate holds for it until its mark arrives", settling, timing.settleCap)
	}
	standby.logRecord(t, "durable subscribe failed; retrying", 15*time.Second)
	if state := standby.receiver.report().State; state == receiveActive {
		t.Fatalf("pod-b is %s after its subscribe failed, want it not receiving until a subscribe lands", state)
	}
	relay.arm("", 0)
	relay.drop()
	conn := standby.client.Conn
	waitFor(t, "pod-b to notice the dropped link", func() bool { return !conn.IsConnected() })
	waitFor(t, "pod-b to reconnect", conn.IsConnected)
	subscribed := standby.awaitState(t, receiveActive, 15*time.Second)
	if err := standby.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("resubscribe pod-b: %v", err)
	}
	checkThrough := subscribed.Add(handBackDelay + settleMargin + 500*time.Millisecond)
	if testwait.Holds(time.Until(checkThrough), testwait.Poll, func() bool {
		return strings.Contains(standby.logs.String(), "settle hold ended")
	}) {
		t.Fatalf("pod-b's settle hold ended by %s after subscribing with no mark to end it:\n%s", checkThrough.Sub(subscribed), standby.logs.String())
	}
	if err := standby.lease.Release(context.Background()); err != nil {
		t.Fatalf("release pod-b's lease: %v", err)
	}
	entry, err := standby.lease.kv.Get(standby.lease.key)
	if err != nil {
		t.Fatalf("read the lease record: %v", err)
	}
	record, err := decodeLeaseRecord(entry.Value())
	if err != nil {
		t.Fatalf("decode the lease record %s: %v", entry.Value(), err)
	}
	if !record.Released || !record.Unsettled || !record.AckWaitOwed {
		t.Fatalf("the record pod-b released = %+v, want released, unsettled and owing an ack wait", record.leaseFields)
	}
}

func awaitReleased(t *testing.T, rig *receiverRig) time.Time {
	t.Helper()
	testwait.WithinPolling(t, 10*time.Second, 2*time.Millisecond, "the stopping pod's released lease record", func() bool {
		entry, err := rig.lease.kv.Get(rig.lease.key)
		if err != nil {
			return false
		}
		record, err := decodeLeaseRecord(entry.Value())
		return err == nil && record.Holder == rig.lease.instance && record.Released
	})
	return time.Now()
}

func pushToALostBinding(t *testing.T, uri string, client *bus.Client, consumer, data string, pending int) {
	t.Helper()
	info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
	if err != nil {
		t.Fatalf("read the durable: %v", err)
	}
	conn := testnats.Connect(t, uri)
	defer conn.Close()
	sub, err := conn.SubscribeSync(info.Config.DeliverSubject)
	if err != nil {
		t.Fatalf("subscribe as a lost node's binding: %v", err)
	}
	publishDurable(t, client, data)
	if _, err := sub.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the durable did not push %q to the lost binding: %v", data, err)
	}
	if err := sub.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe the lost node's binding: %v", err)
	}
	awaitDurable(t, client, consumer, "the pushed message to stay outstanding with no subscriber", func(info *natsgo.ConsumerInfo) bool {
		return info.NumAckPending == pending && info.NumPending == 0
	})
}
