package main

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

// An edge relay socket of another release can mark its answer to a role message it withholds with
// one of the two headers a socket of this release sends (relaySocket.withhold): a done with
// Envoy-Relay-Withheld: true alone, or a done or a nak with Envoy-Relay-Answer: withheld and its
// reason alone. Each answer is the message's refusal and no delivery (relayAnswerOf): one refusal,
// under other for the bare mark, which names no reason, and otherwise under the answer's reason,
// or other for a reason outside the list; no receipt, completion or nak; and no role receipt to the
// message's sender (owesReceipt). A nak with Envoy-Relay-Withheld: true alone stays a nak: one nak
// and no refusal, since only a done carries that mark alone. A done settles the message: the
// consumer acknowledges it, and no receipt is open, but the message stays awaited while the relay
// holds its token, since an edge answer makes no token seen. After a nak the server delivers the
// message again, and the copy the relay sends shows that it read the nak.
func TestAWithheldAnswerMarkedByOneHeaderCountsARefusalAndSendsNoReceipt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, holder, reply, reason string
		marks                       map[string]string
	}{
		{"a done marked withheld alone", "ses_withheld_mark_bare", bus.RelayReplyDone, metrics.Other,
			map[string]string{relayHeaderWithheld: "true"}},
		{"a done marked by its answer alone", "ses_withheld_mark_done", bus.RelayReplyDone, withheldProjectNotHeld,
			map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldProjectNotHeld}},
		{"a done marked by its answer alone for a reason outside the list", "ses_withheld_mark_unlisted", bus.RelayReplyDone, metrics.Other,
			map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: "reason_of_another_release"}},
		{"a nak marked by its answer alone", "ses_withheld_mark_nak", bus.RelayReplyNak, withheldNotInProject,
			map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldNotInProject}},
		{"a nak marked withheld alone stays a nak", "ses_withheld_mark_bare_nak", bus.RelayReplyNak, "",
			map[string]string{relayHeaderWithheld: "true"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, key = "withheld-mark", "legion-outbox:33"
			rig := newOutcomeRig(t)
			rig.relays.nakDelay = 20 * time.Millisecond
			rig.relays.setOwned(true)
			session := startSessionStandIn(t, rig.url, row.holder, nil)
			rig.register(t, row.holder)
			rig.awaitStarted(t, row.holder)
			item, header, _ := owedFrame(role, receiptDaemon, row.holder, key, true)
			seq := storeOwed(t, rig.relayRig, row.holder, item, header)
			frame := session.receive(t, 1)[0]
			requireFrames(t, []relayedFrame{frame}, item)
			awaitCounts(t, rig.met, outcomeCounts{sentOutcome: 1, awaitingReceiptMetric: 1})

			answer := natsgo.NewMsg(frame.msg.Reply)
			answer.Data = []byte(row.reply)
			for name, value := range row.marks {
				answer.Header.Set(name, value)
			}
			if err := session.conn.PublishMsg(answer); err != nil {
				t.Fatalf("answer the frame %s: %v", row.reply, err)
			}
			want := outcomeCounts{
				refusedOutcome: 1, refusalSeries(row.reason): 1,
				receivedOutcome: 0, doneOutcome: 0, nakOutcome: 0, handoverReceiptsMetric: 0,
			}
			if row.reason == "" {
				want = outcomeCounts{
					refusedOutcome: 0, refusalSeries(metrics.Other): 0,
					receivedOutcome: 0, doneOutcome: 0, nakOutcome: 1, handoverReceiptsMetric: 0,
				}
			}
			if row.reply == bus.RelayReplyDone {
				awaitAcked(t, rig.consumers, row.holder, seq)
				want[openReceiptsMetric], want[awaitingReceiptMetric] = 0, 1
			} else {
				requireFrames(t, session.receive(t, 1), item)
			}
			requireCounts(t, rig.met, want)
			if sent := append(sentTo(t, rig.harness.client, receiptDaemon), reportsOn(t, rig.harness.client, receiptReports)...); len(sent) != 0 {
				t.Fatalf("the daemon received %+v, want no receipt for a message its session never received", sent)
			}
		})
	}
}

// A received marked Envoy-Relay-Withheld: true alone is the session's receipt like any other
// (relayAnswerOf): the bare mark settles nothing on a received, so the answer counts the message
// received, opens its receipt and ends its wait for one, and counts no refusal. The counts are read
// once the relay has read the answer (awaitAnswerRead), so a wrong count fails at once. Control:
// the bare mark read as a withheld answer on every reply counts a refusal under other and no
// receipt.
func TestAReceivedMarkedWithheldAloneCountsAsAReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_withheld_mark_received", "withheld-mark", "legion-outbox:33"
	rig := newOutcomeRig(t)
	rig.relays.setOwned(true)
	session := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	rig.awaitStarted(t, holder)
	item, header, _ := owedFrame(role, receiptDaemon, holder, key, true)
	storeOwed(t, rig.relayRig, holder, item, header)
	frame := session.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, item)
	awaitCounts(t, rig.met, outcomeCounts{sentOutcome: 1, awaitingReceiptMetric: 1})
	answer := natsgo.NewMsg(frame.msg.Reply)
	answer.Data = []byte(bus.RelayReplyReceived)
	answer.Header.Set(relayHeaderWithheld, "true")
	if err := session.conn.PublishMsg(answer); err != nil {
		t.Fatalf("answer the frame received: %v", err)
	}
	awaitAnswerRead(t, rig.relayRig, frame)
	requireCounts(t, rig.met, outcomeCounts{receivedOutcome: 1, openReceiptsMetric: 1, awaitingReceiptMetric: 0,
		refusedOutcome: 0, refusalSeries(metrics.Other): 0, doneOutcome: 0, nakOutcome: 0})
}
