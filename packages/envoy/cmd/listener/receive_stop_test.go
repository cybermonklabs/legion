package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A holder's graceful stop runs on the main client's connection: the term's subscription is on it
// (durableReceiver.subscribeLocked) and the hand-back drains that subscription, so the main
// client's drain, the last step of stopListener, ends a hand-back still running. Before that drain
// the stop spends at most stopHTTPGrace, which the receive stop shares with the relays and the
// HTTP stop, and then the role lane's stop on the lane's own connection, stopLaneGrace. A
// worst-case hand-back (handBackMax) may use up the relays' and the HTTP stop's share of
// stopHTTPGrace, as the stop's own docs state (stopHTTPGrace, stopListener), but it fits inside
// those two budgets together. Their sum is a bound, not a floor: it is the most the stop spends
// before the main client's drain, so the hand-back ends first whenever the steps before that drain
// run to their bounds; a lane that drains sooner brings that drain sooner, and it ends the
// hand-back with no mark written.
func TestTheHandBackFitsTheStopBudgetBeforeTheMainClientsDrain(t *testing.T) {
	t.Parallel()
	if budget := stopHTTPGrace + stopLaneGrace; handBackMax >= budget {
		t.Fatalf("a graceful stop's hand-back takes up to %s, want less than the %s the stop spends at most before the main client's drain (stopHTTPGrace and stopLaneGrace)", handBackMax, budget)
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
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-handover"
	acks := watchAcks(t, uri)
	inHand := make(chan context.Context, 1)
	var activeHandled atomic.Int32
	active := startReceiverRig(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		activeHandled.Add(1)
		inHand <- ctx
		// A delivery that never answers: it ends only when the stop cancels it, and the handler
		// then asks for its retry, as the delivery handler does a cancelled delivery.
		<-ctx.Done()
		deliveryMessage{mode: durableDelivery, msg: msg, ctx: ctx}.retryAfter(durableRetryDelay)
	}, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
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
	// The term answered on one connection, in order, and the last answer is stream sequence 8's:
	// once it is read, every answer to sequence 7 the term sent has been read before it.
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

// ackBoundSubscription is a subscription on a connection of the test's own to the NATS server at
// uri, which a message built by ackedDelivery answers on, as a delivery answers on the connection
// that received it.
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

// ackedDelivery is delivery delivered of the message at stream sequence stream on consumer, as the
// durable pushes it: its reply is the ack subject an answer to it is published on (ackWatch).
func ackedDelivery(sub *natsgo.Subscription, consumer string, stream, delivered uint64) *natsgo.Msg {
	return &natsgo.Msg{Sub: sub, Reply: fmt.Sprintf("$JS.ACK.%s.%s.%d.%d.%d.0.0", bus.Stream, consumer, delivered, stream, delivered)}
}

// handBackEnd waits for the rig's log record of its hand-back's end and returns it.
func handBackEnd(t *testing.T, rig *receiverRig) map[string]any {
	t.Helper()
	return rig.logRecord(t, "handed the durable's messages back to the next holder", 5*time.Second)
}

// logRecord waits for the rig's log record whose msg is msg and returns it.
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

// A graceful stop of a holder whose link delivers a second late, with messages the server has
// already pushed to it still on the wire: the stopping pod keeps its subscription, hands back each
// message that reaches it after the stop, and lets go only once the standby receives, so the
// standby delivers every one of them, in the order they were published and before a newer one,
// after the hand-back delay rather than an ack wait. Unsubscribing at the stop leaves those
// messages to come back one ack wait later, behind newer ones; a plain drain of the subscription
// loses one now and then to nats-server, which drops a message whose first delivery is still in its
// send queue when the deliver subject's last subscriber goes.
func TestAGracefulStopOverASlowLinkHandsBackWhatWasOnTheWire(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-slow-link"
	relay := startListenerRelay(t, uri)
	var activeHandled atomic.Int32
	active := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-a", func(_ context.Context, msg *natsgo.Msg) {
		activeHandled.Add(1)
		_ = msg.Ack()
	}, handBackTiming(), testLeaseTiming())
	active.lease.Start(context.Background(), nil)
	active.receiver.Start(nil)
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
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
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-linger"
	activeHandle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", activeHandle, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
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
	// Stop the sampler whether the row passes or fails, so a failure before the close below leaves
	// no goroutine reading the consumer's info for ever.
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
	standby.awaitRecord(t, "pod-b's, receiving", func(record leaseRecord) bool {
		return record.Holder == "pod-b" && !record.Released && record.Receiving
	})
	standby.awaitState(t, receiveActive, time.Second)
	time.Sleep(200 * time.Millisecond) // a few samples past the standby's subscription
	stopSampling()
	<-sampled
	if samples.Load() == 0 {
		t.Fatal("the sampler read the durable's consumer info zero times during the hand-over, so the push-bound check proved nothing")
	}
	if got := unbound.Load(); got != 0 {
		t.Fatalf("the durable read not push-bound in %d of %d samples during the hand-over, want push-bound throughout", got, samples.Load())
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
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-marked-stop"
	handle, _ := recordingHandler()
	active := startReceiverRig(t, uri, machineID, "pod-a", handle, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	standbyHandle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", standbyHandle, testReceiveTiming(), testLeaseTiming())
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
	// The standby took that very revision, so the mark it reads is this one.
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
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-stuck-handler"
	// The handler answers neither its delivery's cancel nor the stop: it holds the message past
	// inflightCancelWait, and is let go only once the test is over.
	stuck := make(chan struct{})
	defer close(stuck)
	inHand := make(chan struct{})
	active := startReceiverRig(t, uri, machineID, "pod-a", func(_ context.Context, _ *natsgo.Msg) {
		close(inHand)
		<-stuck
	}, handBackTiming(), testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	standbyHandle, _ := recordingHandler()
	standby := startReceiverRig(t, uri, machineID, "pod-b", standbyHandle, testReceiveTiming(), testLeaseTiming())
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
	hold := standby.logRecord(t, "settle hold ended; delivering the held messages in stream order", 15*time.Second)
	held, _ := hold["held_ms"].(float64)
	if hold["hand_back_marked"] != false || hold["outcome"] == "handed back" || held <= float64(handBackDelay.Milliseconds()+settleMargin.Milliseconds()) {
		t.Fatalf("the standby's settle hold ended %v, want it unmarked and held past the %s hand-back cap, for the ack wait the stuck message comes back at",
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
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	for _, row := range []struct {
		name, machineID string
		lingerEnd       lingerEnd
		// noMark is the gate that must stop the mark, as the hand-back line names it.
		noMark string
		// taker runs a lease without a receive loop, so the record is taken and never received
		// on, and successor a whole pod, which takes the record and receives on it; binding
		// leaves a lost node's push binding open beside the stopping pod's own; swallowDrain
		// holds back everything the stopping pod sends from its drain's UNSUB on, so the server
		// never confirms its subscription closed.
		taker        bool
		successor    bool
		binding      bool
		swallowDrain bool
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
				putLeaseRecord(t, uri, row.machineID, `{"holder":"pod-dead","boot":"0123456789abcdef"}`)
				bindAsADeadHolder(t, uri, row.machineID)
			}
			busURI := uri
			var relay *listenerRelay
			if row.swallowDrain {
				// Only pod-a's bus link goes through the relay: its lease reads the record on a
				// connection of its own, so its linger still sees pod-b receiving while the
				// drain it sends reaches nobody.
				relay = startListenerRelay(t, uri)
				busURI = relay.relayed
			}
			active := newReceiverRigVia(t, busURI, uri, row.machineID, "pod-a", handle, handBackTiming(), testLeaseTiming())
			active.lease.Start(context.Background(), nil)
			active.receiver.Start(nil)
			active.awaitState(t, receiveActive, 10*time.Second)
			if row.taker {
				// A pod that runs a lease and no receive loop: it takes the released record and
				// never subscribes.
				mute := newReceiverRig(t, uri, row.machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())
				mute.lease.Start(context.Background(), nil)
				waitFor(t, "pod-b to read pod-a's lease", func() bool {
					return mute.lease.Status().ActiveInstance == "pod-a"
				})
			}
			if row.successor {
				standbyHandle, _ := recordingHandler()
				standby := startReceiverRig(t, uri, row.machineID, "pod-b", standbyHandle, testReceiveTiming(), testLeaseTiming())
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
	active.awaitRecord(t, "released, unsettled, not receiving", func(record leaseRecord) bool {
		return record.Holder == "pod-a" && record.Released && record.Unsettled && !record.Receiving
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
	// pod-b runs a lease and no receive loop: it takes the released record and never subscribes.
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
	// A flush and a release that both ran to their bounds leave the linger's deadline in the
	// past, which a zero cap stands for: the linger then ends at its floor whatever the successor
	// is doing.
	timing := handBackTiming()
	timing.lingerMax = 0
	active := startReceiverRig(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		// A delivery that never answers: the stop cancels it and the handler NAKs it, so pod-a's
		// linger hands that message back with the delay too.
		<-ctx.Done()
		_ = msg.Nak()
	}, timing, testLeaseTiming())
	active.awaitState(t, receiveActive, 10*time.Second)
	handle, received := recordingHandler()
	standby := newReceiverRig(t, uri, machineID, "pod-b", handle, testReceiveTiming(), testLeaseTiming())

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

	// pod-b takes the released record while pod-a still lingers, as a standby's poll does. Only
	// timing places the take there: pod-a holds the deliver subject for its floor alone,
	// lingerUntaken and a poll (1.05 s) after the release, and the take comes about 850 ms after
	// it, so a take some 200 ms late lands once the linger has ended. The linger ends "timeout"
	// either way, its cap being past, so once pod-a has stopped the row reads the take against the
	// linger's end, as the two pods logged them, and fails as UNARRANGED on a take that missed it.
	time.Sleep(time.Until(released.Add(850 * time.Millisecond)))
	standby.lease.Start(context.Background(), nil)
	testwait.WithinPolling(t, 2*time.Second, 50*time.Millisecond, "pod-b to take the released lease", standby.lease.Holding)
	if took := standby.lease.Status(); !took.HandBack() {
		t.Fatalf("pod-b took the record as %+v: the row needs a hand-back candidate, which only a mark could confirm", took)
	}
	<-stopped
	releasedAt := recordTime(t, active.logRecord(t, "listener lease released", time.Second))
	end := handBackEnd(t, active)
	lingered, _ := end["lingered_ms"].(float64)
	lingerEnded := releasedAt.Add(time.Duration(lingered) * time.Millisecond)
	if took := recordTime(t, standby.logRecord(t, "listener lease acquired", time.Second)); !took.Before(lingerEnded) {
		t.Fatalf("UNARRANGED: pod-b took the released record %s after pod-a released it, and pod-a's linger had ended %s after the release (%v): the row needs the take while pod-a still lingers",
			took.Sub(releasedAt), lingerEnded.Sub(releasedAt), end)
	}
	// pod-a's stop has returned, so its linger ended and it has let go of the deliver subject:
	// what the durable pushes now reaches a binding of a lost node alone.
	pushToALostBinding(t, uri, active.client, active.consumer, "lost", len(published)+1)

	// pod-b subscribes after pod-a let go, as one whose prepare was slow does.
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

// A successor whose subscribe the server never got - its SUB is still unsent when the flush times
// out - settles for the ack wait's cap and goes on owing its own successor one, though it took a
// record that reads as a clean hand-back. No mark vouches for that hand-over: a stopping pod
// writes one only once it has read its successor receiving, and a term whose SUB the server never
// read records nothing. So the hold does not end at the hand-back delay, and what the durable
// pushed meanwhile, which went to no subscriber of this machine's, is waited out. A resubscribe
// that lands later records the term receiving, which clears no debt, so the record this term
// releases tells the pod after it to wait an ack wait out too.
func TestASuccessorWhoseSubscribeTheServerNeverGotSettlesForTheAckWait(t *testing.T) {
	// Not parallel: its test lease lapses if one renewal is 300 ms late.
	uri := testnats.URL(t)
	const machineID = "box-unflushed-sub"
	relay := startListenerRelay(t, uri)
	// A message outstanding for a minute, so the successor's settle hold runs on rather than
	// ending at its first read and clearing the term's debt with it.
	leaveARetryOutstanding(t, uri, machineID, "retry")
	handle, _ := recordingHandler()
	// The hold's cap is left long, so the row's own reads land well inside it: what it is about
	// is that the hold does not end at the hand-back delay with no mark to end it.
	timing := testReceiveTiming()
	timing.settleCap = 15 * time.Second
	standby := newReceiverRigVia(t, relay.relayed, uri, machineID, "pod-b", handle, timing, testLeaseTiming())
	// A request on pod-b's own connection, so nats.go has subscribed its reply inbox before the
	// relay is armed: from here the only SUB on that link is the one begin sends.
	if _, err := standby.client.JS().ConsumerInfo(bus.Stream, standby.consumer); err != nil {
		t.Fatalf("read the durable on pod-b's connection: %v", err)
	}
	// The relay swallows that SUB and everything pod-b sends after it, the flush's PING included,
	// so the subscribe's flush times out and the server never counts the subscription.
	relay.arm("SUB ", 1)
	// A record left by a graceful stop: unsettled, owing nothing, no stale binding. Whether that
	// stop's hand-over went through is the mark's to say, and no mark is written here.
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
	subscribed := standby.awaitState(t, receiveActive, 15*time.Second)

	// The link comes back and pod-b resubscribes, which records the term receiving: the debt the
	// term took on stands all the same, and its release hands it to the pod that takes the record
	// next.
	relay.arm("", 0)
	relay.drop()
	// The connection itself is what the wait reads: a request issued on the dropped link would
	// hold its own JetStream deadline, long past the term's settle hold.
	conn := standby.client.Conn
	waitFor(t, "pod-b to notice the dropped link", func() bool { return !conn.IsConnected() })
	waitFor(t, "pod-b to reconnect", conn.IsConnected)
	if err := standby.receiver.resubscribe(context.Background()); err != nil {
		t.Fatalf("resubscribe pod-b: %v", err)
	}
	// Past the hand-back delay and a second, the hold a marked hand-back would have ended at: no
	// mark came, so pod-b is still holding.
	time.Sleep(time.Until(subscribed.Add(handBackDelay + settleMargin + 500*time.Millisecond)))
	if strings.Contains(standby.logs.String(), "settle hold ended") {
		t.Fatalf("pod-b's settle hold ended inside the hand-back's %s with no mark to end it:\n%s", handBackDelay+settleMargin, standby.logs.String())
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

// awaitReleased waits for the rig's lease record to read released and returns when it did, within
// a few milliseconds of the write: a row that times a successor's take-over against the release
// needs that instant more closely than a renewal's poll gives it.
func awaitReleased(t *testing.T, rig *receiverRig) time.Time {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if entry, err := rig.lease.kv.Get(rig.lease.key); err == nil {
			if record, err := decodeLeaseRecord(entry.Value()); err == nil && record.Released {
				return time.Now()
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("the stopping pod did not release its lease within 10s")
		}
		time.Sleep(2 * time.Millisecond)
	}
}

// pushToALostBinding publishes data to consumer's durable while no pod of the machine is
// subscribed, into a connection of the test's own that takes the push and goes without an ack, as
// a lost node's binding does: nothing hands it back, so it comes back only at its ack wait. It
// returns once the durable has pushed it and holds pending messages outstanding in all.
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
