//go:build testhooks

package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

func holdCreates(t *testing.T, rig *sessionConsumerRig, sessionID string, fail error) *heldCreates {
	t.Helper()
	name, _ := bus.SessionConsumerName(sessionID)
	held := &heldCreates{entered: make(chan struct{}, 8), release: make(chan struct{})}
	consumers := rig.deps.consumers.consumers
	consumers.SetCreateFault(func(consumer string) error {
		if consumer != name {
			return nil
		}
		held.entered <- struct{}{}
		if held.creates.Add(1) > 1 {
			return nil
		}
		<-held.release
		return fail
	})
	t.Cleanup(func() {
		held.let()
		consumers.SetCreateFault(nil)
	})
	return held
}

func TestARegistrationWhoseConsumerCreateIsHeldAnswersItsFixedStartAndSendsOneCreate(t *testing.T) {
	t.Parallel()
	rig, clock, relay, start := heldCreateRig(t)
	const sessionID = "ses_create_held"
	first := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 2)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if answer.Delivery.ConsumerStart != first || *answer.Delivery.Gap {
		t.Fatalf("the registration whose create is held answered %s; want consumer_start %d and no gap", answer.raw, first)
	}
	if calls := relay.snapshot(); len(calls) != 0 {
		t.Fatalf("the relay heard %v before the create landed; want nothing", calls)
	}
	registerInBackground(rig, sessionID, answers)
	second := decodeSubscribed(t, "the second registration while the create is held", testwait.Receive(t, "the second registration's answer while the create is held", answers))
	if second.Delivery.ConsumerStart != first || *second.Delivery.Gap {
		t.Fatalf("the second registration answered %s; want the held create's consumer_start %d and no gap", second.raw, first)
	}
	rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held.let()
	testwait.Until(t, "the create's landing to tell the relay", func() (string, bool) {
		calls := relay.snapshot()
		return fmt.Sprint(calls), slices.Contains(calls, sessionID+" new epoch")
	})
	if got := held.creates.Load(); got != 1 {
		t.Fatalf("the hub was sent %d creates of the consumer of %s; want one", got, sessionID)
	}
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the consumer of %s starts at %d; want %d, the start its registrations answered", sessionID, got, first)
	}
	rig.awaitPending(t, sessionID, 2)
}

func TestACreateThatFailedAfterItsAnswerIsMadeAgainAtTheAnsweredStartAndShowsTheGap(t *testing.T) {
	t.Parallel()
	rig, clock, _, start := heldCreateRig(t)
	const sessionID = "ses_create_failed"
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(id string) { landed <- id }
	first := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	second := rig.store(t, contracts.LegacyAgentSubject(sessionID))
	cause := errors.New("the hub lost the create in this test")
	held := holdCreates(t, rig, sessionID, cause)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if answer.Delivery.ConsumerStart != first || *answer.Delivery.Gap {
		t.Fatalf("the registration answered %s; want consumer_start %d and no gap", answer.raw, first)
	}
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: second}); err != nil {
		t.Fatalf("purge the stream below %d: %v", second, err)
	}
	held.let()
	if got := testwait.Receive(t, "the failed detached landing to return", landed); got != sessionID {
		t.Fatalf("landing returned for %s, want %s", got, sessionID)
	}
	again := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if again.Delivery == nil || again.Delivery.ConsumerStart != first || again.Delivery.Gap == nil || !*again.Delivery.Gap {
		t.Fatalf("the next registration answered %s; want consumer_start %d with the gap of the start that aged out", again.raw, first)
	}
	requireAnsweredCreateFailureWarning(t, "the registration recreating the consumer", again.Warnings, sessionID, cause.Error(), first)
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the consumer of %s starts at %d; want %d, the start both registrations answered", sessionID, got, first)
	}
	if got := held.creates.Load(); got != 2 {
		t.Fatalf("the hub was sent %d creates of the consumer of %s; want the failed one and the next registration's", got, sessionID)
	}
	clean := rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if clean.Delivery == nil || clean.Delivery.ConsumerStart != first || clean.Delivery.Gap == nil || *clean.Delivery.Gap {
		t.Fatalf("the subsequent clean registration answered %s; want consumer_start %d with no new gap", clean.raw, first)
	}
	if len(clean.Warnings) != 0 {
		t.Fatalf("the subsequent clean registration warned %q; want no repeated create failure", clean.Warnings)
	}
	if got := rig.startSeq(t, sessionID); got != first {
		t.Fatalf("the clean registration moved the consumer start to %d; want %d", got, first)
	}
	if got := held.creates.Load(); got != 2 {
		t.Fatalf("the clean registration sent another create: got %d creates, want the failed one and its recreation", got)
	}
}

func TestADeleteDuringAnInFlightCreateLeavesNoConsumerAndNoRelay(t *testing.T) {
	t.Parallel()
	rig, clock, relay, start := heldCreateRig(t)
	const sessionID = "ses_create_deleted"
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(landedID string) { landed <- landedID }
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 1)
	registerInBackground(rig, sessionID, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	rig.deregisterWithoutWaiting(t, sessionID, "")
	testwait.Until(t, "the delete to wait for the create in flight", func() (string, bool) {
		lines := linesIn(rig.harness.logs.String(), "session consumer delete waits for the create of the session's consumer in flight", map[string]any{"session_id": sessionID})
		return fmt.Sprintf("%d lines", len(lines)), len(lines) == 1
	})
	held.let()
	if got := testwait.Receive(t, "the create's landing to return", landed); got != sessionID {
		t.Fatalf("the landing that returned was %s's; want %s's", got, sessionID)
	}
	awaitConsumerDeletes(t, rig.deps.consumers, "the deregistration of "+sessionID+" returns")
	rig.requireNoConsumer(t, sessionID)
	if calls := relay.snapshot(); len(calls) != 0 {
		t.Fatalf("the relay heard %v for a session deleted while its create was in flight; want nothing", calls)
	}
	if creating := rig.deps.consumers.inFlight(sessionID); creating != nil {
		t.Fatalf("the create of %s is still in flight after its landing returned", sessionID)
	}
}

func (rig *sessionConsumerRig) subscribeBeforeItsCreateFails(t *testing.T, sessionID, body string) subscribeAnswer {
	t.Helper()
	clock := clocktest.New(time.Now())
	rig.deps.clock, rig.deps.consumers.clock = clock, clock
	landed := make(chan string, 1)
	rig.deps.consumers.afterLand = func(id string) { landed <- id }
	held := holdCreates(t, rig, sessionID, errors.New("the hub lost the create in this test"))
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, body, answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	grace := clock.Now().Add(consumerCreateGrace)
	clock.AwaitArmedAt(t, "the registration's grace for its create", grace)
	clock.Set(grace)
	answer := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	held.let()
	testwait.Receive(t, "the landing of the create that failed", landed)
	return answer
}

type createToldTwice struct {
	*sessionConsumerRig
	held          *heldCreates
	landed        chan string
	streamID      string
	first, second uint64
}

func holdCreateAtSecond(t *testing.T, sessionID string, cause error) *createToldTwice {
	t.Helper()
	rig, clock, _, start := heldCreateRig(t)
	c := &createToldTwice{sessionConsumerRig: rig, landed: make(chan string, 1), streamID: rig.streamID(t)}
	rig.deps.consumers.afterLand = func(id string) { c.landed <- id }
	c.first = rig.store(t, contracts.LegacyAgentSubject(sessionID))
	c.second = rig.store(t, contracts.LegacyAgentSubject(sessionID))
	c.held = holdCreates(t, rig, sessionID, cause)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", c.streamID, c.first), answers)
	testwait.Receive(t, "the registration's create to reach the hub", c.held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	told := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	if told.Delivery.ConsumerStart != c.second {
		t.Fatalf("control: the registration whose create is held was told the start %d, want %d", told.Delivery.ConsumerStart, c.second)
	}
	return c
}

func TestARegistrationRefusedDuringACreateMovesTheStartOfNoLaterOne(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_refused_during_create"
	c := holdCreateAtSecond(t, sessionID, nil)
	var refused listenerwire.SubscribeRequest
	if err := json.Unmarshal([]byte(consumerResumeRegistration(sessionID, "epoch-2", c.streamID, c.first-1)), &refused); err != nil {
		t.Fatal(err)
	}
	outcome, refusal, release := c.deps.consumers.consumerFor(testwait.Context(t), c.deps, refused, store.InterestPlan{}, nil, sessionAsked{})
	release()
	if refusal != nil || outcome.consumerStart != c.first {
		t.Fatalf("control: the registration whose write is refused afterwards had the start %d, refused %v; want %d", outcome.consumerStart, refusal, c.first)
	}
	next := c.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if start := next.Delivery.ConsumerStart; start != c.second {
		t.Errorf("the registration after a refused one was told the start %d, want %d, the only start that the session was told", start, c.second)
	}
}

func TestTheFailureOfACreateNamesTheEarlierStartThatWasToldMeanwhile(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_earlier_told_during_create"
	cause := errors.New("the hub lost the create in this test")
	c := holdCreateAtSecond(t, sessionID, cause)
	earlier := c.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", c.streamID, c.first-1))
	if start := earlier.Delivery.ConsumerStart; start != c.first {
		t.Fatalf("control: the registration that asks for an earlier start than the create's was told %d, want %d", start, c.first)
	}
	c.held.let()
	testwait.Receive(t, "the failed create's landing to return", c.landed)

	again := c.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
	if start := again.Delivery.ConsumerStart; start != c.first {
		t.Errorf("the registration after the failed create was told the start %d, want %d", start, c.first)
	}
	requireAnsweredCreateFailureWarning(t, "the registration after the failed create", again.Warnings, sessionID, cause.Error(), c.first)
}

func TestASessionThatAsksForAnEarlierStartWhileItsCreateIsInFlightGetsIt(t *testing.T) {
	t.Parallel()
	lostCreate := errors.New("the hub lost the create in this test")
	for _, row := range []struct {
		name, sessionID string
		fail            error
		unread          bool
	}{
		{name: "its create lands", sessionID: "ses_earlier_landed"},
		{name: "its create fails", sessionID: "ses_earlier_failed", fail: lostCreate},
		{name: "its create lands and the repair cannot read the consumer", sessionID: "ses_earlier_unread", unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, clock, _, start := heldCreateRig(t)
			sessionID, delivery, streamID := row.sessionID, rig.deps.consumers, rig.streamID(t)
			landed := make(chan string, 1)
			delivery.afterLand = func(id string) { landed <- id }
			delivery.beforeRepairPlan = func() {
				if row.unread {
					delivery.consumers.SetInfoFault(func(string) error { return errors.New("the consumer read faulted") })
					return
				}
				awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			}
			rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
			asked := rig.store(t, contracts.LegacyAgentSubject(sessionID))
			later := rig.store(t, contracts.LegacyAgentSubject(sessionID))
			held := holdCreates(t, rig, sessionID, row.fail)
			answers := make(chan *httptest.ResponseRecorder, 1)
			subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", streamID, asked), answers)
			testwait.Receive(t, "the registration's create to reach the hub", held.entered)
			clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
			clock.Advance(consumerCreateGrace)
			first := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
			requireLateCreateAnswer(t, first, sessionID, streamID, later)

			again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, asked-1))
			requireLateCreateAnswer(t, again, sessionID, streamID, asked)
			held.let()
			testwait.Receive(t, "the create's landing to return", landed)
			delivery.beforeRepairPlan = nil
			delivery.consumers.SetInfoFault(nil)
			awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
			if row.unread || row.fail != nil {
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
			}
			if got := rig.entry(t, sessionID).ConsumerStart; got != asked {
				t.Errorf("the record of %s names the start %d, want %d", sessionID, got, asked)
			}
			if got := rig.startSeq(t, sessionID); got != asked {
				t.Fatalf("the consumer of %s starts at %d, want %d, the start that the session asked for when it returned", sessionID, got, asked)
			}
			rig.awaitPending(t, sessionID, 2)
		})
	}
}

func TestAnEarlierStartToldWhileACreateIsInFlightOutlivesTheCreate(t *testing.T) {
	t.Parallel()
	rig, clock, _, start := heldCreateRig(t)
	const sessionID = "ses_earlier_before_the_landing"
	delivery, streamID := rig.deps.consumers, rig.streamID(t)
	landed := make(chan string, 1)
	delivery.afterLand = func(id string) { landed <- id }
	rig.store(t, contracts.LegacyAgentSubject(sessionID+"_bystander"))
	asked, later := rig.store(t, contracts.LegacyAgentSubject(sessionID)), rig.store(t, contracts.LegacyAgentSubject(sessionID))
	held := holdCreates(t, rig, sessionID, nil)
	answers := make(chan *httptest.ResponseRecorder, 1)
	subscribeInBackground(rig, consumerResumeRegistration(sessionID, "epoch-1", streamID, asked), answers)
	testwait.Receive(t, "the registration's create to reach the hub", held.entered)
	clock.AwaitArmedAt(t, "the registration's grace for its create", start.Add(consumerCreateGrace))
	clock.Advance(consumerCreateGrace)
	first := decodeSubscribed(t, "the registration whose create is held", testwait.Receive(t, "the registration's answer while its create is held", answers))
	requireLateCreateAnswer(t, first, sessionID, streamID, later)
	again := rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", streamID, asked-1))
	requireLateCreateAnswer(t, again, sessionID, streamID, asked)

	reached, proceed := make(chan struct{}), make(chan struct{})
	delivery.beforeRegister = sync.OnceFunc(func() {
		close(reached)
		<-proceed
	})
	subscribeInBackground(rig, consumerRegistration(sessionID, "epoch-2"), answers)
	testwait.Receive(t, "the next registration to reach its consumer call", reached)
	unlock := delivery.locks.lock(sessionID)
	close(proceed)
	awaitLockUsers(t, &delivery.locks, sessionID, 2)
	held.let()
	awaitLockUsers(t, &delivery.locks, sessionID, 3)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	if made := rig.startSeq(t, sessionID); made != later {
		t.Fatalf("control: the create that was in flight made the consumer of %s at %d, want %d", sessionID, made, later)
	}
	unlock()

	next := decodeSubscribed(t, "the registration before the landing", testwait.Receive(t, "the answer of the registration before the landing", answers))
	testwait.Receive(t, "the create's landing to return", landed)
	if told := next.Delivery.ConsumerStart; told != asked {
		t.Errorf("the registration of %s before the landing was told the start %d, want %d, as the one before it", sessionID, told, asked)
	}
	if made := rig.startSeq(t, sessionID); made != asked {
		t.Errorf("the consumer of %s starts at %d, want %d, the start that the session was told while the create was in flight", sessionID, made, asked)
	}
}
