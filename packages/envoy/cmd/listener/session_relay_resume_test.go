package main

import (
	"context"
	"slices"
	"sync"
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

// awaitProbeReply waits, within Eventually's minute, for the relay to record reply as the last
// answer to held, a frame it retains as its probe. A reply to a token the relay already retired
// is never recorded, so that defect fails the row within the minute, not at the binary's deadline.
func awaitProbeReply(t *testing.T, rig *relayRig, held *relayFrame, reply string) {
	t.Helper()
	testwait.Eventually(t, "the relay to record "+reply+" for its retained probe", func() bool {
		rig.relays.framesMu.Lock()
		defer rig.relays.framesMu.Unlock()
		return held.probeReply == reply
	})
}

// requireProbeKept fails the test unless the relay still retains held as its probe: no restart
// has retired its token.
func requireProbeKept(t *testing.T, rig *relayRig, held *relayFrame) {
	t.Helper()
	rig.relays.framesMu.Lock()
	kept := held.run.probe == held
	rig.relays.framesMu.Unlock()
	if !kept {
		t.Fatal("received retired the probe before its terminal reply or receipt deadline")
	}
}

// awaitArmedPromptly is the fake's AwaitArmedAt within Eventually's minute, for a timer a defect of
// the probe's terminal wait would never arm.
func awaitArmedPromptly(t *testing.T, fake *clocktest.Fake, what string, at time.Time) {
	t.Helper()
	testwait.Eventually(t, what, func() bool { return slices.ContainsFunc(fake.Armed(), at.Equal) })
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

	probe := returned.receive(t, 1)
	requireFrames(t, probe, e1)
	receivePastOneAckRaceCopy(t, returned, e1, e2)
	rig.noneThroughMarker(t, returned, sessionID)
	requireOnePause(t, rig, sessionID)
	lines := edgeSessionLogLines(rig.harness.logs.String(), "INFO", relayResumedPrefix, sessionID)
	if len(lines) != 1 || lines[0]["backoff"] != (2*relayPauseFirst).String() {
		t.Fatalf("the resume was logged %+v, want one INFO line naming the %s backoff it cut short:\n%s", lines, 2*relayPauseFirst, rig.harness.logs.String())
	}
	requireRewinds(t, rig, sessionID, "reply")
}

// A received reply to a resent probe keeps its token until done, nak or that probe's receipt
// deadline. A prompt done finishes the probe before the restart; nak keeps its delay; silence after
// received, or a done after the deadline restart retires the token, leaves e1 to be sent again.
func TestAReceivedProbeWaitsForATerminalReplyOrItsReceiptDeadline(t *testing.T) {
	t.Parallel()
	for _, reply := range []string{"done", "received only", "nak", "late done"} {
		t.Run(reply, func(t *testing.T) {
			const sessionID = "ses_probe_terminal"
			rig, fake := newRelayRigOnFakeClock(t)
			standIn, e1, e2, backoff := pauseSessionRelay(t, rig, fake, sessionID)
			fake.Set(backoff)
			probe := standIn.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{probe}, e1)
			deadline := fake.Now().Add(relayReceiptWait)
			fake.AwaitArmedAt(t, "the resent probe's receipt deadline", deadline)
			before := rig.sessionConsumer(t, sessionID)
			var held *relayFrame
			withHeldRelayFrame(t, rig, probe, func(frame *relayFrame) { held = frame })

			standIn.reply(probe, relayReplyReceived)
			testwait.Eventually(t, "the relay to take the probe's receipt without retiring it", func() bool {
				requireProbeKept(t, rig, held)
				rig.relays.framesMu.Lock()
				defer rig.relays.framesMu.Unlock()
				return held.probeReply == relayReplyReceived && len(held.run.replied) == 0
			})
			fake.Set(deadline.Add(-time.Nanosecond))
			requireRelayStillPaused(t, fake, deadline, standIn)
			requireSameConsumer(t, "a probe answered received but not done", before, rig.sessionConsumer(t, sessionID))
			requireProbeKept(t, rig, held)

			switch reply {
			case "done":
				standIn.reply(probe, relayReplyDone)
				awaitProbeReply(t, rig, held, relayReplyDone)
				for _, frame := range receivePastOneAckRaceCopy(t, standIn, e1, e2) {
					standIn.reply(frame, relayReplyDone)
				}
			case "nak":
				standIn.reply(probe, relayReplyNak)
				awaitProbeReply(t, rig, held, relayReplyNak)
				until := fake.Now().Add(relayNakDelay)
				awaitArmedPromptly(t, fake, "the received probe's NAK delay", until)
				fake.Set(until.Add(-time.Nanosecond))
				requireRelayStillPaused(t, fake, until, standIn)
				requireSameConsumer(t, "a received probe waiting out its NAK delay", before, rig.sessionConsumer(t, sessionID))
				fake.Set(until)
				frames := standIn.receive(t, 2)
				requireFrames(t, frames, e1, e2)
				for _, frame := range frames {
					standIn.reply(frame, relayReplyDone)
				}
			default:
				standIn.reply(probe, "not-a-reply")
				fake.Set(deadline)
				frames := standIn.receive(t, 2)
				requireFrames(t, frames, e1, e2)
				if after := rig.sessionConsumer(t, sessionID); after.Name == before.Name && after.Created.Equal(before.Created) {
					t.Fatal("the receipt deadline did not restart the consumer")
				}
				if reply == "late done" {
					// The old token cannot acknowledge the restarted consumer's unanswered e1.
					standIn.reply(probe, relayReplyDone)
					standIn.reply(frames[1], relayReplyDone)
					testwait.Until(t, "e2 to be acknowledged while e1 stays pending after stale done", func() (uint64, bool) {
						info := rig.sessionConsumer(t, sessionID)
						if info.AckFloor.Stream >= probe.seq {
							t.Fatalf("stale probe done advanced the restarted consumer's floor to %d, past unanswered e1 at %d", info.AckFloor.Stream, probe.seq)
						}
						return info.AckFloor.Stream, info.NumAckPending == 1 && info.AckFloor.Stream == before.AckFloor.Stream
					})
					standIn.reply(frames[0], relayReplyDone)
				} else {
					for _, frame := range frames {
						standIn.reply(frame, relayReplyDone)
					}
				}
			}
			standIn.silent.Store(false)
			marker := rig.noneThroughMarker(t, standIn, sessionID)
			awaitAcked(t, rig.consumers, sessionID, marker.seq)
		})
	}
}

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
