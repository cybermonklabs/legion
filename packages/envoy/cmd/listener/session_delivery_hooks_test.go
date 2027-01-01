//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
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
