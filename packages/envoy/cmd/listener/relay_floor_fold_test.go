package main

import (
	"slices"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testwait"
)

var foldedSeries = []string{
	sentOutcome, receivedOutcome, doneOutcome, nakOutcome, redeliveredOutcome, refusedOutcome,
	tooLargeRefusal, refusalSeries(withheldProjectNotHeld), refusalSeries(copyrules.ForgedTopic),
	handoverReceiptsMetric, openReceiptsMetric, openReceiptsTotalMetric, awaitingReceiptMetric,
}

func (r *outcomeRig) foldCounts(t *testing.T) outcomeCounts {
	t.Helper()
	counts := outcomeCounts{}
	for _, series := range foldedSeries {
		counts[series] = seriesValue(t, r.met, series)
	}
	return counts
}

func (want outcomeCounts) plus(delta outcomeCounts) outcomeCounts {
	sum := outcomeCounts{}
	for series, n := range want {
		sum[series] = n + delta[series]
	}
	return sum
}

func (r *outcomeRig) requireFloorPast(t *testing.T, sessionID string, seq uint64) {
	t.Helper()
	r.relays.framesMu.Lock()
	defer r.relays.framesMu.Unlock()
	for record := range r.relays.records {
		if record.sessionID == sessionID && !record.ending {
			if record.floor < seq {
				t.Fatalf("UNKNOWN: the relay of %s learned the floor %d, want one at or past message %d", sessionID, record.floor, seq)
			}
			if record.identities[relayIdentityKey{streamID: record.floorStream, seq: seq}] != nil {
				t.Fatalf("UNKNOWN: the relay of %s still holds message %d behind its floor %d", sessionID, seq, record.floor)
			}
			return
		}
	}
	t.Fatalf("UNKNOWN: %s has no relay", sessionID)
}

func (r *outcomeRig) loseSessionConsumer(t *testing.T, sessionID string) {
	t.Helper()
	if err := r.harness.client.JS().DeleteConsumer(bus.Stream, fixedConsumerName(t, sessionID), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("delete the consumer of %s: %v", sessionID, err)
	}
}

func answersWith(replies ...string) func(*testing.T, *sessionStandIn, relayedFrame) {
	return func(_ *testing.T, standIn *sessionStandIn, frame relayedFrame) {
		for _, reply := range replies {
			standIn.reply(frame, reply)
		}
	}
}

func answersAsAnEdge(t *testing.T, standIn *sessionStandIn, frame relayedFrame) {
	t.Helper()
	standIn.replyMarked(t, frame, bus.RelayReplyDone, map[string]string{relayHeaderAnswer: relayAnswerWithheld, relayHeaderAnswerReason: withheldProjectNotHeld})
}

func storeForgedTopic(t *testing.T, rig *relayRig, sessionID string) uint64 {
	t.Helper()
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+"INFRA.reviewer", "fold-forged-"+id.New())
	ack, err := rig.harness.client.JS().Publish(contracts.AgentSubject("INFRA", sessionID), marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message whose topic its subject does not carry: %v", err)
	}
	return ack.Sequence
}

func TestACopyBelowTheLearnedFloorCountsNothingAgain(t *testing.T) {
	t.Parallel()
	plain := func(t *testing.T, rig *relayRig, sessionID string) uint64 {
		t.Helper()
		_, seq := storeAs(t, rig, sessionID, "fold-")
		return seq
	}
	starts := []struct {
		name         string
		registration func(t *testing.T, rig *outcomeRig, sessionID string, seq uint64) string
	}{
		{"no resume point", func(_ *testing.T, _ *outcomeRig, sessionID string, _ uint64) string {
			return consumerRegistration(sessionID, "epoch-3")
		}},
		{"a record that lowers the resume point", func(t *testing.T, rig *outcomeRig, sessionID string, seq uint64) string {
			t.Helper()
			record := mustJSON(t, bus.SessionResumeRecord{Floor: seq - 1, StreamID: rig.streamID(t)})
			if _, err := rig.harness.client.JS().Publish(bus.SessionResumeSubject(sessionID), record); err != nil {
				t.Fatalf("store the resume record of %s: %v", sessionID, err)
			}
			return consumerResumeRegistration(sessionID, "epoch-3", rig.streamID(t), seq)
		}},
		{"a resume point below the floor", func(t *testing.T, rig *outcomeRig, sessionID string, seq uint64) string {
			t.Helper()
			return consumerResumeRegistration(sessionID, "epoch-3", rig.streamID(t), seq-1)
		}},
	}
	for _, row := range []struct {
		name   string
		edge   bool
		store  func(t *testing.T, rig *relayRig, sessionID string) uint64
		answer func(t *testing.T, standIn *sessionStandIn, frame relayedFrame)
		first  outcomeCounts
	}{
		{"answered received and done", false, plain, answersWith(bus.RelayReplyReceived, bus.RelayReplyDone),
			outcomeCounts{sentOutcome: 1, receivedOutcome: 1, doneOutcome: 1}},
		{"answered done alone", false, plain, answersWith(bus.RelayReplyDone),
			outcomeCounts{sentOutcome: 1, receivedOutcome: 1, doneOutcome: 1}},
		{"refused by an edge", true, plain, answersAsAnEdge,
			outcomeCounts{sentOutcome: 1, refusedOutcome: 1, refusalSeries(withheldProjectNotHeld): 1, awaitingReceiptMetric: 1}},
		{"too large, and its notice answered done", false, func(t *testing.T, rig *relayRig, sessionID string) uint64 {
			t.Helper()
			_, seq := storeSized(t, rig, contracts.LegacyAgentSubject(sessionID), int(rig.harness.client.Conn.MaxPayload()))
			return seq
		}, answersWith(bus.RelayReplyDone), outcomeCounts{sentOutcome: 1, refusedOutcome: 1, tooLargeRefusal: 1}},
		{"refused by the relay before any frame", false, storeForgedTopic, nil,
			outcomeCounts{refusedOutcome: 1, refusalSeries(copyrules.ForgedTopic): 1}},
	} {
		for _, start := range starts {
			t.Run(row.name+"/"+start.name, func(t *testing.T) {
				t.Parallel()
				newRig := newOutcomeRigPlain
				if row.edge {
					newRig = newEdgeOutcomeRig
				}
				rig := newRig(t)
				rig.relays.setOwned(true)
				const sessionID = "ses_outcome_folded"
				standIn := startSessionStandIn(t, rig.url, sessionID, nil)
				rig.register(t, sessionID)
				relay := rig.awaitStarted(t, sessionID).id
				seq := row.store(t, rig.relayRig, sessionID)
				takes := func(what string) {
					t.Helper()
					if row.answer == nil {
						return
					}
					frame := standIn.receive(t, 1)[0]
					if frame.seq != seq {
						t.Fatalf("UNKNOWN: %s brought message %d, want %d", what, frame.seq, seq)
					}
					row.answer(t, standIn, frame)
				}
				zero := outcomeCounts{}
				for _, series := range foldedSeries {
					zero[series] = 0
				}
				takes("the first start")
				awaitCounts(t, rig.met, zero.plus(row.first))
				awaitAcked(t, rig.consumers, sessionID, seq)
				rig.restartedView(t, standIn, sessionID, consumerRegistration(sessionID, "epoch-2"))
				rig.requireFloorPast(t, sessionID, seq)
				before := rig.foldCounts(t)

				rig.loseSessionConsumer(t, sessionID)
				rig.subscribe(t, start.registration(t, rig, sessionID, seq))
				takes("the lowered start")
				passed := standIn.receive(t, 1)[0]
				if passed.seq <= seq {
					t.Fatalf("UNKNOWN: after message %d the lowered start brought %d, want the one that the relay passed before it", seq, passed.seq)
				}
				standIn.reply(passed, bus.RelayReplyDone)
				relayPassedTo(t, rig.relayRig, standIn, sessionID)
				if view, _ := rig.relayOf(sessionID); view.id != relay {
					t.Fatalf("UNKNOWN: the lowered start belongs to relay %s, want still %s", view.id, relay)
				}
				again := outcomeCounts{sentOutcome: 3, receivedOutcome: 1, doneOutcome: 1, redeliveredOutcome: 2}
				if row.answer == nil {
					again[sentOutcome], again[redeliveredOutcome] = 2, 1
				}
				want := before.plus(again)
				awaitCounts(t, rig.met, want.of(sentOutcome, doneOutcome))
				requireCounts(t, rig.met, want)
			})
		}
	}
}

func newOutcomeRigPlain(t *testing.T) *outcomeRig {
	t.Helper()
	return newOutcomeRig(t)
}

func TestACopyBelowTheLearnedFloorCountsNothingAgainPastTheKeptBound(t *testing.T) {
	t.Parallel()
	created := presenceStart.Add(-time.Hour)
	rig := newFloorRig(created)
	var seqs []uint64
	for seq := uint64(1); len(seqs) <= relayDoneRangesBound; seq += 2 {
		seqs = append(seqs, seq)
	}
	last, count := seqs[len(seqs)-1], float64(len(seqs))
	rig.complete(floorStream, seqs...)
	rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created, AckFloor: last, LastSeq: last})
	rig.requireDone(t, "after the start past each message", floorStream)
	rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created.Add(time.Hour), LastSeq: last})
	rig.complete(floorStream, seqs...)
	requireCounts(t, rig.met, outcomeCounts{sentOutcome: 2 * count, receivedOutcome: count, doneOutcome: count, redeliveredOutcome: count, handoverReceiptsMetric: 0})
}

func TestARoleMessageRefusedBelowTheLearnedFloorStillSendsItsReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, key = "ses_outcome_folded_role", "folded-receipt", "legion-outbox:34"
	rig := newEdgeOutcomeRig(t)
	rig.relays.setOwned(true)
	standIn := startSessionStandIn(t, rig.url, holder, nil)
	rig.register(t, holder)
	rig.awaitStarted(t, holder)
	item, header, receipt := owedFrame(role, receiptDaemon, holder, key, true)
	seq := storeOwed(t, rig.relayRig, holder, item, header)
	answersAsAnEdge(t, standIn, standIn.next(t, item))
	awaitAcked(t, rig.consumers, holder, seq)
	rig.restartedView(t, standIn, holder, consumerRegistration(holder, "epoch-2"))
	rig.requireFloorPast(t, holder, seq)
	before := rig.foldCounts(t)

	rig.loseSessionConsumer(t, holder)
	rig.subscribe(t, consumerRegistration(holder, "epoch-3"))
	standIn.reply(standIn.next(t, item), bus.RelayReplyDone)
	passed := standIn.receive(t, 1)[0]
	standIn.reply(passed, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, holder, passed.seq)
	requireReceipt(t, rig.relayRig, item, receipt, key, holder, role)
	want := before.plus(outcomeCounts{sentOutcome: 2, redeliveredOutcome: 2})
	awaitCounts(t, rig.met, want.of(sentOutcome))
	requireCounts(t, rig.met, want)
}

func TestAFirstSendOnANewTopicBelowTheFloorCounts(t *testing.T) {
	t.Parallel()
	t.Run("on a topic that the session follows since", func(t *testing.T) {
		t.Parallel()
		rig := startOutcomeRig(t)
		const sessionID, topic = "ses_outcome_new_topic", "notifications.dispatch.issue.FOLD-1.comment"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
		rig.register(t, sessionID)
		relay := rig.awaitStarted(t, sessionID).id
		missed, missedSeq := rig.storeEvent(t, topic)
		own, ownSeq := storeAs(t, rig.relayRig, sessionID, "done-")
		requireFrames(t, standIn.receive(t, 1), own)
		awaitAcked(t, rig.consumers, sessionID, ownSeq)
		rig.register(t, sessionID)
		relayPassedTo(t, rig.relayRig, standIn, sessionID)
		rig.requireFloorPast(t, sessionID, ownSeq)
		before := rig.foldCounts(t)

		rig.loseSessionConsumer(t, sessionID)
		rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-2", rig.streamID(t), missedSeq-1, topic))
		first := standIn.receive(t, 1)[0]
		requireFrames(t, []relayedFrame{first}, missed)
		standIn.reply(first, bus.RelayReplyDone)
		requireFrames(t, standIn.receive(t, 1), own)
		standIn.reply(standIn.receive(t, 1)[0], bus.RelayReplyDone)
		relayPassedTo(t, rig.relayRig, standIn, sessionID)
		if view, _ := rig.relayOf(sessionID); view.id != relay {
			t.Fatalf("UNKNOWN: the start on the new topic belongs to relay %s, want still %s", view.id, relay)
		}
		want := before.plus(outcomeCounts{sentOutcome: 4, receivedOutcome: 2, doneOutcome: 2, redeliveredOutcome: 2})
		awaitCounts(t, rig.met, want.of(sentOutcome, doneOutcome))
		requireCounts(t, rig.met, want)
	})
	t.Run("below the relay's first start", func(t *testing.T) {
		t.Parallel()
		rig := startOutcomeRig(t)
		const sessionID = "ses_outcome_before_first"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
		skipped, skippedSeq := storeAs(t, rig.relayRig, sessionID, "done-")
		rig.subscribe(t, consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), skippedSeq))
		relay := rig.awaitStarted(t, sessionID).id
		own, ownSeq := storeAs(t, rig.relayRig, sessionID, "done-")
		requireFrames(t, standIn.receive(t, 1), own)
		awaitAcked(t, rig.consumers, sessionID, ownSeq)
		rig.restartedView(t, standIn, sessionID, consumerRegistration(sessionID, "epoch-2"))
		rig.requireFloorPast(t, sessionID, ownSeq)
		before := rig.foldCounts(t)

		rig.loseSessionConsumer(t, sessionID)
		rig.subscribe(t, consumerRegistration(sessionID, "epoch-3"))
		requireFrames(t, standIn.receive(t, 2), skipped, own)
		standIn.reply(standIn.receive(t, 1)[0], bus.RelayReplyDone)
		relayPassedTo(t, rig.relayRig, standIn, sessionID)
		if view, _ := rig.relayOf(sessionID); view.id != relay {
			t.Fatalf("UNKNOWN: the start below the first belongs to relay %s, want still %s", view.id, relay)
		}
		want := before.plus(outcomeCounts{sentOutcome: 4, receivedOutcome: 1, handoverReceiptsMetric: 1, doneOutcome: 2, redeliveredOutcome: 3})
		awaitCounts(t, rig.met, want.of(sentOutcome, doneOutcome))
		requireCounts(t, rig.met, want)
	})
	for _, row := range []struct {
		name      string
		unsettled bool
		want      outcomeCounts
	}{
		{"with an old number in a stream that lost its end", false, outcomeCounts{sentOutcome: 3, receivedOutcome: 3, doneOutcome: 3, redeliveredOutcome: 0}},
		{"with an old end that the start could not settle", true, outcomeCounts{sentOutcome: 3, receivedOutcome: 2, doneOutcome: 2, redeliveredOutcome: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			created := presenceStart.Add(-time.Hour)
			rig := newFloorRig(created)
			rig.complete(floorStream, 10, 20)
			rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created, AckFloor: 20, LastSeq: 20})
			rig.relays.relayStarted(rig.run, bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created.Add(time.Hour), AckFloor: 8, LastSeq: 8, Unsettled: row.unsettled})
			rig.complete(floorStream, 15)
			requireCounts(t, rig.met, row.want)
		})
	}
	t.Run("after the session left the topic and followed it again", func(t *testing.T) {
		t.Parallel()
		created := presenceStart.Add(-time.Hour)
		rig := newFloorRig(created)
		own := slices.Clone(rig.run.filter)
		rig.complete(floorStream, 10, 20)
		start := bus.SessionConsumerStart{StreamID: floorStream, CreatedAt: created, AckFloor: 20, LastSeq: 20}
		rig.run.filter = []string{"notifications.dispatch.issue.FOLD-2.comment"}
		rig.relays.relayStarted(rig.run, start)
		rig.run.filter = own
		rig.relays.relayStarted(rig.run, start)
		rig.complete(floorStream, 15)
		requireCounts(t, rig.met, outcomeCounts{sentOutcome: 3, receivedOutcome: 3, doneOutcome: 3, redeliveredOutcome: 0})
	})
}

func TestAProbeAfterALateNakCountsTheNakAlone(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_outcome_late_nak"
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	first, _ := rig.pauseOn(t, standIn, sessionID)
	rig.followDuringPause(t, sessionID, pauseFollowedTopic)
	second := standIn.receive(t, 1)
	requireFrames(t, second, first.item)
	if live, kept := rig.tokenHeld(first); live || !kept {
		t.Fatalf("UNKNOWN: after the restart the first copy's token is live %t and kept forgotten %t, want it forgotten and kept", live, kept)
	}
	expireReceiptWait(t, rig.fake)
	probe := rig.fake.Now().Add(2 * relayPauseFirst)
	rig.fake.AwaitArmedAt(t, "the relay's pause on the second copy", probe)
	before := rig.foldCounts(t)

	standIn.reply(first, bus.RelayReplyNak)
	awaitCounts(t, rig.met, outcomeCounts{nakOutcome: before[nakOutcome] + 1})
	rig.fake.Set(probe)
	resent := standIn.receive(t, 1)
	requireFrames(t, resent, first.item)
	if resent[0].msg.Reply != second[0].msg.Reply {
		t.Fatalf("UNKNOWN: the copy after the pause came on %s, want the probe's on %s", resent[0].msg.Reply, second[0].msg.Reply)
	}
	want := before.plus(outcomeCounts{sentOutcome: 1, nakOutcome: 1})
	awaitCounts(t, rig.met, want.of(sentOutcome))
	requireCounts(t, rig.met, want)
}
