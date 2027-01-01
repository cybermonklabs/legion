package main

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	natsgo "github.com/nats-io/nats.go"
)

// An edge relay socket of another release can mark its answer to a role message it withholds with
// one of the two headers a socket of this release sends (relaySocket.withhold): a done with
// Envoy-Relay-Withheld: true alone, or a done or a nak with Envoy-Relay-Answer: withheld and its
// reason alone. Each answer is the message's refusal and no delivery (relayAnswerOf): one refusal,
// under other for the bare mark, which names no reason, and otherwise under the answer's reason,
// or other for a reason outside the list; no receipt, completion or nak; and no role receipt to the
// message's sender. A nak with Envoy-Relay-Withheld: true alone gives the frame back and counts
// nothing. The copy after either nak counts as a redelivery. A done settles the message: the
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
		{"a nak marked withheld alone gives the frame back", "ses_withheld_mark_bare_nak", bus.RelayReplyNak, "",
			map[string]string{relayHeaderWithheld: "true"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const role, key = "withheld-mark", "legion-outbox:33"
			rig := newEdgeOutcomeRig(t)
			rig.relays.nakDelay = 20 * time.Millisecond
			rig.relays.setOwned(endlessTerm())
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
					receivedOutcome: 0, doneOutcome: 0, nakOutcome: 0, handoverReceiptsMetric: 0,
				}
			}
			if row.reply == bus.RelayReplyDone {
				awaitAcked(t, rig.consumers, row.holder, seq)
				want[openReceiptsMetric], want[awaitingReceiptMetric] = 0, 1
			} else {
				requireFrames(t, session.receive(t, 1), item)
				awaitCounts(t, rig.met, outcomeCounts{sentOutcome: 2, redeliveredOutcome: 1})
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
	rig := newEdgeOutcomeRig(t)
	rig.relays.setOwned(endlessTerm())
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

type withheldMark struct {
	name, reason string
	headers      map[string]string
}

type markedRig struct {
	*outcomeRig
	session   *sessionStandIn
	sessionID string
}

func TestAWithheldMarkCountsOnlyOnTheEdgesReplyFamily(t *testing.T) {
	t.Parallel()
	for _, mark := range []withheldMark{
		{"Envoy-Relay-Answer", withheldProjectNotHeld,
			map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldProjectNotHeld}},
		{"Envoy-Relay-Withheld", metrics.Other, map[string]string{relayHeaderWithheld: "true"}},
	} {
		for _, family := range []struct {
			name  string
			edge  bool
			drive func(*markedRig, *testing.T, withheldMark)
		}{
			{"a session on its own grant", false, (*markedRig).answerAsTheSession},
			{"an edge on its grant", true, (*markedRig).answerAsTheEdge},
		} {
			t.Run(mark.name+" from "+family.name, func(t *testing.T) {
				t.Parallel()
				user := newSessionUser(t, "ses_mark_authority_")
				rig, answers := newGrantedOutcomeRig(t, user, family.edge)
				rig.relays.nakDelay = 20 * time.Millisecond
				rig.relays.setOwned(endlessTerm())
				r := &markedRig{outcomeRig: rig, session: startSessionStandInOn(t, answers, user.id, nil), sessionID: user.id}
				rig.register(t, user.id)
				rig.awaitStarted(t, user.id)
				family.drive(r, t, mark)
			})
		}
	}
}

func (r *markedRig) answerAsTheSession(t *testing.T, mark withheldMark) {
	t.Helper()
	var frames []relayedFrame
	for _, received := range []map[string]string{nil, mark.headers} {
		for _, between := range []string{"", bus.RelayReplyProgress, bus.RelayReplyNak} {
			item, seq := storeAs(t, r.relayRig, r.sessionID, "mark-")
			frame := r.session.next(t, item)
			frames = append(frames, frame)
			r.session.replyMarked(t, frame, bus.RelayReplyReceived, received)
			if between != "" {
				r.session.replyMarked(t, frame, between, mark.headers)
			}
			if between == bus.RelayReplyNak {
				naked := frame
				frame = r.session.next(t, item)
				frames = append(frames, frame)
				if live, kept := r.tokenHeld(naked); live || kept {
					t.Errorf("the reply token of the copy the session naked is live %t and kept %t, want neither: the nak is the session's own", live, kept)
				}
			}
			r.session.replyMarked(t, frame, bus.RelayReplyDone, mark.headers)
			awaitAcked(t, r.consumers, r.sessionID, seq)
		}
	}
	requireCounts(t, r.met, outcomeCounts{
		sentOutcome: 8, redeliveredOutcome: 0, receivedOutcome: 6, nakOutcome: 2, doneOutcome: 6, refusedOutcome: 0, openReceiptsMetric: 0,
	})
	r.restartedView(t, r.session, r.sessionID, consumerRegistration(r.sessionID, "epoch-2"))
	r.awaitRelay(t, r.sessionID, "hold none of the messages its session completed", relayView.empty)
	for _, frame := range frames {
		if live, kept := r.tokenHeld(frame); live || kept {
			t.Errorf("the reply token of %s is live %t and kept %t after its message completed, want neither", frame.item.EventID, live, kept)
		}
	}
}

func (r *markedRig) answerAsTheEdge(t *testing.T, mark withheldMark) {
	t.Helper()
	item, seq := storeAs(t, r.relayRig, r.sessionID, "mark-")
	frame := r.session.next(t, item)
	r.session.replyMarked(t, frame, bus.RelayReplyDone, mark.headers)
	r.session.replyMarked(t, frame, bus.RelayReplyReceived, nil)
	awaitAcked(t, r.consumers, r.sessionID, seq)
	awaitCounts(t, r.met, outcomeCounts{receivedOutcome: 1, doneOutcome: 0, refusedOutcome: 1, refusalSeries(mark.reason): 1, openReceiptsMetric: 1})
	r.awaitRelay(t, r.sessionID, "keep the message whose client entry is open", func(view relayView) bool {
		return slices.Equal(view.kept, []uint64{seq})
	})
	if live, kept := r.tokenHeld(frame); live || !kept {
		t.Fatalf("the reply token is live %t and kept %t after the edge's withheld done, want it forgotten and kept for the client's own answer", live, kept)
	}
	r.session.replyMarked(t, frame, bus.RelayReplyDone, nil)
	r.awaitRelay(t, r.sessionID, "drop the message its client completed late", relayView.empty)
	requireCounts(t, r.met, outcomeCounts{receivedOutcome: 1, doneOutcome: 1, refusedOutcome: 1, openReceiptsMetric: 0})

	refused := 1.0
	for i, withheld := range []string{bus.RelayReplyDone, bus.RelayReplyNak} {
		item, seq := storeAs(t, r.relayRig, r.sessionID, "mark-")
		frame := r.session.next(t, item)
		var answers probeTerminalAnswers
		withHeldRelayFrame(t, r.relayRig, frame, func(held *relayFrame) { answers.SessionAcker, held.acker = held.acker, &answers })
		r.session.replyMarked(t, frame, bus.RelayReplyReceived, nil)
		r.session.replyMarked(t, frame, withheld, mark.headers)
		if withheld == bus.RelayReplyDone || mark.headers[relayHeaderAnswer] != "" {
			refused++
			awaitCounts(t, r.met, outcomeCounts{refusedOutcome: refused, openReceiptsMetric: 1})
			live, _ := r.tokenHeld(frame)
			if acks, naks := answers.acks.Load(), answers.naks.Load(); !live || acks+naks != 0 {
				t.Fatalf("after the edge's withheld %s to a copy the host had answered, the reply token is live %t and the consumer heard %d acks and %d naks, want it live and none", withheld, live, acks, naks)
			}
		}
		r.session.replyMarked(t, frame, bus.RelayReplyDone, nil)
		awaitAcked(t, r.consumers, r.sessionID, seq)
		r.awaitRelay(t, r.sessionID, "drop the message its client completed", relayView.empty)
		messages := float64(i + 2)
		requireCounts(t, r.met, outcomeCounts{sentOutcome: messages, receivedOutcome: messages, doneOutcome: messages,
			refusedOutcome: refused, nakOutcome: 0, redeliveredOutcome: 0, openReceiptsMetric: 0})
		if acks, naks := answers.acks.Load(), answers.naks.Load(); acks != 1 || naks != 0 {
			t.Fatalf("a withheld %s between the host's received and done sent the consumer %d acks and %d naks, want one ack, at the host's done", withheld, acks, naks)
		}
	}
}

func newGrantedOutcomeRig(t *testing.T, session *sessionUser, edge bool) (rig *outcomeRig, answers *natsgo.Conn) {
	t.Helper()
	edgeSeed, edgePublic := testnats.User(t)
	edgeUser, err := natsgrant.Edge("test-machine", []string{"PRIV"})
	if err != nil {
		t.Fatalf("the edge's grant: %v", err)
	}
	uri, listenerURI := startGrantServer(t, session.entry(),
		fmt.Sprintf("{ nkey: %q, permissions: %s }", edgePublic, grantPermissions(edgeUser)))
	client := relayRigClient(t, listenerURI)
	if !edge {
		return outcomeRigOver(newRelayRigUnownedOn(t, client, listenerURI, relayPauseFirst, relayPauseMax)), session.connect(t, uri)
	}
	if answers, err = testnats.ConnectSeed(t, uri, edgeSeed); err != nil {
		t.Fatalf("connect as the edge: %v", err)
	}
	t.Cleanup(answers.Close)
	return outcomeRigOver(newRelayRigUnownedOnAs(t, client, listenerURI, relayPauseFirst, relayPauseMax, testEdgeGrant(t, metrics.New()))), answers
}
