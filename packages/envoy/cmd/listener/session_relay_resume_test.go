package main

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
)

// relayResumedPrefix begins the INFO line a relay writes when a registration, or at the edge a
// role claim, ends its pause before the backoff does (sessionRelays.relay). The relay writes that
// message as a literal in its one log call, so the rows hold their own copy of its start.
const relayResumedPrefix = "session relay resumed:"

// relayInAProbe answers e0, then sends a heartbeat before e1 goes out. That heartbeat must
// not end the pause on e1. The test fires the pause timer to get the first probe of e1 and e2.
func relayInAProbe(t *testing.T, sessionID string) (*relayRig, *clocktest.Fake, *sessionStandIn, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	rig, fake := newRelayRigOnFakeClock(t)
	agent := contracts.LegacyAgentSubject(sessionID)
	silent := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	e0, e0Seq := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e0)
	awaitAcked(t, rig.consumers, sessionID, e0Seq)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))

	silent.silent.Store(true)
	e1, _ := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e1)
	// The probe recreates this consumer at its persisted ack floor.
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the first pause backoff", backoff)
	e2, _ := rig.storeEvent(t, agent)
	fake.Set(backoff.Add(-time.Nanosecond))
	requireRelayStillPaused(t, fake, backoff, silent)
	fake.Set(backoff)
	requireFrames(t, silent.receive(t, 2), e1, e2)
	return rig, fake, silent, e1, e2
}

// expireReceiptWait advances the fake clock once the relay arms the unanswered frame's deadline.
func expireReceiptWait(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	receipt := fake.Now().Add(relayReceiptWait)
	fake.AwaitArmedAt(t, "the unanswered frame's receipt deadline", receipt)
	fake.Set(receipt)
}

// Check l19 of dispatch://INFRA-3589 (R21): a registration that holds an open relay subject
// resumes a relay the listener paused while the session could not answer, so the session has its
// messages at once rather than after the pause backoff. The session's connection that left e1 and
// e2 unanswered is gone; the session opens a new one and registers, with the epoch it holds, while
// the relay's probe waits for its receipt, and answers frames from then on. The relay pauses when
// that receipt wait ends, and the registration, heard after the frames that pause is about went
// out, ends it before the test advances the backoff: e1 and e2 reach the session once each,
// in stream order. The listener logs one INFO resume naming the backoff it cut short.
func TestARegistrationResumesARelayPausedWhileTheSessionCouldNotAnswer(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_resumed_in_probe"
	rig, fake, gone, e1, e2 := relayInAProbe(t, sessionID)
	gone.close()
	returned := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	expireReceiptWait(t, fake)

	requireFrames(t, returned.receive(t, 2), e1, e2)
	rig.noneThroughMarker(t, returned, sessionID)
	requireOnePause(t, rig, sessionID)
	lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayResumedPrefix, sessionID)
	if len(lines) != 1 || lines[0]["backoff"] != (2*relayPauseFirst).String() {
		t.Fatalf("the resume was logged %+v, want one INFO line naming the %s backoff it cut short:\n%s", lines, 2*relayPauseFirst, rig.harness.logs.String())
	}
}

// A registration on the relay rig on a fake clock that the machine stalls past its budget is
// answered 200, since that rig holds its routes' bounds (newRelayRigOnFakeClock), and the relay
// then delivers the session's message. The stall falls between the registration's consumer call
// and its row write (afterRegisterFilter); on the machine's clock the route answers it 503. The
// budget is a tenth of a second, so the stall that outlasts it costs the row as little. The
// registration's confirm, armed again at the budget's end (withoutCancel), runs too: it logs no
// failed read of the session's record (confirmCutLine).
func TestAFakeClockRelayRigsRegistrationOutlastsAStallPastItsBudget(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_stalled_past_budget"
	const budget = 100 * time.Millisecond
	rig, _ := newRelayRigOnFakeClock(t)
	rig.deps.registrationBudget = budget
	var stalls atomic.Int32
	rig.deps.consumers.afterRegisterFilter = func() {
		// The budget was armed when the route took the request, before this hook, so a stall of
		// the whole budget ends past it on the machine's clock.
		if stalls.Add(1) == 1 {
			time.Sleep(budget)
		}
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if stalls.Load() == 0 {
		t.Fatal("the registration ran no stall after its consumer call, so this row stalled nothing past the budget")
	}
	if lines := edgeSessionLogLines(rig.harness.logs.String(), "WARN", confirmCutLine, sessionID); len(lines) != 0 {
		t.Fatalf("the registration's confirm ended with its budget: %+v", lines)
	}
	stored, seq := rig.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	requireFrames(t, standIn.receive(t, 1), stored)
	awaitAcked(t, rig.consumers, sessionID, seq)
}

// confirmCutLine is what a registration's confirm logs when it cannot read the session's record,
// as it cannot when the context it runs on has ended (sessionDelivery.confirmRegistered).
const confirmCutLine = "listener could not read the record of a session whose consumer it is repairing"

// A registration earns a paused relay one probe, not one each receipt wait: a session that
// registers while the relay's probe waits for its receipt, and still answers nothing, is sent its
// messages again at once, and then nothing more until the next backoff has passed. That
// registration came before the frames of the probe it earned, so the pause after that probe does
// not take it, and a session that registers and never answers costs no restart of its consumer
// every receipt wait.
func TestARegistrationEarnsAPausedRelayOneProbe(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probed_once"
	rig, fake, silent, e1, e2 := relayInAProbe(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	expireReceiptWait(t, fake)

	requireFrames(t, silent.receive(t, 2), e1, e2)
	expireReceiptWait(t, fake)
	// Neither the first timer nor the registration can end this pause. The receipt wait
	// ended, but the silent session must now wait for the third rung of the backoff.
	backoff := fake.Now().Add(4 * relayPauseFirst)
	fake.AwaitArmedAt(t, "the pause after the one earned probe", backoff)
	requireRelayStillPaused(t, fake, backoff, silent)
	requireOnePause(t, rig, sessionID)
	if lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayResumedPrefix, sessionID); len(lines) != 1 {
		t.Fatalf("the resume was logged %d times, want once for the one registration:\n%s", len(lines), rig.harness.logs.String())
	}
}
