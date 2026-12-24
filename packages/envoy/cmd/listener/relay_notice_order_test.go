package main

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

type nearLimitMessage struct {
	item                      contracts.Envelope
	header                    natsgo.Header
	id                        string
	plain, marked, maxPayload int
}

func newNearLimitRoleMessage(t *testing.T, rig *relayRig, holder, role, key string) nearLimitMessage {
	t.Helper()
	ctx := testwait.Context(t)
	subject := contracts.LegacyAgentSubject(holder)
	streamID, err := rig.relays.cfg.client.StreamID(ctx)
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	info, err := rig.harness.client.JS().StreamInfo(bus.Stream, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	widest := time.Date(2026, time.January, 1, 0, 0, 0, 123456789, time.UTC)
	m := nearLimitMessage{
		plain:      bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, info.State.LastSeq+1000, streamID, 1, widest, false, bus.RelayGapRetention)}),
		marked:     bus.MessageBytes(&natsgo.Msg{Header: bus.RelayFrameHeader(subject, info.State.LastSeq+1000, streamID, 1, widest, true, bus.RelayGapRepositoryWithheld)}),
		maxPayload: int(rig.harness.client.Conn.MaxPayload()),
		id:         "envoy.receipt." + role + ".m",
		header:     natsgo.Header{},
	}
	m.header.Set(receiptsWire, "true")
	m.header.Set(receiptIDWire, m.id)
	m.header.Set(receiptKeyWire, key)
	m.header.Set(receiptRoleWire, role)
	m.item = listenerTestEnvelope(contracts.RoleTopicPrefix+role, "publish."+key)
	m.item.SourceSession = receiptDaemon
	m.item.Payload = `{"pad":""}`
	size := m.maxPayload - m.plain - 8
	m.item.Payload = `{"pad":"` + strings.Repeat("p", size-len(marshalListenerEnvelope(t, m.item))) + `"}`
	if got := len(marshalListenerEnvelope(t, m.item)); got != size {
		t.Fatalf("UNKNOWN: the envelope takes %d bytes, want %d", got, size)
	}
	return m
}

func (m nearLimitMessage) requireWholeFitsAndMarkedDoesNot(t *testing.T, whole relayedFrame) {
	t.Helper()
	requireFrames(t, []relayedFrame{whole}, m.item)
	if frame := bus.MessageBytes(whole.msg); frame > m.maxPayload || frame+m.marked-m.plain <= m.maxPayload {
		t.Fatalf("UNKNOWN: the whole frame takes %d bytes and a gap mark %d more, against a max payload of %d: the whole frame must fit and the marked one must not",
			frame, m.marked-m.plain, m.maxPayload)
	}
}

func requireNoticeOf(t *testing.T, frame relayedFrame, seq uint64) {
	t.Helper()
	var payload relayTooLargePayload
	if err := json.Unmarshal([]byte(frame.item.Payload), &payload); err != nil || frame.item.Source != "envoy" || payload.Reason != relayTooLargeReason || payload.StreamSeq != seq {
		t.Fatalf("the frame went out as %.300s from %s, want envoy's notice of the message at %d", frame.item.Payload, frame.item.Source, seq)
	}
}

func oweRepositoryGap(relays *sessionRelays, sessionID string) {
	relays.repositoryGapsMu.Lock()
	defer relays.repositoryGapsMu.Unlock()
	if relays.repositoryGaps == nil {
		relays.repositoryGaps = map[string]string{}
	}
	relays.repositoryGaps[sessionID] = "mark-" + id.New()
}

func resendUnderFrame(t *testing.T, rig *relayRig, session *sessionStandIn, under relayedFrame, seq uint64, gap bool) relayedFrame {
	t.Helper()
	ctx := testwait.Context(t)
	rest, _ := strings.CutPrefix(under.msg.Reply, rig.relays.replyPrefix)
	_, token, _ := strings.Cut(rest, ".")
	rig.relays.framesMu.Lock()
	if frameToken, notice := rig.relays.noticeFrames[token]; notice {
		token = frameToken
	}
	held := rig.relays.frames[token]
	var run *relayRun
	var streamID, reply string
	if held != nil {
		run, streamID, reply = held.run, held.streamID, held.reply
	}
	rig.relays.framesMu.Unlock()
	if held == nil {
		t.Fatalf("the relay holds no frame under the reply %s", under.msg.Reply)
	}
	stored, err := rig.harness.client.JS().GetMsg(bus.Stream, seq, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stored message at %d: %v", seq, err)
	}
	msg := bus.SessionMessage{Subject: stored.Subject, Header: stored.Header, Data: stored.Data, StreamSeq: stored.Sequence, StoredAt: stored.Time, Delivered: 1}
	reason := bus.RelayGapRetention
	if gap {
		reason = bus.RelayGapRepositoryWithheld
	}
	if _, err := rig.relays.sendFrame(ctx, run, msg, &relayFrame{streamID: streamID, gap: gap, gapReason: reason, reply: reply}); err != nil {
		t.Fatalf("send the message again under the frame's token, gap mark %t: %v", gap, err)
	}
	return session.receive(t, 1)[0]
}

type noticeOrderRig struct {
	*outcomeRig
	session  *sessionStandIn
	message  nearLimitMessage
	receipts *atomic.Int32
}

func newNoticeOrderRig(t *testing.T, holder, role, key string) noticeOrderRig {
	t.Helper()
	base, _ := newRelayRigUnownedOnFakeClock(t)
	receipts := &atomic.Int32{}
	base.relays.cfg.publishDeadLetter = countingPublish(receipts, 0)(base.relays.cfg.publishDeadLetter)
	rig := outcomeRigOver(base)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	rig.awaitStarted(t, holder)
	return noticeOrderRig{outcomeRig: rig, session: session, message: newNearLimitRoleMessage(t, rig.relayRig, holder, role, key), receipts: receipts}
}

func (r noticeOrderRig) requireNoReceipt(t *testing.T) {
	t.Helper()
	if n := r.receipts.Load(); n != 0 {
		t.Fatalf("the relay published %d role receipts, want none: the session's host was handed the notice, not the message", n)
	}
	if sent := reportsOn(t, r.harness.client, receiptReports); len(sent) != 0 {
		t.Fatalf("the daemon received %+v, want no receipt", sent)
	}
}

// The client hands its host the first copy of a message that reaches it and answers done to each
// copy in arrival order (packages/envoy-client/src/consumer-delivery.ts: one entry per stream
// sequence, done sent to each reply subject in arrival order), so the first done decides. Here the
// whole copy reaches the session first, through the relay's own paths: a near-limit message goes
// out whole and is left unanswered, so the relay pauses on it, and its pause probe sends it again
// under a repository gap mark it now owes, which leaves the frame no room, so the probe's copy goes
// out as its notice. The whole copy's received ends the pause and restarts the relay at the ack
// floor, which forgets the whole copy's frame and sends the message again whole. The session
// answers received to each copy and then done to each in the order they reached it: the whole
// copy's done comes first and decides. One receipt, one completion, no refusal, no open receipt,
// and the owed role receipt, which the completion through the forgotten token leaves to the
// restart's live frame. A later message's frame, answered on the same connection after every done,
// fences the counts (requireSettledBeforeFence) and adds one receipt and one completion. Control: a
// refusal counted at the notice's publish counts one.
func TestAWholeCopyThatReachedTheSessionBeforeItsProbesNoticeDecidesAtItsDone(t *testing.T) {
	t.Parallel()
	holder, role, key := "ses_notice_order_whole_first", "nwf", "k"
	r := newNoticeOrderRig(t, holder, role, key)
	seq := storeOwed(t, r.relayRig, holder, r.message.item, r.message.header)
	whole := r.session.receive(t, 1)[0]
	r.message.requireWholeFitsAndMarkedDoesNot(t, whole)
	awaitSessionConsumerStored(t, r.harness.client.Conn, holder)
	expireReceiptWait(t, r.fake)
	backoff := r.fake.Now().Add(relayPauseFirst)
	r.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	oweRepositoryGap(r.relays, holder)
	r.fake.Set(backoff)
	notice := r.session.receive(t, 1)[0]
	requireNoticeOf(t, notice, seq)
	r.session.reply(whole, bus.RelayReplyReceived)
	again := r.session.receive(t, 1)[0]
	r.message.requireWholeFitsAndMarkedDoesNot(t, again)
	if live, kept := r.tokenHeld(whole); live || !kept {
		t.Fatalf("UNKNOWN: after the restart the whole copy's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	arrived := []relayedFrame{whole, notice, again}
	for _, sent := range arrived[1:] {
		r.session.reply(sent, bus.RelayReplyReceived)
	}
	for _, sent := range arrived {
		r.session.reply(sent, bus.RelayReplyDone)
	}
	r.requireSettledBeforeFence(t, r.session, holder, seq)
	requireCounts(t, r.met, outcomeCounts{receivedOutcome: 2, handoverReceiptsMetric: 0, doneOutcome: 2, refusedOutcome: 0, tooLargeRefusal: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0})
	requireReceipt(t, r.relayRig, r.message.item, r.message.id, key, holder, role)
}

// A message whose first copy is its notice (its frame carries a gap mark it has no room for) and
// whose next copy goes out whole on a later run, after a registration of a new delivery epoch
// restarted the relay at the ack floor and its pass forgot the notice's frame. The whole copy is
// framed before the session answers the notice, so whether it is a new delivery depends on when
// its first answer reaches the relay: the client hands its host a copy that arrives after it
// settled the notice's entry as a new delivery, since the notice carries nothing it matches to
// the message, and adds one that arrives before to the notice's entry. Every receipt here counts
// after a hand-over, since the restart's recreation of the consumer raised the relay's boundary
// past the message, and the notice's refusal counts once.
//   - Received before the notice's done, so the notice's done decides: one receipt, no
//     completion, no role receipt, though the whole copy's frame is live when its done comes.
//     Controls: a role receipt owed whatever settled the message sends one; a whole copy's receipt
//     deciding the notice's done, the rule before the ruling, counts a completion and no refusal.
//   - Received after it: one receipt, one completion, the owed role receipt. Controls: a copy's
//     first answer after the settlement counts nothing (no reopening of the message's record); a
//     reopened message's role receipt dropped, with its counts kept, sends none.
//   - Answered done alone after it, as the client answers a copy it settles without handing it to
//     its host (an identity its ledger already wrote, an unfollowed subject, or a failure it
//     reports): the done counts the receipt and the completion and sends the role receipt. Same
//     controls.
func TestAWholeCopyFramedBeforeItsNoticeSettledIsANewDeliveryOnlyIfItsFirstAnswerComesAfter(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder string
		after        bool
		answers      []string
	}{
		{"received before the notice's done", "ses_notice_later_whole", false, []string{bus.RelayReplyReceived, bus.RelayReplyDone}},
		{"received after the notice's done", "ses_notice_then_whole_received", true, []string{bus.RelayReplyReceived, bus.RelayReplyDone}},
		{"answered done alone after the notice's done", "ses_notice_then_whole_done", true, []string{bus.RelayReplyDone}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, key = "nlw", "k"
			r := newNoticeOrderRig(t, row.holder, role, key)
			seq, notice, whole := r.noticeThenWholeAfterARestart(t, row.holder)
			if row.after {
				r.session.reply(notice, bus.RelayReplyReceived)
				r.session.reply(notice, bus.RelayReplyDone)
				for _, answer := range row.answers {
					r.session.reply(whole, answer)
				}
			} else {
				for _, sent := range []relayedFrame{notice, whole} {
					r.session.reply(sent, bus.RelayReplyReceived)
				}
				for _, sent := range []relayedFrame{notice, whole} {
					r.session.reply(sent, bus.RelayReplyDone)
				}
			}
			r.requireSettledBeforeFence(t, r.session, row.holder, seq)
			want := outcomeCounts{receivedOutcome: 1, handoverReceiptsMetric: 1, doneOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0}
			if row.after {
				want[doneOutcome] = 2
			}
			requireCounts(t, r.met, want)
			if row.after {
				requireReceipt(t, r.relayRig, r.message.item, r.message.id, key, row.holder, role)
			} else {
				r.requireNoReceipt(t)
			}
		})
	}
}

func (r noticeOrderRig) noticeThenWholeAfterARestart(t *testing.T, holder string) (uint64, relayedFrame, relayedFrame) {
	t.Helper()
	oweRepositoryGap(r.relays, holder)
	seq := storeOwed(t, r.relayRig, holder, r.message.item, r.message.header)
	notice := r.session.receive(t, 1)[0]
	requireNoticeOf(t, notice, seq)
	r.subscribe(t, consumerRegistration(holder, "epoch-2"))
	whole := requireEventuallyDelivered(t, r.session, r.message.item, listenerWaitBound(t))
	r.message.requireWholeFitsAndMarkedDoesNot(t, whole)
	if live, kept := r.tokenHeld(notice); live || !kept {
		t.Fatalf("after the restart the notice's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	return seq, notice, whole
}

// A message its notice's done settled, and then sent again whole by a restart at the ack floor,
// which an earlier message the session leaves unanswered holds below it. The copy is framed after
// the settlement, and the client, which deleted the notice's entry at that done and finds nothing
// in the notice to match the message by, hands it to its host as a new delivery: its first answer
// counts the receipt the relay has not counted for the message, after a hand-over since the
// restart's recreation of the consumer raised the relay's boundary past the message, its done the
// completion and the owed role receipt, and the notice's refusal stays counted once. The earlier
// message's copy after the restart counts its own receipt after a hand-over and its completion.
//   - The notice was the message's first copy: the copy after the restart counts the receipt.
//     Controls: a copy framed after its notice settled the message counts nothing (the message's
//     record not kept at the notice's done); a reopened message's role receipt dropped, with its
//     counts kept, sends none.
//   - Its first copy went out whole and the notice under the same frame, and the session answered
//     the whole copy received, the notice done and the whole copy done: the whole copy's received
//     counted the receipt, so the copy after the restart counts none. Control: a record reopened
//     for a new delivery forgets the receipt it counted, which counts a second.
//   - The copy after the restart is answered done alone, as the client answers a copy it settles
//     without handing it to its host: its done counts the receipt and the completion. Controls: as
//     in the first row.
func TestACopySentAfterItsNoticeSettledTheMessageIsANewDelivery(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder string
		wholeFirst   bool
		answers      []string
	}{
		{"the notice was the first copy", "ses_notice_then_restart", false, []string{bus.RelayReplyReceived, bus.RelayReplyDone}},
		{"a whole copy was received before the notice settled it", "ses_whole_notice_then_restart", true, []string{bus.RelayReplyReceived, bus.RelayReplyDone}},
		{"the copy after the restart is answered done alone", "ses_notice_then_restart_done", false, []string{bus.RelayReplyDone}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, key = "ntr", "k"
			r := newNoticeOrderRig(t, row.holder, role, key)
			earlier, _ := r.storeEvent(t, contracts.LegacyAgentSubject(row.holder))
			requireFrames(t, r.session.receive(t, 1), earlier)
			if !row.wholeFirst {
				oweRepositoryGap(r.relays, row.holder)
			}
			seq := storeOwed(t, r.relayRig, row.holder, r.message.item, r.message.header)
			first := r.session.receive(t, 1)[0]
			if row.wholeFirst {
				r.message.requireWholeFitsAndMarkedDoesNot(t, first)
				notice := resendUnderFrame(t, r.relayRig, r.session, first, seq, true)
				requireNoticeOf(t, notice, seq)
				r.session.reply(first, bus.RelayReplyReceived)
				r.session.reply(notice, bus.RelayReplyDone)
				r.session.reply(first, bus.RelayReplyDone)
			} else {
				requireNoticeOf(t, first, seq)
				r.session.reply(first, bus.RelayReplyReceived)
				r.session.reply(first, bus.RelayReplyDone)
			}
			awaitAckState(t, r.consumers, row.holder, 1, 0)
			r.subscribe(t, consumerRegistration(row.holder, "epoch-2"))
			again := requireEventuallyDelivered(t, r.session, earlier, listenerWaitBound(t))
			whole := requireEventuallyDelivered(t, r.session, r.message.item, listenerWaitBound(t))
			r.message.requireWholeFitsAndMarkedDoesNot(t, whole)
			r.session.reply(again, bus.RelayReplyReceived)
			r.session.reply(again, bus.RelayReplyDone)
			for _, answer := range row.answers {
				r.session.reply(whole, answer)
			}
			r.requireSettledBeforeFence(t, r.session, row.holder, seq)
			want := outcomeCounts{receivedOutcome: 1, handoverReceiptsMetric: 2, doneOutcome: 3, refusedOutcome: 1, tooLargeRefusal: 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0}
			if row.wholeFirst {
				want[receivedOutcome], want[handoverReceiptsMetric] = 2, 1
			}
			requireCounts(t, r.met, want)
			requireReceipt(t, r.relayRig, r.message.item, r.message.id, key, row.holder, role)
		})
	}
}

// A whole copy goes out, a registration of a new delivery epoch restarts the relay at the ack
// floor and its pass forgets the copy's frame, and the next copy, under a repository gap mark it
// has no room for, goes out as its notice. The whole copy reached the session first, so the client
// answers done to it first, through its forgotten token, and then to the notice. The whole copy's
// done settles the message: one receipt, after a hand-over since the restart raised the relay's
// boundary past the message, one completion and no refusal; the done acknowledges nothing, so the
// notice's live frame acknowledges the message and sends the role receipt the completion owes.
// Control: only a whole copy's own frame sends a role receipt (a notice's frame owes none).
func TestAWholeCopysDoneThroughAForgottenTokenOwesItsRoleReceiptToTheNoticesFrame(t *testing.T) {
	t.Parallel()
	holder, role, key := "ses_whole_forgotten_then_notice", "wfn", "k"
	r := newNoticeOrderRig(t, holder, role, key)
	seq := storeOwed(t, r.relayRig, holder, r.message.item, r.message.header)
	whole := r.session.receive(t, 1)[0]
	r.message.requireWholeFitsAndMarkedDoesNot(t, whole)
	oweRepositoryGap(r.relays, holder)
	r.subscribe(t, consumerRegistration(holder, "epoch-2"))
	notice := requireEventuallyDelivered(t, r.session, noticeEventOf(t, r.relayRig, seq), listenerWaitBound(t))
	if live, kept := r.tokenHeld(whole); live || !kept {
		t.Fatalf("after the restart the whole copy's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	for _, sent := range []relayedFrame{whole, notice} {
		r.session.reply(sent, bus.RelayReplyReceived)
	}
	for _, sent := range []relayedFrame{whole, notice} {
		r.session.reply(sent, bus.RelayReplyDone)
	}
	r.requireSettledBeforeFence(t, r.session, holder, seq)
	want := outcomeCounts{receivedOutcome: 1, handoverReceiptsMetric: 1, doneOutcome: 2, refusedOutcome: 0, tooLargeRefusal: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0}
	requireCounts(t, r.met, want)
	requireReceipt(t, r.relayRig, r.message.item, r.message.id, key, holder, role)
}

// A whole copy framed before its notice's done and received after it is a new delivery, and its
// message stays owed until the copy's done: a removal of the message from the stream before that
// done counts one stream_removed expiry, as for any message a relay sent and the session has not
// completed. The presence observer's read of a message that is gone settles it
// (presenceRemoved). Control: a record reopened for a new delivery counts no send, so the
// observer skips it and counts none.
func TestANewDeliveryAfterANoticesDoneIsOwedUntilItsDone(t *testing.T) {
	t.Parallel()
	holder, role, key := "ses_notice_then_whole_removed", "ntm", "k"
	r := newNoticeOrderRig(t, holder, role, key)
	seq, notice, whole := r.noticeThenWholeAfterARestart(t, holder)
	r.session.reply(notice, bus.RelayReplyReceived)
	r.session.reply(notice, bus.RelayReplyDone)
	r.session.reply(whole, bus.RelayReplyReceived)
	awaitCounts(t, r.met, outcomeCounts{handoverReceiptsMetric: 1, openReceiptsMetric: 1})
	streamID, err := r.relays.cfg.client.StreamID(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity: %v", err)
	}
	if err := r.harness.client.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the message at %d: %v", seq, err)
	}
	r.relays.presenceRemoved(streamID, []uint64{seq})
	requireCounts(t, r.met, outcomeCounts{expirySeries(expiryStreamRemoved): 1, refusedOutcome: 1, tooLargeRefusal: 1, doneOutcome: 0})
}

// A message its notice's done settled, whose whole copy, framed before that done and received
// after it, makes it a new delivery, goes out again as its notice: the row forces the second notice
// under the whole copy's frame with a repository gap mark it has no room for (resendUnderFrame), so
// it holds the record's rule rather than a relay path. The relay itself sends such a message again
// on no path: the notice's done acknowledged it, a received copy awaits no receipt and so meets no
// pause probe, and a restart held below it by an earlier unanswered message sends that earlier
// message first, which takes the owed mark, and then this one whole. The message's one record
// keeps the refusal the first notice's done counted, so the second notice counts none, and the
// refusal stays one under too_large. The whole copy's received counts its receipt after a
// hand-over, as in the rows above, and a fence reads it (requireSettledBeforeFence, whose frame
// counts its own receipt and completion); nothing counts a completion of the message or sends a
// role receipt.
//   - The session answers the second notice done, which settles the message again and closes the
//     whole copy's open receipt.
//   - The second notice is unanswered when the relay ends at the session's move to another
//     machine (not_ours), which closes the open receipt.
//
// Control: a message reopened for a new delivery forgets the refusal it counted, which counts a
// second in each row.
func TestAReopenedMessageSentAgainAsItsNoticeCountsNoSecondRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder string
		answered     bool
	}{
		{"the second notice answered done", "ses_reopened_notice_done", true},
		{"the second notice unanswered at the relay's end", "ses_reopened_notice_end", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, key = "rnn", "k"
			r := newNoticeOrderRig(t, row.holder, role, key)
			seq, notice, whole := r.noticeThenWholeAfterARestart(t, row.holder)
			r.session.reply(notice, bus.RelayReplyReceived)
			r.session.reply(notice, bus.RelayReplyDone)
			r.session.reply(whole, bus.RelayReplyReceived)
			fence, _ := r.storeEvent(t, contracts.LegacyAgentSubject(row.holder))
			fenced := r.session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{fenced}, fence)
			r.session.reply(fenced, bus.RelayReplyDone)
			awaitCounts(t, r.met, outcomeCounts{doneOutcome: 1})
			again := resendUnderFrame(t, r.relayRig, r.session, whole, seq, true)
			requireNoticeOf(t, again, seq)
			want := outcomeCounts{receivedOutcome: 1, handoverReceiptsMetric: 1, doneOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1, openReceiptsMetric: 0, awaitingReceiptMetric: 0}
			if row.answered {
				r.session.reply(again, bus.RelayReplyDone)
				r.requireSettledBeforeFence(t, r.session, row.holder, seq)
				want[receivedOutcome], want[doneOutcome] = 2, 2
			} else {
				moveElsewhere(t, r.outcomeRig, row.holder)
				awaitCounts(t, r.met, want.of(openReceiptsMetric))
			}
			requireCounts(t, r.met, want)
			r.requireNoReceipt(t)
		})
	}
}

// A near-limit message goes out whole and is left unanswered, so the relay pauses on it; its pause
// probe sends it again under a repository gap mark it now owes, which leaves the frame no room, so
// the probe's copy goes out as its notice. A registration of a new delivery epoch restarts the
// relay at the ack floor, its pass forgetting the probe's frame, and the message goes out again
// whole. The session answers the notice nak through its forgotten token, and then received and
// done to the whole copy. One nak, one completion, its receipt counted after a hand-over as in
// the row above, and no refusal: a nak'd notice counts none, and the copy sent after it decides.
// Control: a refusal counted at the notice's publish counts one.
func TestAProbeNoticeOfANearLimitFrameThenAWholeCopyCountsOneCompletionAndNoRefusal(t *testing.T) {
	t.Parallel()
	holder, role, key := "ses_notice_probe_whole", "npw", "k"
	r := newNoticeOrderRig(t, holder, role, key)
	seq := storeOwed(t, r.relayRig, holder, r.message.item, r.message.header)
	first := r.session.receive(t, 1)[0]
	r.message.requireWholeFitsAndMarkedDoesNot(t, first)
	awaitSessionConsumerStored(t, r.harness.client.Conn, holder)
	expireReceiptWait(t, r.fake)
	backoff := r.fake.Now().Add(relayPauseFirst)
	r.fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	oweRepositoryGap(r.relays, holder)
	r.fake.Set(backoff)
	notice := r.session.receive(t, 1)[0]
	requireNoticeOf(t, notice, seq)
	r.subscribe(t, consumerRegistration(holder, "epoch-2"))
	whole := requireEventuallyDelivered(t, r.session, r.message.item, listenerWaitBound(t))
	requireFrameGap(t, whole, false)
	r.session.reply(notice, bus.RelayReplyNak)
	r.session.reply(whole, bus.RelayReplyReceived)
	r.session.reply(whole, bus.RelayReplyDone)
	r.requireSettledBeforeFence(t, r.session, holder, seq)
	want := outcomeCounts{receivedOutcome: 1, handoverReceiptsMetric: 1, doneOutcome: 2, nakOutcome: 1, refusedOutcome: 0, tooLargeRefusal: 0, openReceiptsMetric: 0, awaitingReceiptMetric: 0}
	requireCounts(t, r.met, want)
	requireReceipt(t, r.relayRig, r.message.item, r.message.id, key, holder, role)
}
