package main

import (
	"maps"
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below count what a message too large to frame comes to once the relay sends its notice
// in the frame's place (sendFrame): the notice that went out is one copy sent and the relay's one
// refusal of the message, too_large, and the session's answer to the notice is no receipt or
// completion of the message (onReply), its nak alone counting as the session's nak. Each rig takes
// noticeAckWindow, so the server sends nothing again on its own before the test binary's deadline,
// and the counts are the listener's alone
// (docs/testing/a-test-asserts-no-count-of-work-a-broker-may-repeat.md).

// The series the notice rows read, beside gapSeries.
var (
	sentOutcome        = outcomeSeries(outcomeSent)
	receivedOutcome    = outcomeSeries(outcomeReceived)
	doneOutcome        = outcomeSeries(outcomeDone)
	nakOutcome         = outcomeSeries(outcomeNak)
	redeliveredOutcome = outcomeSeries(outcomeRedelivered)
	refusedOutcome     = outcomeSeries(outcomeRefused)
	tooLargeRefusal    = refusalSeries(refusalTooLarge)
)

// newNoticeOutcomeRig is newRelayRigUnownedOnFakeClock whose consumers take window's ack wait
// (noticeAckWindow.configure) and whose delivery counts its outcomes, as an outcomeRig whose fake
// clock the relay runs on (outcomeRigOver). It does not hold its binding yet.
func newNoticeOutcomeRig(t *testing.T, window noticeAckWindow) *outcomeRig {
	t.Helper()
	rig, _ := newRelayRigUnownedOnFakeClock(t)
	window.configure(rig.relays)
	return outcomeRigOver(rig)
}

// tooLargeOutcomeRig is a tooLargeRig whose delivery counts its outcomes (counted.met) and whose
// stand-in answers nothing after the first message, so each row answers the notice itself.
// warmedUp is what that first message left counted.
type tooLargeOutcomeRig struct {
	tooLargeRig
	counted  *outcomeRig
	warmedUp outcomeCounts
}

// newTooLargeOutcomeRig is a tooLargeOutcomeRig on newNoticeOutcomeRig, which each of configure
// changes before it holds its binding.
func newTooLargeOutcomeRig(t *testing.T, sessionID string, configure ...func(*outcomeRig)) tooLargeOutcomeRig {
	t.Helper()
	window := newNoticeAckWindow(t)
	counted := newNoticeOutcomeRig(t, window)
	for _, change := range configure {
		change(counted)
	}
	counted.relays.setOwned(true)
	tooLarge := tooLargeRigOver(t, counted.relayRig, window, sessionID, func(relayedFrame) []string { return nil })
	// The first message's receipt and completion counted before the acknowledgement tooLargeRigOver
	// waited for, so they are final here. Its receipt is received, or a receipt after a hand-over
	// where the relay's first start read the stream after the message was stored.
	received, handover := seriesValue(t, counted.met, receivedOutcome), seriesValue(t, counted.met, handoverReceiptsMetric)
	if received+handover != 1 {
		t.Fatalf("UNKNOWN: the first message counted %g receipts and %g receipts after a hand-over, want one in all", received, handover)
	}
	return tooLargeOutcomeRig{tooLargeRig: tooLarge, counted: counted, warmedUp: outcomeCounts{
		sentOutcome: 1, receivedOutcome: received, handoverReceiptsMetric: handover, doneOutcome: 1, nakOutcome: 0, redeliveredOutcome: 0,
		refusedOutcome: 0, tooLargeRefusal: 0, gapSeries: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0,
	}}
}

// after is warmedUp with delta added to each series delta names: what the rig's series read once
// the row's own events counted delta.
func (r tooLargeOutcomeRig) after(delta outcomeCounts) outcomeCounts {
	want := maps.Clone(r.warmedUp)
	for series, n := range delta {
		want[series] += n
	}
	return want
}

// notice is the stand-in's next frame, which must be the notice of the rig's banded message.
func (r tooLargeOutcomeRig) notice(t *testing.T) relayedFrame {
	t.Helper()
	return requireEventuallyDelivered(t, r.standIn, noticeEventOf(t, r.relayRig, r.bandSeq), listenerWaitBound(t))
}

// storeNext stores a message on the session's agent subject, whose frame must be the stand-in's
// next, and returns that frame with the message's stream sequence.
func (r tooLargeOutcomeRig) storeNext(t *testing.T) (relayedFrame, uint64) {
	t.Helper()
	item, seq := r.storeEvent(t, r.agent)
	frame := r.standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	return frame, seq
}

// of is want's value of each of series alone: a row awaits those (awaitCounts), then requires the
// whole of want at once (requireCounts).
func (want outcomeCounts) of(series ...string) outcomeCounts {
	picked := outcomeCounts{}
	for _, name := range series {
		picked[name] = want[name]
	}
	return picked
}

// A notice the session answers received and then done counts one copy sent and the relay's one
// refusal of the message under too_large once it went out, before the session answers anything,
// and still one while the session has answered received alone; the session's received and its
// done count no receipt and no completion, and the done lets the message go, so no receipt is open
// and no message awaits one.
//
// A fence reads each answer: a later message's frame, which the stand-in answers on the same
// connection after its answer to the notice, so the relay reads it after that answer (onReply runs
// one at a time). The first fence is answered done alone, which is its receipt and its completion,
// and the second is requireSettledBeforeFence's, which reads the notice's done off the consumer;
// each fence's frame is a copy sent, its receipt received and its completion done.
func TestATooLargeNoticeAnsweredDoneCountsOneRefusalAndNoReceipt(t *testing.T) {
	t.Parallel()
	rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_done")
	met := rig.counted.met
	notice := rig.notice(t)
	sent := rig.after(outcomeCounts{sentOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, sent.of(sentOutcome))
	requireCounts(t, met, sent)

	rig.standIn.reply(notice, bus.RelayReplyReceived)
	fence, _ := rig.storeNext(t)
	rig.standIn.reply(fence, bus.RelayReplyDone)
	received := rig.after(outcomeCounts{sentOutcome: 2, receivedOutcome: 1, doneOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, received.of(sentOutcome, doneOutcome))
	requireCounts(t, met, received)

	rig.standIn.reply(notice, bus.RelayReplyDone)
	rig.requireSettledBeforeFence(t, rig.standIn, rig.sessionID, rig.bandSeq)
	done := rig.after(outcomeCounts{sentOutcome: 3, receivedOutcome: 2, doneOutcome: 2, refusedOutcome: 1, tooLargeRefusal: 1})
	awaitCounts(t, met, done.of(sentOutcome))
	requireCounts(t, met, done)
}

// A nak of the notice has the server deliver the message again, so the relay sends the notice again,
// and the done to that notice lets the message go: two copies of the message sent, the second
// counting in the nak and not as a redelivery, one nak, and one refusal under too_large however
// often the notice goes out. The redelivery is the server's own timer (NakWithDelay), which
// shortenEdgeNakLadder shortens. requireSettledBeforeFence reads the done, behind a fence whose
// frame is a copy sent, its receipt received and its completion done.
func TestANakedTooLargeNoticeCountsOneNakAndOneRefusalForTwoCopies(t *testing.T) {
	t.Parallel()
	rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_nak", func(counted *outcomeRig) { shortenEdgeNakLadder(counted.relays) })
	met := rig.counted.met
	first := rig.notice(t)
	sent := rig.after(outcomeCounts{sentOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, sent.of(sentOutcome))
	requireCounts(t, met, sent)

	rig.standIn.reply(first, bus.RelayReplyNak)
	again := rig.notice(t)
	if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); again.seq != rig.bandSeq || delivered != "2" || again.msg.Reply == first.msg.Reply {
		t.Fatalf("the notice sent again after the nak carries stream sequence %d, %s %q and reply %q (the first notice's %q), want the message's own %d, delivery 2 and a reply of its own",
			again.seq, bus.RelayHeaderDelivered, delivered, again.msg.Reply, first.msg.Reply, rig.bandSeq)
	}
	naked := rig.after(outcomeCounts{sentOutcome: 2, nakOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, naked.of(sentOutcome))
	requireCounts(t, met, naked)

	rig.standIn.reply(again, bus.RelayReplyDone)
	rig.requireSettledBeforeFence(t, rig.standIn, rig.sessionID, rig.bandSeq)
	done := rig.after(outcomeCounts{sentOutcome: 3, receivedOutcome: 1, doneOutcome: 1, nakOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1})
	awaitCounts(t, met, done.of(sentOutcome))
	requireCounts(t, met, done)
}

// An edge socket that holds a notice it cannot show to be the message's answers it nak, marked
// withheld under the hold's reason (relaySocket.withhold), and that answer can reach the relay
// after the notice's publish and before sendFrame counts the message's refusal. It is the message's
// too_large refusal all the same: one refusal, under too_large and none under other, and no receipt,
// completion or nak; the relay's own count after it counts nothing more. The relay's logger holds
// the relay at the notice's WARN line, which publishTooLargeNotice writes after the publish and
// before sendFrame counts (pausedLine), until the marked nak has counted; the copy sent, counted
// once the publish returns after the count, fences the relay's own count. The relay sends the
// message again no sooner than relayNakDelayMax, 30 s, after the nak, its nak delay set past that
// cap (relayNakDelayFor), and the row reads its last count within about a second of the nak (five
// runs of the row took 3.9 s), so the copies sent are the row's alone.
func TestAHeldNoticeAnsweredBeforeItsRefusalCountsIsATooLargeRefusal(t *testing.T) {
	t.Parallel()
	var paused *pausedLine
	rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_held", func(counted *outcomeRig) {
		paused = newPausedLine(t, counted.harness.logs, "session relay sent a notice in place of a message too large to relay")
		counted.relays.logger = logging.NewWithWriter("test-machine", paused)
		counted.relays.nakDelay = time.Hour
	})
	met := rig.counted.met
	testwait.Receive(t, "the relay held at its notice's WARN line", paused.reached)
	requireCounts(t, met, rig.after(nil).of(refusedOutcome))
	notice := rig.notice(t)
	held := &natsgo.Msg{Subject: notice.msg.Reply, Header: natsgo.Header{}, Data: []byte(bus.RelayReplyNak)}
	held.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	held.Header.Set(relayHeaderAnswerReason, withheldNoticeUnread)
	if err := rig.standIn.conn.PublishMsg(held); err != nil {
		t.Fatalf("answer the notice as a holding edge socket does: %v", err)
	}
	answered := rig.after(outcomeCounts{refusedOutcome: 1, tooLargeRefusal: 1})
	answered[refusalSeries(metrics.Other)] = 0
	// deliveryOutcomes.refused adds the total and then the reason, so the row waits for the nak's
	// reason, too_large or other, to count before it reads the total.
	testwait.Until(t, "the marked nak's refusal to count under a reason", func() (float64, bool) {
		counted := seriesValue(t, met, tooLargeRefusal) + seriesValue(t, met, refusalSeries(metrics.Other))
		return counted, counted >= 1
	})
	requireCounts(t, met, answered.of(refusedOutcome, tooLargeRefusal, refusalSeries(metrics.Other), receivedOutcome, doneOutcome, nakOutcome))

	paused.letGo()
	counted := rig.after(outcomeCounts{sentOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1})
	counted[refusalSeries(metrics.Other)] = 0
	awaitCounts(t, met, counted.of(sentOutcome))
	requireCounts(t, met, counted.of(sentOutcome, refusedOutcome, tooLargeRefusal, refusalSeries(metrics.Other), receivedOutcome, doneOutcome, nakOutcome, redeliveredOutcome))
}

// A message too large to frame that is the first frame after a gap goes out as its notice under
// the gap's mark (TestATooLargeFrameOfAFollowedTopicOrAfterAGapBecomesItsNotice), and the notice
// counts that gap notice (gapNotices.frameSent), as the message's frame would have: one gap in all,
// and the later messages, which carry no mark, count none. The relay's first start is awaited before
// the later messages are stored, so their receipts count as received; requireSettledBefore reads
// every answer the stand-in gave.
func TestAGapCarriedByATooLargeNoticeCountsOneGapNotice(t *testing.T) {
	t.Parallel()
	window := newNoticeAckWindow(t)
	rig := newNoticeOutcomeRig(t, window)
	const sessionID = "ses_too_large_outcome_gap"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	registerPastItsStart(t, rig.relayRig, sessionID)
	window.require(t, rig.consumers, sessionID)
	_, bandSeq := storeSized(t, rig.relayRig, agent, int(rig.harness.client.Conn.MaxPayload()))
	rig.relays.setOwned(true)
	rig.awaitStarted(t, sessionID)
	first, _ := rig.storeEvent(t, agent)
	second, lastSeq := rig.storeEvent(t, agent)

	frames := standIn.receive(t, 3)
	requireFrames(t, frames, noticeEventOf(t, rig.relayRig, bandSeq), first, second)
	requireFrameGap(t, frames[0], true)
	for _, later := range frames[1:] {
		requireFrameGap(t, later, false)
	}
	requireSettledBefore(t, rig.consumers, sessionID, bandSeq, lastSeq)
	want := outcomeCounts{
		sentOutcome: 3, gapSeries: 1, receivedOutcome: 2, doneOutcome: 2, nakOutcome: 0, redeliveredOutcome: 0, handoverReceiptsMetric: 0,
		refusedOutcome: 1, tooLargeRefusal: 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0,
	}
	awaitCounts(t, rig.met, want.of(sentOutcome))
	requireCounts(t, rig.met, want)
}

// A done to a notice a pause forgot counts nothing more: the relay counted its refusal of the
// message at the notice's publish, and the done, which reaches the relay under the notice's token
// kept beside the frame's (forgottenLocked), only lets the message go in its record, so it no
// longer awaits a receipt.
//
// The session answers the notice and a later message, the held message, received, and a third
// message done, its receipt and its completion, which shows the relay read both receipts before
// it; the held message's receipt stays open. It leaves a fourth unanswered: the pause on that one
// keeps it as its probe and forgets the notice and the held message (rememberProbe), and its forget
// record names the message's stream sequence. The session then answers done to the notice and to
// the held message, on the same connection and in that order; the held message's done, a completion
// on a forgotten token that closes the one open receipt, shows the relay read the notice's done.
func TestALateDoneToAForgottenTooLargeNoticeCountsNothingMore(t *testing.T) {
	t.Parallel()
	var lines *cmdtest.LockedBuffer
	rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_forgotten", func(counted *outcomeRig) { _, lines = withRelayLog(t, counted) })
	met := rig.counted.met
	notice := rig.notice(t)
	rig.standIn.reply(notice, bus.RelayReplyReceived)
	held, heldSeq := rig.storeNext(t)
	rig.standIn.reply(held, bus.RelayReplyReceived)
	fence, _ := rig.storeNext(t)
	rig.standIn.reply(fence, bus.RelayReplyDone)
	received := rig.after(outcomeCounts{sentOutcome: 3, receivedOutcome: 2, doneOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, openReceiptsMetric: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, received.of(sentOutcome, doneOutcome))
	requireCounts(t, met, received)

	rig.counted.pauseOn(t, rig.standIn, rig.sessionID)
	forgets := awaitRelayRecords(t, lines, relayEventForget, map[string]any{"session_id": rig.sessionID}, 1)
	if len(forgets) != 1 || forgets[0]["cause"] != string(relayForgetPause) || !slices.Equal(recordSeqs(t, forgets[0]), []uint64{rig.bandSeq, heldSeq}) {
		t.Fatalf("the pause wrote the forget records %v, want one of cause pause naming the message's %d and the held message's %d", forgets, rig.bandSeq, heldSeq)
	}
	if live, kept := rig.counted.tokenHeld(notice); live || !kept {
		t.Fatalf("after the pause the notice's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}

	rig.standIn.reply(notice, bus.RelayReplyDone)
	rig.standIn.reply(held, bus.RelayReplyDone)
	done := rig.after(outcomeCounts{sentOutcome: 4, receivedOutcome: 2, doneOutcome: 2, refusedOutcome: 1, tooLargeRefusal: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, done.of(openReceiptsMetric))
	requireCounts(t, met, done)
}
