package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdCreates holds each create of sessionID's consumer the listener sends until the row sends
// its outcome on the returned channel: nil lets the create through to the server, an error is the
// create's answer. sent counts the creates sent. The row's end lets every create still held
// through, so the listener's own wait for them (awaitConsumerDeletes) ends.
func holdCreates(t *testing.T, delivery *sessionDelivery, sessionID string) (sent *atomic.Int32, outcome chan<- error) {
	t.Helper()
	consumer, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatal("the test session names no consumer")
	}
	sent = new(atomic.Int32)
	gate := make(chan error, 1)
	delivery.consumers.SetCreateFault(func(name string) error {
		if name != consumer {
			return nil
		}
		sent.Add(1)
		return <-gate
	})
	t.Cleanup(func() {
		delivery.consumers.SetCreateFault(nil)
		close(gate)
	})
	return sent, gate
}

// registerHeld sends a registration of sessionID through the rig's routes and returns its
// answer, which the row awaits while the session's create is held. The answer must come within
// the 4.5 s a registration is answered in (sendRequestBudget and knownRecordWriteBound).
func (rig *relayRig) registerHeld(t *testing.T, sessionID, what string) subscribeAnswer {
	t.Helper()
	sent := time.Now()
	recorder := testwait.Receive(t, what, serveInBackground(rig.mux, postJSON("/v1/interests/subscribe", consumerRegistration(sessionID, "epoch-1"))))
	if took, bound := time.Since(sent), sendRequestBudget+knownRecordWriteBound(); took > bound {
		t.Fatalf("%s answered after %s, past the %s a registration is answered in", what, took, bound)
	}
	if recorder.Code != http.StatusOK {
		t.Fatalf("%s: %d %s, want 200", what, recorder.Code, recorder.Body.String())
	}
	answer := subscribeAnswer{raw: recorder.Body.String()}
	if err := json.Unmarshal([]byte(answer.raw), &answer); err != nil {
		t.Fatalf("decode %s's answer %s: %v", what, answer.raw, err)
	}
	if answer.Delivery == nil || answer.Delivery.Mode != deliveryModeConsumer || answer.Delivery.Gap == nil {
		t.Fatalf("%s answered %s, want consumer delivery with its start and gap", what, answer.raw)
	}
	return answer
}

// requireNoConsumerYet fails the row unless the stream holds no consumer of sessionID: the
// registration was answered while its create was held.
func (rig *relayRig) requireNoConsumerYet(t *testing.T, sessionID, when string) {
	t.Helper()
	if info, err := rig.consumers.Info(t.Context(), sessionID); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer of %s %s: %+v (%v), want none while its create is held", sessionID, when, info, err)
	}
}

// awaitCreateLanded waits until no create of sessionID is running: its landing steps have run.
func awaitCreateLanded(t *testing.T, delivery *sessionDelivery, sessionID string) {
	t.Helper()
	testwait.Until(t, "the create of "+sessionID+" to run its landing steps", func() (struct{}, bool) {
		return struct{}{}, delivery.creates.runningCreate(sessionID) == nil
	})
}

// A registration whose consumer create the hub has not answered is answered without it, within
// its time, at the start and the gap the create is made at. The relay starts once the create
// lands, and delivers every message from the answered start, those stored while the create ran
// among them. The create is held (holdCreates) past the registration's grace (sessionCreateGrace)
// and its budget: at 99619385 the registration waits for the create, so no answer comes while it
// is held.
func TestARegistrationIsAnsweredBeforeItsSlowCreateLandsAndDeliversFromItsStart(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_slow_create"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	before, beforeSeq := rig.storeEvent(t, agent)
	_, outcome := holdCreates(t, rig.deps.consumers, sessionID)

	answer := rig.registerHeld(t, sessionID, "the registration whose create is held")
	rig.requireNoConsumerYet(t, sessionID, "when its registration answered")
	if answer.Delivery.ConsumerStart != beforeSeq || *answer.Delivery.Gap {
		t.Fatalf("the registration answered start %d gap %t, want %d and no gap: the first message the stream holds for the session", answer.Delivery.ConsumerStart, *answer.Delivery.Gap, beforeSeq)
	}
	during, _ := rig.storeEvent(t, agent)
	time.Sleep(sendRequestBudget)
	rig.requireNoConsumerYet(t, sessionID, "once the registration's budget had passed")

	outcome <- nil
	requireFrames(t, standIn.receive(t, 2), before, during)
	if start := rig.startSeq(t, sessionID); start != answer.Delivery.ConsumerStart {
		t.Fatalf("the consumer starts at %d, want the answered %d", start, answer.Delivery.ConsumerStart)
	}
}

// A registration of a session whose consumer create still runs is answered at once, at the
// running create's start and gap, and sends no second create, also once that create lands: the
// create's own landing steps confirm the consumer, and the registration's confirm, which would
// create it again, is not made. At 99619385 the first registration waits for the create.
func TestASecondRegistrationWhileTheCreateRunsIsAnsweredAtOnceAndSendsNoCreate(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_create_registered_again"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	sent, outcome := holdCreates(t, rig.deps.consumers, sessionID)

	first := rig.registerHeld(t, sessionID, "the registration whose create is held")
	again := rig.registerHeld(t, sessionID, "the session's repeat while its create is held")
	if again.Delivery.ConsumerStart != first.Delivery.ConsumerStart || *again.Delivery.Gap != *first.Delivery.Gap {
		t.Fatalf("the repeat answered start %d gap %t, want the running create's %d and %t", again.Delivery.ConsumerStart, *again.Delivery.Gap, first.Delivery.ConsumerStart, *first.Delivery.Gap)
	}
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d creates of the consumer were sent while one was held, want 1", n)
	}

	outcome <- nil
	awaitCreateLanded(t, rig.deps.consumers, sessionID)
	item, _ := rig.storeEvent(t, agent)
	requireFrames(t, standIn.receive(t, 1), item)
	if n := sent.Load(); n != 1 {
		t.Fatalf("%d creates of the consumer were sent, want 1: the landing's repair found it standing", n)
	}
}

// A create that the hub refuses after its registration answered is not made by a relay restart:
// the session's next registration makes it, at the start the session was answered, and says in its
// answer's warnings why the last one failed. The stream's last sequence moves past that start
// before the next registration, which would otherwise start the consumer at the first message the
// stream holds for the session, after it. At 99619385 the first registration waits for the create.
func TestACreateRefusedAfterItsRegistrationAnsweredIsMadeAtTheNextRegistration(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_create_refused_late"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	sent, outcome := holdCreates(t, rig.deps.consumers, sessionID)

	first := rig.registerHeld(t, sessionID, "the registration whose create is held")
	const cause = "the hub refused this create"
	outcome <- errors.New(cause)
	awaitCreateLanded(t, rig.deps.consumers, sessionID)
	rig.requireNoConsumerYet(t, sessionID, "after its create was refused")
	rig.storeEvent(t, contracts.LegacyAgentSubject("ses_create_refused_other"))
	owed, _ := rig.storeEvent(t, agent)

	outcome <- nil
	next := rig.registerHeld(t, sessionID, "the registration after the refused create")
	if next.Delivery.ConsumerStart != first.Delivery.ConsumerStart {
		t.Fatalf("the next registration answered start %d, want %d, the start the refused create was answered", next.Delivery.ConsumerStart, first.Delivery.ConsumerStart)
	}
	if !slices.ContainsFunc(next.Warnings, func(warning string) bool { return strings.Contains(warning, cause) }) {
		t.Fatalf("the next registration's warnings %q name no cause of the refused create, want one naming %q", next.Warnings, cause)
	}
	requireFrames(t, standIn.receive(t, 1), owed)
	if start := rig.startSeq(t, sessionID); start != first.Delivery.ConsumerStart {
		t.Fatalf("the consumer starts at %d, want the answered %d", start, first.Delivery.ConsumerStart)
	}
	if n := sent.Load(); n != 2 {
		t.Fatalf("%d creates of the consumer were sent, want 2: the refused one and the next registration's", n)
	}
}

// A consumer whose answered start ages out of the stream before its create lands is still created
// at that start, the start the session was answered, and the session is told of the gap: the
// relay's first frame carries the gap mark. At 99619385 the registration waits for the create.
func TestACreateWhoseAnsweredStartAgedOutIsCreatedThereAndMarksTheGap(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_create_start_aged"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	_, agedSeq := rig.storeEvent(t, agent)
	_, outcome := holdCreates(t, rig.deps.consumers, sessionID)

	answer := rig.registerHeld(t, sessionID, "the registration whose create is held")
	if answer.Delivery.ConsumerStart != agedSeq || *answer.Delivery.Gap {
		t.Fatalf("the registration answered start %d gap %t, want %d and no gap", answer.Delivery.ConsumerStart, *answer.Delivery.Gap, agedSeq)
	}
	kept, keptSeq := rig.storeEvent(t, agent)
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: keptSeq}); err != nil {
		t.Fatalf("age the answered start out of the stream: %v", err)
	}

	outcome <- nil
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, kept)
	if gap := frames[0].msg.Header.Get(relayHeaderGap); gap != "true" {
		t.Fatalf("the first frame after the answered start aged out carries %s %q, want true", relayHeaderGap, gap)
	}
	if start := rig.startSeq(t, sessionID); start != answer.Delivery.ConsumerStart {
		t.Fatalf("the consumer starts at %d, want the answered %d", start, answer.Delivery.ConsumerStart)
	}
}

// A deregistration while the session's create runs leaves no consumer and no relay: its delete
// waits for the create's call, under the session's lock, then reads the session gone and deletes
// what the create made, and the create's landing steps, which wait for that lock, find the session
// gone and do nothing. The delete ends once the create has its outcome. At 99619385 the
// registration waits for the create.
func TestADeregistrationWhileTheCreateRunsLeavesNoConsumer(t *testing.T) {
	t.Parallel()
	rig := newRelayRig(t)
	const sessionID = "ses_create_deregistered"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	_, outcome := holdCreates(t, rig.deps.consumers, sessionID)
	rig.registerHeld(t, sessionID, "the registration whose create is held")

	rig.deregisterWithoutWaiting(t, sessionID, "")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if rig.deps.consumers.deletes.wait(ended) {
		t.Fatal("the deregistration's delete ended while the session's create was held, want it to wait for the create")
	}
	outcome <- nil
	awaitConsumerDeletes(t, rig.deps.consumers, "the row reads the consumer")
	rig.requireNoConsumer(t, sessionID)
	rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	rig.requireNoConsumer(t, sessionID)
	standIn.none(t, relayPauseFirst)
}
