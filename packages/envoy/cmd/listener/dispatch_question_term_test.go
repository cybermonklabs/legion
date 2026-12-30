package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	stoppedAgent     = "ses_stopped_agent"
	unjudgedSequence = 57
)

func forStoppedAgent(key, source string) contracts.Envelope {
	return envelopeFor(contracts.LegacyAgentSubject(stoppedAgent), key, source)
}

func serveStoppedAgent(t *testing.T, harness *listenerDeliveryHarness, dispatch func() error) *legionHandoff {
	t.Helper()
	deps := &listenerDeps{client: harness.client, registry: harness.registry, sessions: harness.sessions, delivery: &harness.config}
	withLegionAgent(t, deps, legionAgentEntry(stoppedAgent, "INFRA-204", "implementer"), handoffRegistryOptions(t)...)
	heldLimits := setupPublishTestClientOn(t, testnats.URL(t))
	stop, err := bus.ServeDispatchSessionAccess(t.Context(), heldLimits, func(context.Context, bus.DispatchSessionAccessRequest) (bus.DispatchSessionAccessAnswer, error) {
		if err := dispatch(); err != nil {
			return bus.DispatchSessionAccessAnswer{}, err
		}
		return bus.DispatchSessionAccessAnswer{Allowed: true}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	if err := heldLimits.Connection().Flush(); err != nil {
		t.Fatal(err)
	}
	harness.config.handoffGiveUpClock = heldToTheGiveUp(t)
	deps.handoff.sessionAccess = bus.NewDispatchSessionAccess(heldLimits)
	deps.handoff.privacy = listenerPrivacyAnswer(t, harness.client, bus.PrivacyAnswerRestricted)
	pollPrivacyAnswer(t, deps.handoff.privacy)
	return deps.handoff
}

func startStoppedAgentReceiver(t *testing.T, machineID string, dispatch func() error) (*receiverRig, *clocktest.Fake) {
	t.Helper()
	timing := testReceiveTiming()
	timing.settleCap = 500 * time.Millisecond
	var handler atomic.Pointer[durableHandler]
	rig := newReceiverRig(t, testnats.URL(t), machineID, "pod-a", func(ctx context.Context, msg *natsgo.Msg) {
		(*handler.Load())(ctx, msg)
	}, timing, productionLeaseConfig())
	leaseClock := clocktest.New(time.Now())
	rig.lease.now = leaseClock.Now
	harness := newListenerDeliveryHarnessOn(t, rig.client)
	harness.config.undecided = rig.receiver.undecided
	serveStoppedAgent(t, &harness, dispatch)
	handle := jetStreamDeliveryHandler(harness.config)
	handler.Store(&handle)
	rig.lease.Start(context.Background(), rig.receiver.receiveUp)
	rig.receiver.Start(nil)
	rig.awaitState(t, receiveActive, 10*time.Second)
	return rig, leaseClock
}

func storeForStoppedAgent(t *testing.T, client *bus.Client, item contracts.Envelope) uint64 {
	t.Helper()
	ack, err := client.JS().Publish(item.Topic, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the message %s: %v", item.EventID, err)
	}
	return ack.Sequence
}

type unjudgedRig struct {
	harness listenerDeliveryHarness
	handoff *legionHandoff
	acks    *ackWatch
	sub     *natsgo.Subscription
	clock   *clocktest.Fake
	silent  atomic.Bool
}

func newUnjudgedRig(t *testing.T) *unjudgedRig {
	t.Helper()
	rig := &unjudgedRig{
		harness: unplaceableHarness(t), acks: watchHarnessAcks(t), sub: ackBoundSubscription(t, testnats.URL(t)), clock: clocktest.New(time.Now()),
	}
	rig.harness.config.now = rig.clock.Now
	rig.handoff = serveStoppedAgent(t, &rig.harness, func() error {
		if rig.silent.Load() {
			return errors.New("the database is unavailable")
		}
		return nil
	})
	rig.beginOldTerm()
	rig.harness.handler = durableTestHandler(t, rig.harness.config)
	return rig
}

func (rig *unjudgedRig) beginOldTerm() {
	rig.harness.config.undecided.begin(0, 0, rig.clock.Now().Add(-undecidedDelayMax))
}

func (rig *unjudgedRig) failPublishes() {
	rig.handoff.retain = func(context.Context, string, []byte, string) (bus.StoredAck, error) {
		return bus.StoredAck{}, errors.New("the stream has no leader")
	}
}

func (rig *unjudgedRig) hand(t *testing.T, sequence, delivered uint64) ackRecord {
	t.Helper()
	consumer := bus.ListenerDurable("test-machine")
	msg := ackedDelivery(rig.sub, consumer, sequence, delivered)
	msg.Data = marshalListenerEnvelope(t, forStoppedAgent(fmt.Sprintf("message-%d", sequence), "dispatch"))
	rig.harness.handler(msg)
	return rig.acks.answer(t, consumer, sequence, delivered)
}

func (rig *unjudgedRig) requireComesBack(t *testing.T, sequence, delivered uint64) {
	t.Helper()
	if answer := rig.hand(t, sequence, delivered); !answer.waited(30 * time.Second) {
		t.Fatalf("the listener answered %s, want the message back after 30s", answer)
	}
}

func (rig *unjudgedRig) requireEnded(t *testing.T, sequence, delivered uint64) {
	t.Helper()
	if answer := rig.hand(t, sequence, delivered); !answer.acknowledged() {
		t.Fatalf("the listener answered %s, want the message acknowledged", answer)
	}
}

func (rig *unjudgedRig) requireOutcome(t *testing.T, when string, wakes int, handed uint64, failed int) {
	t.Helper()
	gotHanded, _ := handoffs(t, rig.harness.client, stoppedAgent)
	gotWakes, gotFailed := storedWakeCount(t, rig.harness.client), len(linesIn(rig.harness.logs.String(), lastTryFailedLine, nil))
	if gotWakes != wakes || gotHanded != handed || gotFailed != failed {
		t.Fatalf("%s: %d wake reports, %d hand-offs and %d messages ended at a failed try, want %d, %d and %d",
			when, gotWakes, gotHanded, gotFailed, wakes, handed, failed)
	}
}

func TestADispatchQuestionEndsWithItsTermAndTheNextTermAsksAgain(t *testing.T) {
	t.Parallel()
	acks := watchAcks(t, testnats.URL(t))
	released, release := newRelease(t)
	defer release()
	asked := make(chan struct{}, 8)
	var questions atomic.Int32
	rig, leaseClock := startStoppedAgentReceiver(t, "box-question-term", func() error {
		questions.Add(1)
		asked <- struct{}{}
		<-released
		return nil
	})
	sequence := storeForStoppedAgent(t, rig.client, forStoppedAgent("asked-in-two-terms", "dispatch"))
	testwait.Receive(t, "the first term's question", asked)

	leaseClock.Advance(leaseTTL - leaseMargin)
	rig.lease.wake()
	if answer := acks.answer(t, rig.consumer, sequence, 1); !answer.waited(2 * time.Second) {
		t.Fatalf("the ended term answered %s, want the message handed back for 2s", answer)
	}
	if handed, _ := handoffs(t, rig.client, stoppedAgent); handed != 0 {
		t.Fatalf("the ended term handed the message off %d times without an answer, want none", handed)
	}

	release()
	if answer := acks.answer(t, rig.consumer, sequence, 2); !answer.acknowledged() {
		t.Fatalf("the next term answered %s, want the message acknowledged", answer)
	}
	handed, _ := handoffs(t, rig.client, stoppedAgent)
	if wakes := storedWakeCount(t, rig.client); questions.Load() != 2 || handed != 1 || wakes != 0 {
		t.Fatalf("two terms made %d questions, %d hand-offs and %d wake reports, want 2, 1 and 0", questions.Load(), handed, wakes)
	}
}

func TestAMessageThatDispatchNeverJudgesReportsAWakeAtTheServersLastDelivery(t *testing.T) {
	t.Parallel()
	rig := newUnjudgedRig(t)
	rig.silent.Store(true)
	for _, delivered := range []uint64{20, 199} {
		rig.requireComesBack(t, unjudgedSequence, delivered)
		rig.requireOutcome(t, fmt.Sprintf("after delivery %d", delivered), 0, 0, 0)
	}
	rig.requireEnded(t, unjudgedSequence, 200)
	rig.requireOutcome(t, "after the message's 200th delivery", 1, 0, 0)
}

func TestAMessageThatWaitedForDispatchOutlastsOneFailedPublish(t *testing.T) {
	t.Parallel()
	rig := newUnjudgedRig(t)
	rig.silent.Store(true)
	for delivered := uint64(1); delivered <= 20; delivered++ {
		rig.requireComesBack(t, unjudgedSequence, delivered)
	}
	rig.silent.Store(false)
	rig.failPublishes()
	rig.requireComesBack(t, unjudgedSequence, 21)
	rig.handoff.retain = nil
	rig.requireEnded(t, unjudgedSequence, 22)
	rig.requireOutcome(t, "after Dispatch's answer and one failed publish", 0, 1, 0)
	if at := rig.harness.config.undecided.unjudgedAt(unjudgedSequence); at != 0 {
		t.Fatalf("the acknowledged message still counts its tries from delivery %d", at)
	}
}

func TestAMessageEndsAtItsTwentiethFailureSinceDispatchLastGaveNoAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		waits         []uint64
		newTermBefore uint64
		ends          uint64
	}{
		{name: "after three waits", waits: []uint64{1, 2, 3}, ends: 23},
		{name: "after a wait between its failures", waits: []uint64{1, 2, 3, 11}, ends: 31},
		{name: "in a term that began after its waits", waits: []uint64{1, 2, 3}, newTermBefore: 4, ends: 20},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnjudgedRig(t)
			rig.failPublishes()
			for delivered := uint64(1); delivered < row.ends; delivered++ {
				if delivered == row.newTermBefore {
					rig.beginOldTerm()
				}
				rig.silent.Store(slices.Contains(row.waits, delivered))
				rig.requireComesBack(t, unjudgedSequence, delivered)
			}
			rig.silent.Store(false)
			rig.requireOutcome(t, "before the last try", 0, 0, 0)
			rig.requireEnded(t, unjudgedSequence, row.ends)
			rig.requireOutcome(t, "after the last try", 0, 0, 1)
		})
	}
}

func TestAWaitForDispatchIsForgottenOnceItsMessageStaysAway(t *testing.T) {
	t.Parallel()
	const returning, away = 1, 2
	rig := newUnjudgedRig(t)
	rig.failPublishes()
	rig.silent.Store(true)
	for sequence := uint64(1); sequence <= 128; sequence++ {
		rig.requireComesBack(t, sequence, 3)
	}
	rig.requireEnded(t, 129, 3)
	rig.requireOutcome(t, "with every place taken", 1, 0, 0)

	rig.silent.Store(false)
	rig.clock.Advance(unjudgedLifetime - time.Second)
	rig.requireComesBack(t, returning, 21)
	rig.clock.Advance(time.Second)
	rig.requireEnded(t, away, 21)
	rig.requireOutcome(t, "after the message that stayed away failed once", 1, 0, 1)
	rig.requireComesBack(t, returning, 22)
	rig.requireEnded(t, returning, 23)
	rig.requireOutcome(t, "after the twentieth failure of the message that came back", 1, 0, 2)

	rig.silent.Store(true)
	for sequence := uint64(130); sequence <= 132; sequence++ {
		rig.requireComesBack(t, sequence, 1)
	}
	rig.requireOutcome(t, "with the places of the messages that stayed away free", 1, 0, 2)
}

func TestMessagesThatWaitForDispatchLeaveTheDurableRoomForOthers(t *testing.T) {
	t.Parallel()
	acks := watchAcks(t, testnats.URL(t))
	rig, _ := startStoppedAgentReceiver(t, "box-question-places", func() error {
		return errors.New("the database is unavailable")
	})
	for i := range 256 {
		storeForStoppedAgent(t, rig.client, forStoppedAgent(fmt.Sprintf("unjudged-%d", i), "dispatch"))
	}
	asksNothing := storeForStoppedAgent(t, rig.client, forStoppedAgent("needs-no-answer", "agent"))
	if answer := acks.answer(t, rig.consumer, asksNothing, 1); !answer.acknowledged() {
		t.Fatalf("the listener answered %s, want the message that needs no answer acknowledged", answer)
	}
	handed, _ := handoffs(t, rig.client, stoppedAgent)
	if wakes := storedWakeCount(t, rig.client); wakes != 128 || handed != 1 {
		t.Fatalf("256 unjudged messages and one that needs no answer made %d wake reports and %d hand-offs, want 128 and 1", wakes, handed)
	}
}
