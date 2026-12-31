package main

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/nats-io/nats.go/jetstream"
)

const relayResumedPrefix = "session relay resumed:"

const relayRewindPrefix = "session relay ends its pause probe"

func relayInAProbe(t *testing.T, sessionID string) (*relayRig, *clocktest.Fake, *sessionStandIn, contracts.Envelope, contracts.Envelope) {
	t.Helper()
	return relayInAProbeAfter(t, sessionID, nil)
}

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

func expireReceiptWait(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	receipt := fake.Now().Add(relayReceiptWait)
	fake.AwaitArmedAt(t, "the unanswered frame's receipt deadline", receipt)
	fake.Set(receipt)
}

func expireReceiptWaitIntoPause(t *testing.T, fake *clocktest.Fake, pause time.Duration) time.Time {
	t.Helper()
	receipt := fake.Now().Add(relayReceiptWait)
	backoff := receipt.Add(pause)
	onlyReceipt := func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, receipt.Equal) && !slices.ContainsFunc(armed, backoff.Equal)
	}
	for moved := false; !moved; {
		fake.AwaitArmedWhere(t, "the unanswered frame's receipt deadline, with no other timer due at the end of the pause after it", onlyReceipt)
		_, moved = fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) { return receipt, onlyReceipt(armed) })
	}
	fake.AwaitArmedAt(t, "the relay's own pause", backoff)
	return backoff
}

func (rig *relayRig) sessionConsumer(t *testing.T, sessionID string) *jetstream.ConsumerInfo {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return info
}

func requireSameConsumer(t *testing.T, what string, before, after *jetstream.ConsumerInfo) {
	t.Helper()
	if after.Name != before.Name || !after.Created.Equal(before.Created) {
		t.Fatalf("%s recreated consumer %s (created %s) as %s (created %s)", what, before.Name, before.Created, after.Name, after.Created)
	}
}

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

func TestARegistrationEarnsAPausedRelayOneProbe(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probed_once"
	rig, fake, silent, e1, _ := relayInAProbe(t, sessionID)
	before := rig.sessionConsumer(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	expireReceiptWait(t, fake)

	requireFrames(t, silent.receive(t, 1), e1)
	expireReceiptWait(t, fake)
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

func TestARegistrationThatFollowsATopicDuringAPauseRestartsAtTheAckFloor(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_follows_in_probe"
	const topic = "notifications.dispatch.issue.FOLLOWED.comment"
	rig, fake, silent, e1, e2 := relayInAProbeAfter(t, sessionID, func(rig *relayRig) {
		rig.storeEvent(t, topic)
	})
	before := rig.sessionConsumer(t, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", topic))
	expireReceiptWait(t, fake)

	followed, _ := rig.storeEvent(t, topic)
	again := silent.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{again}, e1)
	silent.reply(again, bus.RelayReplyReceived)
	requireFrames(t, silent.receive(t, 2), e2, followed)
	requireSameConsumer(t, "a registration that followed "+topic, before, rig.sessionConsumer(t, sessionID))
	requireRewinds(t, rig, sessionID, "wake_filter_changed")
}

func TestAPausedProbeWhoseConsumerReadFailsKeepsTheConsumerAndBacksOff(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_probe_read_fails"
	rig, fake, silent, e1, _ := relayInAProbe(t, sessionID)
	before := rig.sessionConsumer(t, sessionID)
	backoff := expireReceiptWaitIntoPause(t, fake, 2*relayPauseFirst)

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

func TestAnEventOnTheOtherFormOfAFollowedTopicComesAgainInAProbeAndAfterARestart(t *testing.T) {
	t.Parallel()
	rig, fake := newRelayRigOnFakeClock(t)
	sessionID := "ses_other_topic_form_" + id.New()
	const followed, stored = "notifications.dispatch.issue.PROBE.PROBE-1.>", "notifications.dispatch.issue.PROBE-1.comment.created"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1", followed))
	event, _ := rig.storeEvent(t, stored)
	requireFrames(t, standIn.receive(t, 1), event)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the first pause backoff", backoff)
	fake.Set(backoff)
	requireFrames(t, standIn.receive(t, 1), event)
	requireRewinds(t, rig, sessionID)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-2", followed))
	requireFrames(t, standIn.receive(t, 1), event)
}
