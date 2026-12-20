package main

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// relayResumedPrefix begins the INFO line a relay writes when a registration, or at the edge a
// role claim, ends its pause before the backoff does (sessionRelays.relay). The relay writes that
// message as a literal in its one log call, so the rows hold their own copy of its start.
const relayResumedPrefix = "session relay resumed:"

// relayRewindPrefix begins the INFO line a paused relay writes each time it leaves its probe for
// the full restart at the ack floor, with the cause in its cause field (sessionRelays.logRewind).
const relayRewindPrefix = "session relay ends its pause probe"

// relayInAProbe answers e0, then sends a heartbeat before e1 goes out. That heartbeat must
// not end the pause on e1. The test fires the pause timer to get the first probe of e1 alone.
func relayInAProbe(t *testing.T, sessionID string) (*relayRig, *clocktest.Fake, *sessionStandIn, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	return relayInAProbeAfter(t, sessionID, nil)
}

// relayInAProbeAfter is relayInAProbe that calls beforeE1, when it is set, once e0 is acked and
// before e1 is stored, so a row can store a message between the ack floor and e1.
func relayInAProbeAfter(t *testing.T, sessionID string, beforeE1 func(*relayRig)) (*relayRig, *clocktest.Fake, *sessionStandIn, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	rig, fake := newRelayRigOnFakeClock(t)
	agent := contracts.LegacyAgentSubject(sessionID)
	silent := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	e0, e0Seq := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e0)
	awaitAcked(t, rig.consumers, sessionID, e0Seq)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	if beforeE1 != nil {
		beforeE1(rig)
	}

	silent.silent.Store(true)
	e1, _ := rig.storeEvent(t, agent)
	requireFrames(t, silent.receive(t, 1), e1)
	// A responsive session must still rewind at this persisted floor.
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the first pause backoff", backoff)
	e2, _ := rig.storeEvent(t, agent)
	fake.Set(backoff.Add(-time.Nanosecond))
	requireRelayStillPaused(t, fake, backoff, silent)
	fake.Set(backoff)
	requireFrames(t, silent.receive(t, 1), e1)
	return rig, fake, silent, e1, e2
}

// expireReceiptWait advances the fake clock once the relay arms the unanswered frame's deadline.
func expireReceiptWait(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	receipt := fake.Now().Add(relayReceiptWait)
	fake.AwaitArmedAt(t, "the unanswered frame's receipt deadline", receipt)
	fake.Set(receipt)
}

// sessionConsumer reads sessionID's consumer through the test's own view of the session consumers.
func (rig *relayRig) sessionConsumer(t *testing.T, sessionID string) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return info
}

// requireSameConsumer fails the test unless after is the consumer before was: no delete and no
// create came between the two reads.
func requireSameConsumer(t *testing.T, what string, before, after *jetstream.ConsumerInfo) {
	t.Helper()
	if after.Name != before.Name || !after.Created.Equal(before.Created) {
		t.Fatalf("%s recreated consumer %s (created %s) as %s (created %s)", what, before.Name, before.Created, after.Name, after.Created)
	}
}

// requireRewinds fails the test unless the relay of sessionID logged one rewind line for each of
// causes, in that order, and no other.
func requireRewinds(t *testing.T, rig *relayRig, sessionID string, causes ...string) {
	t.Helper()
	logs := rig.harness.logs.String()
	var got []string
	for _, line := range edgeSessionLogLines(logs, "INFO", relayRewindPrefix, sessionID) {
		cause, _ := line["cause"].(string)
		got = append(got, cause)
	}
	if !slices.Equal(got, causes) {
		t.Fatalf("the relay of %s logged rewinds caused by %q, want %q:\n%s", sessionID, got, causes, logs)
	}
}

// A registration resumes a relay whose session could not answer without waiting for the next
// pause backoff. The old connection is gone; the session opens a new one and registers with
// its existing epoch while the probe waits for its receipt. That registration ends the next
// pause before the test advances the backoff: it sends the probe again at once, and the
// session's answer to it takes the restart at the ack floor, which sends e2.
func TestARegistrationResumesARelayPausedWhileTheSessionCouldNotAnswer(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_resumed_in_probe"
	rig, fake, gone, e1, e2 := relayInAProbe(t, sessionID)
	gone.close()
	returned := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	expireReceiptWait(t, fake)

	probe := returned.receive(t, 1)[0]
	next := returned.receive(t, 1)[0]
	// The restart may send e1 once more before e2, on a consumer created again at the ack floor:
	// the probe's ack is a plain publish the server may not have applied when the restart reads
	// the consumer, and a received can start the restart before the done lands at all. Either
	// way e1 still counts as awaiting an ack, so it is delivered again, never after e2.
	if next.item.EventID == e1.EventID {
		next = returned.receive(t, 1)[0]
	}
	requireFrames(t, []relayedFrame{probe, next}, e1, e2)
	rig.noneThroughMarker(t, returned, sessionID)
	requireOnePause(t, rig, sessionID)
	lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayResumedPrefix, sessionID)
	if len(lines) != 1 || lines[0]["backoff"] != (2*relayPauseFirst).String() {
		t.Fatalf("the resume was logged %+v, want one INFO line naming the %s backoff it cut short:\n%s", lines, 2*relayPauseFirst, rig.harness.logs.String())
	}
	requireRewinds(t, rig, sessionID, "reply")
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
// oldest unanswered message again at once, by the same probe the backoff sends, and then nothing
// more until the next backoff has passed. The probe keeps the consumer, so a session that
// registers and never answers costs no delete and create of its consumer at its ack floor. That
// registration came before the frame of the probe it earned, so the pause after that probe does
// not take it.
func TestARegistrationEarnsAPausedRelayOneProbe(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probed_once"
	rig, fake, silent, e1, _ := relayInAProbe(t, sessionID)
	before := rig.sessionConsumer(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	expireReceiptWait(t, fake)

	requireFrames(t, silent.receive(t, 1), e1)
	expireReceiptWait(t, fake)
	// Neither the first timer nor the registration can end this pause. The receipt wait
	// ended, but the silent session must now wait for the third rung of the backoff.
	backoff := fake.Now().Add(4 * relayPauseFirst)
	fake.AwaitArmedAt(t, "the pause after the one earned probe", backoff)
	requireRelayStillPaused(t, fake, backoff, silent)
	requireSameConsumer(t, "the probe a same-epoch registration earned", before, rig.sessionConsumer(t, sessionID))
	requireOnePause(t, rig, sessionID)
	if lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayResumedPrefix, sessionID); len(lines) != 1 {
		t.Fatalf("the resume was logged %d times, want once for the one registration:\n%s", len(lines), rig.harness.logs.String())
	}
	requireRewinds(t, rig, sessionID)
}

// A registration that follows a new topic while the relay is paused changes the messages between
// the ack floor and the probe, so it takes the full restart rather than the probe. The followed
// topic's message here was stored above the floor and below e1, before the session followed it:
// a probe would send e1 ahead of it. The restart at the floor, on a consumer created again there,
// sends it first, then e1 and e2, in stream order.
func TestARegistrationThatFollowsATopicDuringAPauseRestartsAtTheAckFloor(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_follows_in_probe"
	const topic = "notifications.dispatch.issue.FOLLOWED.comment"
	var followed contracts.Envelope
	rig, fake, silent, e1, e2 := relayInAProbeAfter(t, sessionID, func(rig *relayRig) {
		followed, _ = rig.storeEvent(t, topic)
	})
	before := rig.sessionConsumer(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	expireReceiptWait(t, fake)

	requireFrames(t, silent.receive(t, 1), followed)
	requireFrames(t, silent.receive(t, 2), e1, e2)
	if after := rig.sessionConsumer(t, sessionID); after.Name == before.Name && after.Created.Equal(before.Created) {
		t.Fatalf("a registration that followed %s kept consumer %s (created %s) rather than restarting it at its ack floor", topic, before.Name, before.Created)
	}
	requireRewinds(t, rig, sessionID, "wake_filter_changed")
}

// A probe whose read of its consumer fails without an answer, as a read the hub is too slow to
// answer within the call budget does, stays paused: it sends nothing, keeps the consumer and backs
// off to the next rung. The next probe, whose read is answered, sends the oldest unanswered
// message again. The fault fails the first read only, so a relay that took the failure for a
// restart restarts at once and the row fails at once.
func TestAPausedProbeWhoseConsumerReadFailsKeepsTheConsumerAndBacksOff(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probe_read_fails"
	rig, fake, silent, e1, _ := relayInAProbe(t, sessionID)
	before := rig.sessionConsumer(t, sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(2 * relayPauseFirst)
	fake.AwaitArmedAt(t, "the pause after the first probe", backoff)

	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	read := make(chan struct{})
	var once sync.Once
	rig.deps.consumers.consumers.SetInfoFault(func(consumer string) error {
		failed := false
		if consumer == name {
			once.Do(func() {
				failed = true
				close(read)
			})
		}
		if failed {
			return context.DeadlineExceeded
		}
		return nil
	})
	t.Cleanup(func() { rig.deps.consumers.consumers.SetInfoFault(nil) })
	fake.Set(backoff)
	testwait.Receive(t, "the probe's read of its consumer", read)

	next := backoff.Add(4 * relayPauseFirst)
	receipt := backoff.Add(relayReceiptWait)
	fake.AwaitArmedWhere(t, "the next pause backoff, or the receipt wait of a restart's frames", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, next.Equal) || slices.ContainsFunc(armed, receipt.Equal)
	})
	requireRelayStillPaused(t, fake, next, silent)
	requireSameConsumer(t, "a probe whose consumer read failed", before, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig, sessionID)

	fake.Set(next)
	requireFrames(t, silent.receive(t, 1), e1)
	requireSameConsumer(t, "the probe after the failed read", before, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig, sessionID)
}
