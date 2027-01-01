package main

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
)

var (
	sentOutcome        = outcomeSeries(outcomeSent)
	receivedOutcome    = outcomeSeries(outcomeReceived)
	doneOutcome        = outcomeSeries(outcomeDone)
	nakOutcome         = outcomeSeries(outcomeNak)
	redeliveredOutcome = outcomeSeries(outcomeRedelivered)
	refusedOutcome     = outcomeSeries(outcomeRefused)
	tooLargeRefusal    = refusalSeries(refusalTooLarge)
)

func newNoticeOutcomeRig(t *testing.T, window noticeAckWindow, edge *edgeGrant) *outcomeRig {
	t.Helper()
	rig, _ := newRelayRigUnownedOnFakeClockAs(t, edge)
	window.configure(rig.relays)
	return outcomeRigOver(rig)
}

type tooLargeOutcomeRig struct {
	tooLargeRig
	counted  *outcomeRig
	warmedUp outcomeCounts
}

func newTooLargeOutcomeRig(t *testing.T, sessionID string, configure ...func(*outcomeRig)) tooLargeOutcomeRig {
	t.Helper()
	return newTooLargeOutcomeRigAs(t, nil, sessionID, configure...)
}

func newTooLargeOutcomeRigAs(t *testing.T, edge *edgeGrant, sessionID string, configure ...func(*outcomeRig)) tooLargeOutcomeRig {
	t.Helper()
	window := newNoticeAckWindow(t)
	counted := newNoticeOutcomeRig(t, window, edge)
	for _, change := range configure {
		change(counted)
	}
	counted.relays.setOwned(endlessTerm())
	tooLarge := tooLargeRigOver(t, counted.relayRig, window, sessionID, func(relayedFrame) []string { return nil })
	received, handover := seriesValue(t, counted.met, receivedOutcome), seriesValue(t, counted.met, handoverReceiptsMetric)
	if received+handover != 1 {
		t.Fatalf("UNKNOWN: the first message counted %g receipts and %g receipts after a hand-over, want one in all", received, handover)
	}
	return tooLargeOutcomeRig{tooLargeRig: tooLarge, counted: counted, warmedUp: outcomeCounts{
		sentOutcome: 1, receivedOutcome: received, handoverReceiptsMetric: handover, doneOutcome: 1, nakOutcome: 0, redeliveredOutcome: 0,
		refusedOutcome: 0, tooLargeRefusal: 0, gapSeries: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0,
	}}
}

func (r tooLargeOutcomeRig) after(delta outcomeCounts) outcomeCounts {
	want := maps.Clone(r.warmedUp)
	for series, n := range delta {
		want[series] += n
	}
	return want
}

func (r tooLargeOutcomeRig) notice(t *testing.T) relayedFrame {
	t.Helper()
	return requireEventuallyDelivered(t, r.standIn, noticeEventOf(t, r.relayRig, r.bandSeq), listenerWaitBound(t))
}

func (r tooLargeOutcomeRig) storeNext(t *testing.T) (relayedFrame, uint64) {
	t.Helper()
	item, seq := r.storeEvent(t, r.agent)
	frame := r.standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	return frame, seq
}

func (want outcomeCounts) of(series ...string) outcomeCounts {
	picked := outcomeCounts{}
	for _, name := range series {
		picked[name] = want[name]
	}
	return picked
}

// A notice the session answers received and then done counts one copy sent, and its one refusal
// under too_large only at the done that settles the message: none while the notice is out or
// answered received alone. The session's received and its done count no receipt and no
// completion, and the done lets the message go, so no receipt is open and no message awaits one.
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
	sent := rig.after(outcomeCounts{sentOutcome: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, sent.of(sentOutcome))
	requireCounts(t, met, sent)

	rig.standIn.reply(notice, bus.RelayReplyReceived)
	fence, _ := rig.storeNext(t)
	rig.standIn.reply(fence, bus.RelayReplyDone)
	received := rig.after(outcomeCounts{sentOutcome: 2, receivedOutcome: 1, doneOutcome: 1, awaitingReceiptMetric: 1})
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
// counting in the nak and not as a redelivery, one nak, and one refusal under too_large, counted at
// that done: the nak'd notice counts none. The redelivery is the server's own timer
// (NakWithDelay), which shortenEdgeNakLadder shortens. requireSettledBeforeFence reads the done,
// behind a fence whose frame is a copy sent, its receipt received and its completion done.
func TestANakedTooLargeNoticeCountsOneNakAndOneRefusalForTwoCopies(t *testing.T) {
	t.Parallel()
	rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_nak", func(counted *outcomeRig) { shortenEdgeNakLadder(counted.relays) })
	met := rig.counted.met
	first := rig.notice(t)
	sent := rig.after(outcomeCounts{sentOutcome: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, sent.of(sentOutcome))
	requireCounts(t, met, sent)

	rig.standIn.reply(first, bus.RelayReplyNak)
	again := rig.notice(t)
	if delivered := again.msg.Header.Get(bus.RelayHeaderDelivered); again.seq != rig.bandSeq || delivered != "2" || again.msg.Reply == first.msg.Reply {
		t.Fatalf("the notice sent again after the nak carries stream sequence %d, %s %q and reply %q (the first notice's %q), want the message's own %d, delivery 2 and a reply of its own",
			again.seq, bus.RelayHeaderDelivered, delivered, again.msg.Reply, first.msg.Reply, rig.bandSeq)
	}
	naked := rig.after(outcomeCounts{sentOutcome: 2, nakOutcome: 1, awaitingReceiptMetric: 1})
	awaitCounts(t, met, naked.of(sentOutcome))
	requireCounts(t, met, naked)

	rig.standIn.reply(again, bus.RelayReplyDone)
	rig.requireSettledBeforeFence(t, rig.standIn, rig.sessionID, rig.bandSeq)
	done := rig.after(outcomeCounts{sentOutcome: 3, receivedOutcome: 1, doneOutcome: 1, nakOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1})
	awaitCounts(t, met, done.of(sentOutcome))
	requireCounts(t, met, done)
}

// An edge socket that holds a notice it cannot show to be the message's answers it nak, marked
// withheld under the hold's reason (relaySocket.withhold). That is a nak of the notice: one nak, no
// refusal under too_large or under the hold's reason, which no reason list names, so it would
// count under other, and no receipt or completion; the copy sent after it decides the message. The
// relay sends the message again no sooner than relayNakDelayMax, 30 s, after the nak, its nak delay
// set past that cap (relayNakDelayFor), so the row's counts hold no second copy. A fence reads the
// answer: a later message's frame, which the stand-in answers done alone on the same connection
// after the held answer, so the relay reads it after that answer (onReply runs one at a time); the
// fence's frame is a copy sent, its receipt received and its completion done. Control: the
// notice's marked answer read as a withheld refusal under the hold's reason counts one under other
// and no nak.
func TestAHeldNoticesMarkedNakCountsANakAndNoRefusal(t *testing.T) {
	t.Parallel()
	rig := newTooLargeOutcomeRigAs(t, testEdgeGrant(t, metrics.New()), "ses_too_large_outcome_held", func(counted *outcomeRig) { counted.relays.nakDelay = time.Hour })
	met := rig.counted.met
	notice := rig.notice(t)
	held := &natsgo.Msg{Subject: notice.msg.Reply, Header: natsgo.Header{}, Data: []byte(bus.RelayReplyNak)}
	held.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	held.Header.Set(relayHeaderAnswerReason, withheldNoticeUnread)
	if err := rig.standIn.conn.PublishMsg(held); err != nil {
		t.Fatalf("answer the notice as a holding edge socket does: %v", err)
	}
	fence, _ := rig.storeNext(t)
	rig.standIn.reply(fence, bus.RelayReplyDone)
	want := rig.after(outcomeCounts{sentOutcome: 2, receivedOutcome: 1, doneOutcome: 1, nakOutcome: 1, awaitingReceiptMetric: 1})
	want[refusalSeries(metrics.Other)] = 0
	awaitCounts(t, met, want.of(sentOutcome, doneOutcome))
	requireCounts(t, met, want)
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
	rig := newNoticeOutcomeRig(t, window, nil)
	const sessionID = "ses_too_large_outcome_gap"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, answerDone)
	registerPastItsStart(t, rig.relayRig, sessionID)
	window.require(t, rig.consumers, sessionID)
	_, bandSeq := storeSized(t, rig.relayRig, agent, int(rig.harness.client.Conn.MaxPayload()))
	rig.relays.setOwned(endlessTerm())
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

// A message whose frame has room for no gap mark goes out whole, and the gap it would have carried
// goes with the next frame, where it counts one gap notice. A gap that a host confirms is told again
// at its next registration, so there the next frame carries the edge's repository mark alone. A
// restart between the two frames loses nothing: the message goes out whole again, and the next frame
// still carries the gap. Control: a relay that keeps the gap on the message's frame sends the
// message's too_large notice and counts its refusal.
func TestAGapTheFrameHasNoRoomForGoesWithTheNextFrame(t *testing.T) {
	t.Parallel()
	oweMark := func(t *testing.T, rig *outcomeRig, sessionID string) string {
		awaitRelayPassEnd(t, rig.relays)
		oweRepositoryGap(rig.relays, sessionID)
		return rig.relays.owedRepositoryGap(sessionID)
	}
	retention := func(t *testing.T, rig *outcomeRig, sessionID string) string {
		registerPastItsStart(t, rig.relayRig, sessionID)
		return ""
	}
	repository := func(t *testing.T, rig *outcomeRig, sessionID string) string {
		rig.register(t, sessionID)
		return oweMark(t, rig, sessionID)
	}
	for _, row := range []struct {
		name, sessionID string
		reason          bus.RelayGapReason
		owe             func(t *testing.T, rig *outcomeRig, sessionID string) (mark string)
		restarts        bool
	}{
		{"the stream's gap, for a host that confirms none", "ses_gap_room_stream", bus.RelayGapRetention, retention, false},
		{"that gap, and a restart before the next frame", "ses_gap_room_stream_restart", bus.RelayGapRetention, retention, true},
		{"the edge's repository mark", "ses_gap_room_mark", bus.RelayGapRepositoryWithheld, repository, false},
		{"that mark, and a restart before the next frame", "ses_gap_room_mark_restart", bus.RelayGapRepositoryWithheld, repository, true},
		{"that mark beside the stream's gap, for a host that confirms it", "ses_gap_room_confirms", bus.RelayGapRepositoryWithheld, func(t *testing.T, rig *outcomeRig, sessionID string) string {
			registerPastItsStartAs(t, rig.relayRig, confirmingRegistration(t, sessionID, nil))
			return oweMark(t, rig, sessionID)
		}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newNoticeOutcomeRig(t, newNoticeAckWindow(t), nil)
			sessionID := row.sessionID
			agent := contracts.LegacyAgentSubject(sessionID)
			standIn := startSessionStandIn(t, rig.url, sessionID, nil)
			mark := row.owe(t, rig, sessionID)
			message, _ := storeWithRoom(t, rig.relayRig, agent, 0)
			rig.relays.setOwned(endlessTerm())
			whole := standIn.next(t, message)
			requireNoRoomForAGap(t, rig.relayRig, whole)
			if row.restarts {
				rig.awaitStarted(t, sessionID)
				rig.subscribe(t, consumerRegistration(sessionID, "epoch-2"))
				whole = standIn.next(t, message)
				requireNoRoomForAGap(t, rig.relayRig, whole)
			}
			standIn.reply(whole, bus.RelayReplyReceived)
			standIn.reply(whole, bus.RelayReplyDone)
			requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
			if owed := rig.relays.owedRepositoryGap(sessionID); owed != mark {
				t.Fatalf("after the frame that could not carry it the relay owes the repository mark %q, want %q", owed, mark)
			}

			next, _ := rig.storeEvent(t, agent)
			carries := standIn.next(t, next)
			if gap, reason := bus.RelayGapOf(carries.msg.Header); !gap || reason != row.reason || carries.msg.Header.Get(bus.RelayHeaderGapStreamSeq) != "" {
				t.Fatalf("the next frame's header is %v, want a gap of reason %q and no key", carries.msg.Header, row.reason.Name())
			}
			standIn.reply(carries, bus.RelayReplyReceived)
			standIn.reply(carries, bus.RelayReplyDone)
			last, lastSeq := rig.storeEvent(t, agent)
			later := standIn.next(t, last)
			requireFrameGap(t, later, false)
			standIn.reply(later, bus.RelayReplyReceived)
			standIn.reply(later, bus.RelayReplyDone)
			awaitAcked(t, rig.consumers, sessionID, lastSeq)
			awaitCounts(t, rig.met, outcomeCounts{doneOutcome: 3})
			requireCounts(t, rig.met, outcomeCounts{gapSeries: 1, refusedOutcome: 0, tooLargeRefusal: 0})
			if owed := rig.relays.owedRepositoryGap(sessionID); owed != "" {
				t.Fatalf("after the frame that carried it the relay still owes the repository mark %q", owed)
			}
		})
	}
}

// A pause probe leaves a repository mark that its frame has no room for to the next frame: the probe
// sends its message whole again, under the sending it names and with no gap. Control: as above, the
// probe's copy is the message's too_large notice.
func TestAProbeLeavesARepositoryMarkItsFrameHasNoRoomForToTheNextFrame(t *testing.T) {
	t.Parallel()
	rig := newNoticeOutcomeRig(t, newNoticeAckWindow(t), nil)
	const sessionID = "ses_gap_room_probe"
	agent := contracts.LegacyAgentSubject(sessionID)
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.relays.setOwned(endlessTerm())
	rig.awaitStarted(t, sessionID)
	message, _ := storeWithRoom(t, rig.relayRig, agent, sendingHeaderBytes)
	requireFrameGap(t, standIn.next(t, message), false)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, rig.fake)
	backoff := rig.fake.Now().Add(relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	oweRepositoryGap(rig.relays, sessionID)
	mark := rig.relays.owedRepositoryGap(sessionID)
	rig.fake.Set(backoff)
	probe := standIn.next(t, message)
	requireNoRoomForAGap(t, rig.relayRig, probe)
	if sending := probe.msg.Header.Get(relayHeaderSending); sending != "2" {
		t.Fatalf("UNKNOWN: the copy after the pause names sending %q, want the probe's, 2", sending)
	}
	standIn.reply(probe, bus.RelayReplyReceived)
	again := standIn.next(t, message)
	requireFrameGap(t, again, false)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
	if owed := rig.relays.owedRepositoryGap(sessionID); owed != mark {
		t.Fatalf("after the probe the relay owes the repository mark %q, want %q", owed, mark)
	}
	standIn.reply(again, bus.RelayReplyReceived)
	standIn.reply(again, bus.RelayReplyDone)
	next, nextSeq := rig.storeEvent(t, agent)
	carries := standIn.next(t, next)
	if gap, reason := bus.RelayGapOf(carries.msg.Header); !gap || reason != bus.RelayGapRepositoryWithheld {
		t.Fatalf("the next frame's header is %v, want the repository mark", carries.msg.Header)
	}
	standIn.reply(carries, bus.RelayReplyReceived)
	standIn.reply(carries, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, nextSeq)
	awaitCounts(t, rig.met, outcomeCounts{doneOutcome: 2})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1, refusedOutcome: 0, tooLargeRefusal: 0})
}

var sendingHeaderBytes = bus.MessageBytes(&natsgo.Msg{Header: natsgo.Header{relayHeaderSending: {"2"}}}) - bus.MessageBytes(&natsgo.Msg{Header: natsgo.Header{}})

func storeWithRoom(t *testing.T, rig *relayRig, subject string, room int) (contracts.Envelope, uint64) {
	t.Helper()
	streamID, next := nextStreamSeq(t, rig.harness.client)
	widest, _ := frameHeaderBounds(subject, next, streamID)
	return storeSized(t, rig, subject, int(rig.harness.client.Conn.MaxPayload()-widest)-room)
}

func requireNoRoomForAGap(t *testing.T, rig *relayRig, frame relayedFrame) {
	t.Helper()
	requireFrameGap(t, frame, false)
	plain := bus.MessageBytes(frame.msg)
	marked := natsgo.Header(maps.Clone(frame.msg.Header))
	bus.MarkRelayGap(marked, bus.RelayGapRetention)
	gap := bus.MessageBytes(&natsgo.Msg{Header: marked, Data: frame.msg.Data})
	if limit := int(rig.harness.client.Conn.MaxPayload()); plain > limit || gap <= limit {
		t.Fatalf("UNKNOWN: the frame takes %d bytes, and %d with the shortest gap mark, against a max payload of %d: want room for the first alone", plain, gap, limit)
	}
}

// A done to a notice a pause forgot settles the message through the notice's token kept beside the
// frame's (keepForgottenLocked), and counts the message's one refusal under too_large there: none
// before it, while the notice was out and answered received alone. It counts no receipt or
// completion, and the message no longer awaits a receipt.
//
// The session answers the notice and a later message, the held message, received, and a third
// message done, its receipt and its completion, which shows the relay read both receipts before
// it; the held message's receipt stays open. It leaves a fourth unanswered: the pause on that one
// keeps it as its probe and forgets the notice and the held message (rememberProbe), and its forget
// record names the message's stream sequence. The session then answers done to the notice and to
// the held message, on the same connection and in that order; the held message's done, a completion
// on a forgotten token that closes the one open receipt, shows the relay read the notice's done.
func TestALateDoneToAForgottenTooLargeNoticeCountsItsRefusal(t *testing.T) {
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
	received := rig.after(outcomeCounts{sentOutcome: 3, receivedOutcome: 2, doneOutcome: 1, openReceiptsMetric: 1, awaitingReceiptMetric: 1})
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

// A notice counts its message's too_large refusal at the relay's end only while a notice the relay
// sent is still unanswered and nothing settled the message; the end here is the session's move to
// another machine (not_ours), which also takes the message off the awaited count. The relay's nak
// delay, set past relayNakDelayMax, keeps the server's next copy 30 s off, so none comes before the
// end. A fence reads the answer before the counts: a later message's frame, which the stand-in
// answers done alone on the same connection after it (onReply runs one at a time).
//   - No answer: no refusal while the relay lasts, one at its end. Control: a refusal counted at
//     the notice's publish counts one before the end.
//   - A nak: one nak and no refusal, since the copy sent after it decides. Control: a nak that
//     leaves the notice pending counts its refusal at the end.
//   - A nak that reaches the relay before the notice's publish returns: the relay's logger holds
//     the relay at the notice's WARN line, which publishTooLargeNotice writes after the publish,
//     until the nak has counted (pausedLine); while the relay is held it sends no fence, so the nak's
//     own count shows the relay read it. No refusal at the end. Control: a notice recorded as
//     pending after its publish, which the nak no longer clears.
//   - A late nak to an earlier notice, forgotten when a registration of a new delivery epoch
//     restarted the relay, while the notice the restart sent is unanswered: one refusal at the end.
//     The relay sends no fence while that notice waits, so the nak's own count shows the relay read
//     it. Control: a nak that clears every notice of the message.
func TestANoticeCountsItsRefusalAtTheRelaysEndOnlyWhileItIsUnanswered(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		answer    string
		early     bool
		restarted bool
		refused   float64
	}{
		{"no answer", "", false, false, 1},
		{"a nak", bus.RelayReplyNak, false, false, 0},
		{"a nak before the notice's publish returns", bus.RelayReplyNak, true, false, 0},
		{"a late nak to an earlier notice with the later one unanswered", bus.RelayReplyNak, false, true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var paused *pausedLine
			rig := newTooLargeOutcomeRig(t, "ses_too_large_outcome_end_"+id.New(), func(counted *outcomeRig) {
				counted.relays.nakDelay = time.Hour
				if row.early {
					paused = newPausedLine(t, counted.harness.logs, "session relay sent a notice in place of a message too large to relay")
					counted.relays.logger = logging.NewWithWriter("test-machine", paused)
				}
			})
			met := rig.counted.met
			if row.early {
				testwait.Receive(t, "the relay held at its notice's WARN line", paused.reached)
			}
			notice := rig.notice(t)
			if row.restarted {
				rig.counted.subscribe(t, consumerRegistration(rig.sessionID, "epoch-2"))
				later := rig.notice(t)
				if later.msg.Reply == notice.msg.Reply {
					t.Fatalf("UNKNOWN: the notice after the restart came on the earlier notice's reply subject %s", notice.msg.Reply)
				}
				if live, kept := rig.counted.tokenHeld(notice); live || !kept {
					t.Fatalf("after the restart the earlier notice's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
				}
			}
			nak := 0.0
			if row.answer != "" {
				rig.standIn.reply(notice, row.answer)
				nak = 1
				if row.early || row.restarted {
					awaitCounts(t, met, outcomeCounts{nakOutcome: rig.warmedUp[nakOutcome] + nak})
				}
			}
			if row.early {
				paused.letGo()
			}
			if !row.restarted {
				fence, _ := rig.storeNext(t)
				rig.standIn.reply(fence, bus.RelayReplyDone)
				awaitCounts(t, met, outcomeCounts{doneOutcome: rig.warmedUp[doneOutcome] + 1})
			}
			requireCounts(t, met, rig.after(outcomeCounts{nakOutcome: nak}).of(refusedOutcome, tooLargeRefusal, nakOutcome))

			moveElsewhere(t, rig.counted, rig.sessionID)
			ended := rig.after(outcomeCounts{nakOutcome: nak, refusedOutcome: row.refused, tooLargeRefusal: row.refused})
			awaitCounts(t, met, ended.of(awaitingReceiptMetric))
			requireCounts(t, met, ended.of(refusedOutcome, tooLargeRefusal, nakOutcome, awaitingReceiptMetric))
		})
	}
}
