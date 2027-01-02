package main

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
)

func TestAMessageToASessionWithNoRecordKeepsItsWaitAcrossATakeover(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		delivered uint64
		age       time.Duration
		window    time.Duration
		wait      time.Duration
		unread    bool
		young     bool
	}{
		{name: "a first delivery older than the wait waits the whole of it", delivered: 1, age: 10 * time.Minute, window: time.Minute, wait: time.Minute},
		{name: "a young first delivery waits the whole of it", delivered: 1, age: 20 * time.Second, window: time.Minute, wait: time.Minute},
		{name: "a young second delivery waits the rest", delivered: 2, age: 20 * time.Second, window: time.Minute, wait: 40 * time.Second},
		{name: "a young third delivery waits the rest", delivered: 3, age: 45 * time.Second, window: time.Minute, wait: 15 * time.Second},
		{name: "a redelivery as old as the wait is decided", delivered: 2, age: time.Minute, window: time.Minute},
		{name: "a redelivery older than the wait is decided", delivered: 2, age: 10 * time.Minute, window: time.Minute},
		{name: "a redelivery stored ahead of this pod's clock waits no longer than the wait", delivered: 2, age: -time.Second, window: time.Minute, wait: time.Minute},
		{name: "the handler's last try is decided however young", delivered: 20, age: time.Second, window: time.Minute},
		{name: "a delivery past 20 in a young term waits 30 s", delivered: 201, age: 5 * time.Second, window: time.Minute, wait: 30 * time.Second, young: true},
		{name: "a first delivery with no wait set is decided", delivered: 1, age: time.Second},
		{name: "a redelivery under a negative wait is decided", delivered: 2, age: time.Second, window: -time.Second},
		{name: "a delivery with no metadata is decided", delivered: 1, age: time.Second, window: time.Minute, unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const consumer, target, seq = "listener-agent-wait", "ses_agent_wait", uint64(7)
			harness := unplaceableHarness(t)
			acks := watchHarnessAcks(t)
			sub := ackBoundSubscription(t, testnats.URL(t))
			now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
			cfg := harness.config
			cfg.now = func() time.Time { return now }
			if row.young {
				cfg.undecided.begin(0, 0, now)
			}
			cfg.unplaceableRetryWindow = row.window
			cfg.deferredUnplaceable = newUnplaceableDeferrals(row.window)
			message := deliveryMessage{
				mode: durableDelivery,
				msg:  ackedDelivery(sub, consumer, seq, row.delivered),
				ctx:  context.Background(),
			}
			if !row.unread {
				message.metadata = &natsgo.MsgMetadata{
					NumDelivered: row.delivered,
					Timestamp:    now.Add(-row.age),
					Sequence:     natsgo.SequencePair{Stream: seq},
				}
			}

			noRecordAgentDelivery(cfg, message, listenerTestEnvelope(contracts.LegacyAgentSubject(target), "agent-wait"), target, dedupe.Attempt{})

			answer := acks.answer(t, consumer, seq, row.delivered)
			wakes, held := storedWakeCount(t, harness.client), cfg.deferredUnplaceable.size()
			if row.wait > 0 {
				if !answer.waited(row.wait) || wakes != 0 || held != 1 {
					t.Fatalf("the delivery was answered %s with %d wakes stored and %d slots held, want a NAK with a delay of %s, no wake and one slot", answer, wakes, held, row.wait)
				}
				return
			}
			if !answer.acknowledged() || wakes != 1 || held != 0 {
				t.Fatalf("the delivery was answered %s with %d wakes stored and %d slots held, want an acknowledgement, one wake and no slot", answer, wakes, held)
			}
		})
	}
}

func TestAMessageAnotherPodHandedBackWaitsTheRestOfItsWaitThenWakesItsSessionOnce(t *testing.T) {
	t.Parallel()
	const target = "ses_agent_wait_handed_back"
	harness := unplaceableHarness(t)
	acks := watchHarnessAcks(t)
	wakes := agentWakeProbe(t, harness)
	ages := map[uint64]time.Duration{2: 20 * time.Minute, 3: capWait}
	var now atomic.Pointer[time.Time]
	cfg := harness.config
	cfg.now = func() time.Time { return *now.Load() }
	cfg.unplaceableRetryWindow = capWait
	cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
	handler := jetStreamDeliveryHandler(cfg)
	run := startDeliveryThrough(t, harness, func(ctx context.Context, msg *natsgo.Msg) {
		meta, err := msg.Metadata()
		if err != nil {
			t.Errorf("read the metadata of a delivery of %s: %v", target, err)
			return
		}
		if meta.NumDelivered == 1 {
			if err := msg.Nak(); err != nil {
				t.Errorf("hand the first delivery of %s back: %v", target, err)
			}
			return
		}
		at := meta.Timestamp.Add(ages[meta.NumDelivered])
		now.Store(&at)
		handler(ctx, msg)
	}, target)

	second := acks.answer(t, run.consumer, run.seq, 2)
	if !second.waited(40 * time.Minute) {
		t.Fatalf("the handler sent %s to a message 20 minutes old that it never held, want a NAK for the other 40 minutes of the %s wait", second, capWait)
	}
	if got := storedWakeCount(t, harness.client); got != 0 {
		t.Fatalf("the stream holds %d wake reports while the message waits, want none", got)
	}
	acks.redeliverNow(t, second)
	if third := acks.answer(t, run.consumer, run.seq, 3); !third.acknowledged() {
		t.Fatalf("the handler sent %s to the message once it was %s old, want the acknowledgement of a reported wake", third, capWait)
	}
	awaitWake(t, wakes, wakeKindAgent, target)
	if got := storedWakeCount(t, harness.client); got != 1 {
		t.Fatalf("the stream holds %d wake reports, want the one the third delivery stored", got)
	}
	awaitDurableState(t, harness.client, run.consumer, 0, run.seq)
	requireNoException(t, run)
}

func TestAStopThatCancelsAMessageToASessionWithNoRecordStillStoresItsOneWake(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		delivered uint64
	}{
		{name: "the first delivery, which still owes its wait", delivered: 1},
		{name: "an early delivery past its wait", delivered: 2},
		{name: "the handler's last try, which a cancel puts off", delivered: consumerMaxDeliver},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const machineID, target = "box-cancelled-wake", "ses_cancelled_wake"
			uri := testnats.URL(t)
			harness := unplaceableHarness(t)
			acks := watchHarnessAcks(t)
			wakes := agentWakeProbe(t, harness)
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "cancelled-wake")
			decides := func(cfg listenerDeliveryHandlerConfig) durableHandler {
				cfg.now = func() time.Time { return time.Now().Add(capWait) }
				cfg.unplaceableRetryWindow = capWait
				cfg.deferredUnplaceable = newUnplaceableDeferrals(capWait)
				return jetStreamDeliveryHandler(cfg)
			}

			inHand, decided := make(chan struct{}), make(chan struct{})
			decide := decides(harness.config)
			timing := testReceiveTiming()
			stopping := startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
				if msg.Subject != item.Topic {
					decide(ctx, msg)
					return
				}
				meta, err := msg.Metadata()
				if err != nil {
					t.Errorf("read the metadata of a delivery of %s: %v", target, err)
					return
				}
				if meta.NumDelivered < row.delivered {
					if err := msg.Nak(); err != nil {
						t.Errorf("ask for the delivery after %d of %s: %v", meta.NumDelivered, target, err)
					}
					return
				}
				close(inHand)
				<-ctx.Done()
				decide(ctx, msg)
				close(decided)
			}, timing, testLeaseTiming())
			stopping.awaitState(t, receiveActive, 10*time.Second)
			startReceiverRigOnHeldLeaseClock(t, uri, machineID, "pod-b", decides(unplaceableHarness(t).config), timing, testLeaseTiming())

			ack, err := harness.client.PublishAckWithin(testwait.Context(t), item)
			if err != nil {
				t.Fatalf("publish %s to %s: %v", item.EventID, item.Topic, err)
			}
			testwait.Receive(t, fmt.Sprintf("pod-a to have delivery %d in hand", row.delivered), inHand)

			ctx, cancel := context.WithTimeout(context.Background(), stopHTTPGrace)
			defer cancel()
			started := time.Now()
			stopping.receiver.Stop(ctx)
			if took, bound := time.Since(started), handBackMax-inflightGrace+timing.inflightGrace; took > bound {
				t.Errorf("the stop took %s, want at most the %s a hand-back takes under a grace of %s", took, bound, timing.inflightGrace)
			}
			select {
			case <-decided:
			default:
				t.Error("the stop returned while pod-a was still deciding the message it had in hand")
			}

			testwait.WithinPolling(t, consumerAckWait+timing.handBackDelay+5*time.Second, testwait.Poll,
				"the stopped delivery to leave the durable after its decision or hand-back", func() bool {
					info, err := harness.client.JS().ConsumerInfo(bus.Stream, stopping.consumer)
					return err == nil && info.NumAckPending == 0 && info.AckFloor.Stream >= ack.Sequence
				})
			answer := acks.answer(t, stopping.consumer, ack.Sequence, row.delivered)
			if got := storedWakeCount(t, harness.client); got != 1 {
				t.Fatalf("the stream holds %d wake reports once the durable holds the message no longer, want one; the stopping pod sent %s", got, answer)
			}
			awaitWake(t, wakes, wakeKindAgent, target)
		})
	}
}
