package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below are the gap state table (docs/architecture.md, "Gap notices"), each on an outcome
// rig whose relay holds its binding only where the row hands it over (setOwned), so a row orders
// the registration's answer and the relay's first frame itself. Each reads gap from the rig's
// /metrics registry: a frame's count comes before its sent count (publishFrame), so a row that
// waits for the sent count reads the frame's gap. The consumers' ack wait is 60 s, far past each
// row's own work, so the server sends no frame again on its own (the counts the rows read are
// the listener's, not a broker's repeats).

// gapSeries is the gap notices a rig's delivery counted.
var gapSeries = outcomeSeries(outcomeGap)

// gapMarkOf is sessionID's gap mark on rig's relays (gapNotices).
func gapMarkOf(rig *outcomeRig, sessionID string) gapMark {
	rig.relays.gaps.mu.Lock()
	defer rig.relays.gaps.mu.Unlock()
	return rig.relays.gaps.marks[sessionID].mark
}

// streamFirst is the stream's identity and the first sequence it holds, as the registration
// reads them.
func streamFirst(t *testing.T, rig *outcomeRig) (string, uint64) {
	t.Helper()
	id, first, err := rig.consumers.StreamIDAndFirstSequence(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the stream's identity and first sequence: %v", err)
	}
	return id, first
}

// ackFloorStreamOf is the stream sequence sessionID's consumer has everything acknowledged through.
func ackFloorStreamOf(t *testing.T, rig *outcomeRig, sessionID string) uint64 {
	t.Helper()
	info, err := rig.consumers.Info(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the consumer of %s: %v", sessionID, err)
	}
	return info.AckFloor.Stream
}

// purgedSession registers sessionID, which creates its consumer, stores three messages for it and
// purges the stream of them. The purge stores the consumer's floor at the stream's first sequence
// less 1, so the relay's start sees no gap, while a resume point at any of the three is below that
// first sequence less 1. It returns the three sequences.
func purgedSession(t *testing.T, rig *outcomeRig, sessionID string) []uint64 {
	t.Helper()
	rig.register(t, sessionID)
	var gone []uint64
	for range 3 {
		_, seq := storeAs(t, rig.relayRig, sessionID, "gone-")
		gone = append(gone, seq)
	}
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("purge the stream: %v", err)
	}
	if _, first := streamFirst(t, rig); ackFloorStreamOf(t, rig, sessionID)+1 != first || gone[2]+1 != first {
		t.Fatalf("UNKNOWN: after the purge the consumer of %s has its floor at %d and the stream's first sequence is %d, want the floor its first sequence less 1, past %v",
			sessionID, ackFloorStreamOf(t, rig, sessionID), first, gone)
	}
	return gone
}

// deletedSession registers sessionID, which creates its consumer, stores three messages for it
// that its stand-in answers done (answerByPrefix), and deletes the first two from the stream: the
// stream's first sequence is the third, and the consumer's floor stays below the first deleted, as
// a DeleteMsg moves no consumer's floor. The relay's start then tells the gap, and so does a
// resume point below the first. It returns the three sequences.
func deletedSession(t *testing.T, rig *outcomeRig, sessionID string) []uint64 {
	t.Helper()
	rig.register(t, sessionID)
	var stored []uint64
	for range 3 {
		_, seq := storeAs(t, rig.relayRig, sessionID, "done-")
		stored = append(stored, seq)
	}
	for _, seq := range stored[:2] {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete the stored message at %d: %v", seq, err)
		}
	}
	if _, first := streamFirst(t, rig); first != stored[2] || ackFloorStreamOf(t, rig, sessionID) >= stored[0] {
		t.Fatalf("UNKNOWN: after the deletes the stream's first sequence is %d and the consumer of %s has its floor at %d, want %d and below %d",
			first, sessionID, ackFloorStreamOf(t, rig, sessionID), stored[2], stored[0])
	}
	return stored
}

// resumeAt is sessionID's registration in consumer mode at epoch-1 with its resume point at seq of
// the stream rig reads now.
func resumeAt(t *testing.T, rig *outcomeRig, sessionID string, seq uint64) string {
	t.Helper()
	return consumerResumeRegistration(sessionID, "epoch-1", rig.streamID(t), seq)
}

// requireAnswerGap fails the row unless answer's delivery carries gap want.
func requireAnswerGap(t *testing.T, answer subscribeAnswer, want bool) {
	t.Helper()
	if answer.Delivery == nil || answer.Delivery.Gap == nil || *answer.Delivery.Gap != want {
		t.Fatalf("answer %s, want delivery.gap %t", answer.raw, want)
	}
}

// requireFrameGap fails the row unless frame carries Envoy-Gap as want says.
func requireFrameGap(t *testing.T, frame relayedFrame, want bool) {
	t.Helper()
	if got := frame.msg.Header.Get(bus.RelayHeaderGap) == "true"; got != want {
		t.Fatalf("the frame of stream sequence %d carries Envoy-Gap %q, want a gap %t", frame.seq, frame.msg.Header.Get(bus.RelayHeaderGap), want)
	}
}

// toldPointOf is the told resume point sessionID's entry carries in the bucket.
func toldPointOf(t *testing.T, rig *outcomeRig, sessionID string) *session.ToldResumePoint {
	t.Helper()
	entry, err := rig.harness.sessions.Refresh(testwait.Context(t), sessionID)
	if err != nil {
		t.Fatalf("read the entry of %s: %v", sessionID, err)
	}
	return entry.ToldResumeGap
}

// requireToldPoint fails the row unless sessionID's entry records seq of the stream as told.
func requireToldPoint(t *testing.T, rig *outcomeRig, sessionID string, seq uint64) {
	t.Helper()
	if told := toldPointOf(t, rig, sessionID); told == nil || told.StreamID != rig.streamID(t) || told.Seq != seq {
		t.Fatalf("the entry of %s records the told resume point %+v, want %d of the stream", sessionID, told, seq)
	}
}

// knownRecordWrittenUnder has rig keep a known-session store, and the next registration pass of
// sessionID write the session's known-session record after the registration's admission read it:
// the registration's own write of the record loses its compare-and-swap, and the registration is
// answered 503 (session.ErrRecordWrittenSince, answerRegistration) after its entry is written.
func knownRecordWrittenUnder(t *testing.T, rig *outcomeRig, sessionID string) {
	t.Helper()
	kv, err := rig.harness.client.JS().KeyValue(bus.KnownSessionBucket)
	if err != nil {
		t.Fatalf("open the known-session bucket: %v", err)
	}
	var once sync.Once
	rig.deps.consumers.beforeRegister = func() {
		once.Do(func() {
			if _, err := kv.Put(sessionID, []byte(`{"session_id":"`+sessionID+`","title":"written since the admission"}`)); err != nil {
				t.Errorf("write the known-session record of %s under the registration: %v", sessionID, err)
			}
		})
	}
	t.Cleanup(func() { rig.deps.consumers.beforeRegister = nil })
}

// requireKnownRecordRefusal fails the row unless refusal is the 503 of a registration whose own
// write of its known-session record another write beat (knownRecordWrittenUnder).
func requireKnownRecordRefusal(t *testing.T, refusal subscribeRefusal) {
	t.Helper()
	if refusal.status != http.StatusServiceUnavailable || !strings.Contains(refusal.Error, session.ErrRecordWrittenSince.Error()) {
		t.Fatalf("the registration answered %d %s, want 503 naming %q", refusal.status, refusal.raw, session.ErrRecordWrittenSince)
	}
}

// newKnownGapRig is an outcome rig that keeps a known-session store, as main does, whose
// registrations write the session's known-session record before their 200.
func newKnownGapRig(t *testing.T) *outcomeRig {
	t.Helper()
	rig := newOutcomeRig(t)
	rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
	return rig
}

// A session whose consumer exists registers with a resume point below the stream's first
// sequence, where a purge moved the consumer's floor to that first sequence less 1: the
// consumer reports no gap (Ensure finds it), and the resume point does. The answer tells it, and
// its 200 counts one gap.
func TestAResumePointBelowTheFirstSequenceIsAGapAfterAPurge(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_resume_purged"
	gone := purgedSession(t, rig, sessionID)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone[0])), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
}

// A resume point whose next sequence is the stream's first, or after it, owes the session nothing
// the stream no longer holds: the answer tells no gap and counts none.
func TestAResumePointInsideTheStreamIsNoGap(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_resume_inside"
	rig.register(t, sessionID)
	storeAs(t, rig.relayRig, sessionID, "kept-")
	storeAs(t, rig.relayRig, sessionID, "kept-")
	_, first := streamFirst(t, rig)
	for _, resume := range []uint64{first - 1, first} {
		requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, resume)), false)
	}
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
	if told := toldPointOf(t, rig, sessionID); told != nil {
		t.Fatalf("the entry of %s records the told resume point %+v, want none", sessionID, told)
	}
}

// A resume point's gap is told once: the registration whose answer told it records the point on
// the session's entry, and the next registration with the same point on the same stream, as a
// heartbeat sends it, is told no gap and keeps the record.
func TestARegistrationWithTheSameResumePointTellsItsGapOnce(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_resume_once"
	gone := purgedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone[0])), true)
	requireToldPoint(t, rig, sessionID, gone[0])
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone[0])), false)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	requireToldPoint(t, rig, sessionID, gone[0])
}

// A registration with a later resume point than the one told, still below the stream's first
// sequence, is compared again: its answer tells the gap, counts one more, and records the later
// point.
func TestANewResumePointIsComparedAgain(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_resume_again"
	gone := purgedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone[0])), true)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, gone[1])), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 2})
	requireToldPoint(t, rig, sessionID, gone[1])
}

// A registration whose entry write recorded its resume point's gap as told, and whose
// known-session record's write then fails, is answered 503: no answer told the session the gap,
// and the next registration with that point is told none. One WARN names the session and the
// point, so the lost notice is not silent, and the registration counts no gap.
func TestARefusedRegistrationThatRecordedAToldGapSaysSo(t *testing.T) {
	t.Parallel()
	rig := newKnownGapRig(t)
	const sessionID = "ses_gap_resume_refused"
	gone := purgedSession(t, rig, sessionID)
	knownRecordWrittenUnder(t, rig, sessionID)
	requireKnownRecordRefusal(t, rig.refusedSubscribe(t, resumeAt(t, rig, sessionID, gone[0])))
	requireToldPoint(t, rig, sessionID, gone[0])
	const warned = "listener refused a registration whose entry records its resume point's gap as told; no answer told the session the gap"
	if lines := linesIn(rig.harness.logs.String(), warned, map[string]any{
		"session_id": sessionID, "resume_stream_id": rig.streamID(t), "resume_seq": float64(gone[0]),
	}); len(lines) != 1 {
		t.Fatalf("the refused registration wrote %d lines naming its told resume point, want one WARN:\n%s", len(lines), rig.harness.logs.String())
	}
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
}

// A session that sends no resume point, whose consumer's floor is below the stream's first
// sequence after deletes, is told the gap by its relay's start: the next frame carries Envoy-Gap,
// and counts one gap.
func TestAFloorBelowTheFirstSequenceIsAFrameGap(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_frame_floor"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	frame := standIn.receive(t, 1)[0]
	if frame.seq != stored[2] {
		t.Fatalf("the first frame carries stream sequence %d, want %d", frame.seq, stored[2])
	}
	requireFrameGap(t, frame, true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
}

// A purge of the stream's start stores each consumer's floor at the stream's first sequence less
// 1, so the relay's start of a session that sends no resume point sees no gap: the next frame
// carries no Envoy-Gap and counts none, as the docs say of what a gap does not see.
func TestAPurgeHidesARemovalFromASessionWithNoResumePoint(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_frame_purged"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	var stored []uint64
	for range 3 {
		_, seq := storeAs(t, rig.relayRig, sessionID, "done-")
		stored = append(stored, seq)
	}
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[2]}); err != nil {
		t.Fatalf("purge the stream below %d: %v", stored[2], err)
	}
	if floor := ackFloorStreamOf(t, rig, sessionID); floor+1 != stored[2] {
		t.Fatalf("UNKNOWN: after the purge the consumer of %s has its floor at %d, want %d", sessionID, floor, stored[2]-1)
	}
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	frame := standIn.receive(t, 1)[0]
	requireFrameGap(t, frame, false)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
}

// A registration whose answer tells a gap sets the session's mark before its entry write, and the
// run its relay starts sends the frame that tells the same gap before the answer is written: the
// pair counts one gap, at the 200, and the mark clears.
func TestAFrameGapSentBeforeTheAnswerIsTheSameNotice(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_frame_first"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.deps.consumers.beforeAnswer = func() {
		rig.relays.setOwned(true)
		requireFrameGap(t, standIn.receive(t, 1)[0], true)
		awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
		requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
		if mark := gapMarkOf(rig, sessionID); mark != gapFrameTold {
			t.Errorf("before the answer the mark of %s is %d, want frame told", sessionID, mark)
		}
	}
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the answer the mark of %s is %d, want none", sessionID, mark)
	}
}

// A 200 answer that told the gap leaves the mark answered, and the run's next frame, which tells
// the same gap with Envoy-Gap, counts nothing and clears the mark: one gap in all.
func TestAnAnswerGapAndTheNextFrameGapAreOneNotice(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_answer_first"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapAnswered {
		t.Fatalf("after the answer the mark of %s is %d, want answered", sessionID, mark)
	}
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	requireFrameGap(t, standIn.receive(t, 1)[0], true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the frame the mark of %s is %d, want none", sessionID, mark)
	}
}

// The answered mark covers the run's next frame alone: once a frame with no gap cleared it, a
// later frame with Envoy-Gap, from a restart after the stream lost the messages past the
// consumer's floor, is a notice of its own and counts one more.
func TestTheAnswerMarkCoversOnlyTheNextFrame(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_answer_once"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	var stored []uint64
	for range 3 {
		_, seq := storeAs(t, rig.relayRig, sessionID, "done-")
		stored = append(stored, seq)
	}
	// The purge keeps the third message and stores the consumer's floor below it, so the relay's
	// start sees no gap, while a resume point at the first is below the stream's first sequence.
	if err := rig.harness.client.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: stored[2]}); err != nil {
		t.Fatalf("purge the stream below %d: %v", stored[2], err)
	}
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0])), true)
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	first := standIn.receive(t, 1)[0]
	requireFrameGap(t, first, false)
	awaitAcked(t, rig.consumers, sessionID, first.seq)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the frame with no gap the mark of %s is %d, want none", sessionID, mark)
	}

	// The relay stops with the binding, the stream then loses its first messages past the
	// consumer's floor, and the relay's start at the binding's next gain reads that floor, whose
	// next sequence is below the stream's first. Stopped first, the relay frames none of the later
	// messages before they go.
	run := rig.ownerOf(t, sessionID)
	rig.relays.setOwned(false)
	awaitEnded(t, run)
	var later []uint64
	for range 2 {
		_, seq := storeAs(t, rig.relayRig, sessionID, "done-")
		later = append(later, seq)
	}
	for _, seq := range []uint64{first.seq, later[0]} {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete the stored message at %d: %v", seq, err)
		}
	}
	sent = seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	gapped := standIn.receive(t, 1)[0]
	if gapped.seq != later[1] {
		t.Fatalf("the frame after the restart carries stream sequence %d, want %d", gapped.seq, later[1])
	}
	requireFrameGap(t, gapped, true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	awaitCounts(t, rig.met, outcomeCounts{gapSeries: 2})
}

// A registration that answers anything but 200 told nothing: a pending mark counts no gap, and
// one whose run sent its frame with Envoy-Gap first counts that frame's notice, one gap. Either
// way the mark clears. Each registration is answered 503 because the session's known-session
// record was written after its admission.
func TestARefusedRegistrationCountsOnlyTheNoticeItSent(t *testing.T) {
	t.Parallel()
	t.Run("a pending mark", func(t *testing.T) {
		t.Parallel()
		rig := newKnownGapRig(t)
		const sessionID = "ses_gap_refused_pending"
		gone := purgedSession(t, rig, sessionID)
		knownRecordWrittenUnder(t, rig, sessionID)
		requireKnownRecordRefusal(t, rig.refusedSubscribe(t, resumeAt(t, rig, sessionID, gone[0])))
		requireCounts(t, rig.met, outcomeCounts{gapSeries: 0})
		if mark := gapMarkOf(rig, sessionID); mark != gapNone {
			t.Fatalf("after the refusal the mark of %s is %d, want none", sessionID, mark)
		}
	})
	t.Run("a frame told", func(t *testing.T) {
		t.Parallel()
		rig := newKnownGapRig(t)
		const sessionID = "ses_gap_refused_frame"
		standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
		stored := deletedSession(t, rig, sessionID)
		knownRecordWrittenUnder(t, rig, sessionID)
		sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
		rig.deps.consumers.beforeAnswer = func() {
			rig.relays.setOwned(true)
			requireFrameGap(t, standIn.receive(t, 1)[0], true)
			awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
		}
		requireKnownRecordRefusal(t, rig.refusedSubscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)))
		requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
		if mark := gapMarkOf(rig, sessionID); mark != gapNone {
			t.Fatalf("after the refusal the mark of %s is %d, want none", sessionID, mark)
		}
	})
}

// A registration whose first pass's write is refused plans again, and both passes compute the
// answer's gap: the first creates the consumer below the stream's first sequence, and the second
// finds the resume point below it, with no entry written yet to record it. The 200 counts one gap.
func TestARegistrationOfTwoPassesCountsOneGap(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const (
		sessionID = "ses_gap_two_passes"
		kept      = "notifications.dispatch.issue.GAPTWO-1.>"
		dropped   = "notifications.dispatch.issue.GAPTWO-2.>"
	)
	if _, err := rig.harness.registry.Upsert(store.Interest{SessionID: sessionID, MachineID: "test-machine"}, []string{kept, dropped}); err != nil {
		t.Fatalf("seed the session's interest row: %v", err)
	}
	gone := []uint64{rig.store(t, kept), rig.store(t, kept)}
	rig.store(t, kept)
	for _, seq := range gone {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete the stored message at %d: %v", seq, err)
		}
	}
	freezeRegistrationBudgets(rig.deps)
	// The unsubscribe lands between the first pass's plan and its write, which is what refuses
	// that write; the second pass runs against a settled row.
	passes := 0
	rig.deps.consumers.beforeRegister = func() {
		passes++
		if passes > 1 {
			return
		}
		if _, err := rig.harness.registry.Remove(context.Background(), sessionID, []string{dropped}, store.RoleReleaseAuthority{}, nil); err != nil {
			t.Errorf("unsubscribe from %s: %v", dropped, err)
		}
	}
	registration := `{"session_id":"` + sessionID + `","self_subscribed":true,"topics":["` + kept + `"],
		"delivery":{"consumer":true,"epoch":"e","resume":{"stream_id":"` + rig.streamID(t) + `","seq":` + jsonUint(gone[0]) + `}}}`
	requireAnswerGap(t, rig.subscribe(t, registration), true)
	rig.deps.consumers.beforeRegister = nil
	if passes != 2 {
		t.Fatalf("UNKNOWN: the registration made %d passes, want 2", passes)
	}
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
}

// Two requests of one session may overlap before a consumer call or after the entry write.
// The first holds that boundary while the second either waits for its registration lock or
// reaches the same hook. The latter is the broken path: let it answer first so duplicate
// gaps, or two different gaps sharing one mark, are deterministic rather than scheduler-dependent.
func TestConcurrentRegistrationsSettleEachResumeGapOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		samePoint bool
	}{
		{"the same point before the consumer call", true},
		{"different points before the answer", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newOutcomeRig(t)
			const sessionID = "ses_gap_concurrent"
			gone := purgedSession(t, rig, sessionID)
			freezeRegistrationBudgets(rig.deps)
			reached, release := make(chan struct{}), make(chan struct{})
			var releaseOnce sync.Once
			unhold := func() { releaseOnce.Do(func() { close(release) }) }
			t.Cleanup(unhold)
			passed := make(chan struct{}, 8)
			var calls atomic.Int32
			hook := func() {
				if calls.Add(1) == 1 {
					close(reached)
					testwait.Receive(t, "the first registration's release", release)
				} else {
					passed <- struct{}{}
				}
			}
			if row.samePoint {
				rig.deps.consumers.beforeRegister = hook
			} else {
				rig.deps.consumers.beforeAnswer = hook
			}
			handler := subscribeHandler(rig.deps, "test-machine", rig.harness.config.logger)
			request := func(body string) <-chan *httptest.ResponseRecorder {
				done := make(chan *httptest.ResponseRecorder, 1)
				go func() {
					r := httptest.NewRequest(http.MethodPost, subscribeRoute, strings.NewReader(body)).WithContext(testwait.Context(t))
					r.Header.Set("Content-Type", "application/json")
					w := httptest.NewRecorder()
					handler(w, r)
					done <- w
				}()
				return done
			}
			first := request(resumeAt(t, rig, sessionID, gone[0]))
			testwait.Receive(t, "the first registration's held boundary", reached)
			nextPoint := gone[0]
			if !row.samePoint {
				nextPoint = gone[1]
			}
			second := request(resumeAt(t, rig, sessionID, nextPoint))
			overlapped := testwait.Until(t, "the second registration to wait or reach the held boundary", func() (bool, bool) {
				locks := &rig.deps.consumers.registrationLocks
				locks.mu.Lock()
				waiting := locks.locks[sessionID] != nil && locks.locks[sessionID].users == 2
				locks.mu.Unlock()
				return len(passed) > 0, waiting || len(passed) > 0
			})
			var secondAnswer *httptest.ResponseRecorder
			if overlapped {
				secondAnswer = testwait.Receive(t, "the overlapping registration's answer", second)
			}
			// No global lock may keep another session from registering while this one waits.
			other := testwait.Receive(t, "another session's independent registration", request(consumerRegistration("ses_gap_independent", "epoch-1")))
			if other.Code != http.StatusOK {
				t.Fatalf("the independent registration answered %d %s", other.Code, other.Body.String())
			}
			unhold()
			firstAnswer := testwait.Receive(t, "the first registration's answer", first)
			if secondAnswer == nil {
				secondAnswer = testwait.Receive(t, "the second registration's answer", second)
			}
			for i, answer := range []*httptest.ResponseRecorder{firstAnswer, secondAnswer} {
				var body struct {
					Delivery struct {
						Gap *bool `json:"gap"`
					} `json:"delivery"`
				}
				want := i == 0 || !row.samePoint
				if answer.Code != http.StatusOK || json.Unmarshal(answer.Body.Bytes(), &body) != nil || body.Delivery.Gap == nil || *body.Delivery.Gap != want {
					t.Errorf("registration %d answered %d %s, want 200 with gap %t", i+1, answer.Code, answer.Body.String(), want)
				}
			}
			want := float64(2)
			if row.samePoint {
				want = 1
			}
			requireCounts(t, rig.met, outcomeCounts{gapSeries: want})
			requireToldPoint(t, rig, sessionID, nextPoint)
		})
	}
}

// The edge withholds a GitHub event for want of a fresh repository answer, and the session's next
// frame carries Envoy-Gap with its reason, repository_withheld: a gap notice, counted once.
func TestTheEdgeRepositoryGapIsAGapNotice(t *testing.T) {
	t.Parallel()
	var met *metrics.Registry
	edge := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) {
		met = metrics.New()
		outcomes := newDeliveryOutcomes(met)
		relays.delivery.outcomes = outcomes
		outcomes.follow(relays)
	})
	const sessionID = "ses_gap_edge_withheld"
	token := edge.personToken(sessionID, "PRIV")
	standIn := startSessionStandIn(t, edge.url, sessionID, answerByPrefix)
	requireStatus(t, edge.subscribe(t, token, sessionID, "notifications.github.acme.two.>"), http.StatusOK, "the registration of "+sessionID)
	edge.repositories.failWith(http.StatusServiceUnavailable)
	edge.clock.advance(edgeRepositoryAnswerLife + time.Second)
	sent := seriesValue(t, met, outcomeSeries(outcomeSent))
	edge.storeGithubEvent(t, "acme/two", "pr.1")
	marker := storePRIVEvent(t, edge.relayRig, sessionID, "done-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, marker)
	requireFrameGap(t, frames[0], true)
	if reason := frames[0].msg.Header.Get(bus.RelayHeaderGapReason); reason != bus.RelayGapRepositoryWithheld.Name() {
		t.Fatalf("the marker frame carries Envoy-Gap-Reason %q, want %s", reason, bus.RelayGapRepositoryWithheld.Name())
	}
	awaitCounts(t, met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, met, outcomeCounts{gapSeries: 1})
}

// (i) A stale pass. The relay loop's pass that the binding's gain makes reads the session's earlier
// entry, another machine's, and finds the session not this listener's (relayCancelNotOurs); while
// it stands between that read and its settle of the gap mark (beforeGapSettle), the session
// registers here, and its 200 tells a gap: the mark stands answered, on the entry that registration
// wrote. The stale pass leaves it, so the session's next frame, whose Envoy-Gap tells the same gap,
// counts nothing: one gap in all.
func TestAPassThatReadTheEarlierEntryLeavesAnAnswerMadeAfterTheWrite(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	const sessionID = "ses_gap_stale_pass"
	var armed atomic.Bool
	reached, resume := make(chan uint64, 1), make(chan struct{})
	resumePass := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(resumePass)
	rig.relays.beforeGapSettle = func(id string, why relayCancelReason, revision uint64) {
		if id == sessionID && why == relayCancelNotOurs && armed.CompareAndSwap(true, false) {
			reached <- revision
			<-resume
		}
	}
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	registeredElsewhere(t, rig, sessionID)
	armed.Store(true)
	rig.relays.setOwned(true)
	rejected := testwait.Receive(t, "the gain's pass of "+sessionID+" to read the other machine's entry", reached)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	rig.relays.gaps.mu.Lock()
	answer := rig.relays.gaps.marks[sessionID]
	rig.relays.gaps.mu.Unlock()
	if answer.mark != gapAnswered || rejected == 0 || answer.revision <= rejected {
		t.Fatalf("answered mark %+v, rejected revision %d; want an answered mark of a later entry", answer, rejected)
	}
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	resumePass()
	requireFrameGap(t, standIn.receive(t, 1)[0], true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the frame the mark of %s is %d, want none", sessionID, mark)
	}
}

// (ii) A pass that rejects the answer's entry. A 200 that told a gap leaves the mark answered while
// the relay loop is held, so no frame follows it; the session then moves to another machine, and
// the pass at the release reads that later entry and finds the session not this listener's
// (relayCancelNotOurs), which retires the mark. Registered here again, the session's next frame
// tells its gap with Envoy-Gap, a notice of its own: two gaps in all.
func TestAPassThatRejectsTheAnswersEntryRetiresItsMark(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	gate := newLoopGate(t, rig.relays)
	rig.relays.setOwned(true)
	const sessionID = "ses_gap_rejected_answer"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	gate.holdLoop(t, rig.relays)
	stored := deletedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapAnswered {
		t.Fatalf("after the answer the mark of %s is %d, want answered", sessionID, mark)
	}
	registeredElsewhere(t, rig, sessionID)
	gate.release()
	testwait.Until(t, "the pass that read "+sessionID+"'s entry on "+elsewhereMachine+" to retire its answered mark", func() (gapMark, bool) {
		mark := gapMarkOf(rig, sessionID)
		return mark, mark == gapNone
	})
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.register(t, sessionID)
	requireFrameGap(t, standIn.receive(t, 1)[0], true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 2})
}

// (iii) A gain that read another holder. A 200 that told a gap while the listener did not hold the
// binding leaves the mark answered, and the bind that then gains the binding read another process
// holding it, which moves the bind epoch: that process may have sent the session the answer's pair.
// The gain's relay's first frame tells the gap with Envoy-Gap, which counts as a notice of its own:
// two gaps in all, where TestAnAnswerGapAndTheNextFrameGapAreOneNotice, whose gain read no holder,
// counts one.
func TestAGainThatReadAnotherHolderEndsAnEarlierAnswersPairing(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	holder := rig.relays.bindings
	const sessionID = "ses_gap_answer_holder"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapAnswered {
		t.Fatalf("after the answer the mark of %s is %d, want answered", sessionID, mark)
	}
	acquisition := holder.acquire()
	acquisition.read(&natsgo.ConsumerInfo{PushBound: true, Config: natsgo.ConsumerConfig{DeliverSubject: "another-process"}}, time.Now(), "")
	acquisition.bound("this-process")
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	requireFrameGap(t, standIn.receive(t, 1)[0], true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 2})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the frame the mark of %s is %d, want none", sessionID, mark)
	}
}

// A holder read before the answer cannot invalidate that answer when the acquisition eventually
// binds. With no further holder read, the first frame and the answer still count as one notice.
func TestAHolderReadBeforeAnAnswerDoesNotEndItsPairingAtBind(t *testing.T) {
	t.Parallel()
	rig := newOutcomeRig(t)
	holder := rig.relays.bindings
	acquisition := holder.acquire()
	acquisition.read(&natsgo.ConsumerInfo{PushBound: true, Config: natsgo.ConsumerConfig{DeliverSubject: "another-process"}}, time.Now(), "")
	const sessionID = "ses_gap_answer_after_holder_read"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	stored := deletedSession(t, rig, sessionID)
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, stored[0]-1)), true)
	acquisition.bound("this-process")
	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	rig.relays.setOwned(true)
	requireFrameGap(t, standIn.receive(t, 1)[0], true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
}

// probeMarkRig is an edge relay, on a clock the row moves, whose session's run has paused on an
// unanswered PRIV frame that carried no gap (frame) and waits out its first pause backoff, which
// ends at backoff.
type probeMarkRig struct {
	*outcomeRig
	sessionID string
	standIn   *sessionStandIn
	frame     relayedFrame
	backoff   time.Time
}

// pausedEdgeRelay is a probeMarkRig of sessionID.
func pausedEdgeRelay(t *testing.T, sessionID string) *probeMarkRig {
	t.Helper()
	var met *metrics.Registry
	fake := clocktest.New(time.Now())
	edge := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) {
		met = metrics.New()
		outcomes := newDeliveryOutcomes(met)
		relays.delivery.outcomes = outcomes
		outcomes.follow(relays)
		relays.clock = fake
	})
	rig := &outcomeRig{relayRig: edge.relayRig, met: met, fake: fake}
	standIn := startSessionStandIn(t, edge.url, sessionID, answerByPrefix)
	requireStatus(t, edge.subscribe(t, edge.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration of "+sessionID)
	rig.awaitStarted(t, sessionID)
	item := storePRIVEvent(t, rig.relayRig, sessionID, "silent-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, item)
	requireFrameGap(t, frames[0], false)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the relay's pause backoff in waitPause", backoff)
	return &probeMarkRig{outcomeRig: rig, sessionID: sessionID, standIn: standIn, frame: frames[0], backoff: backoff}
}

// noteMark writes mark on the session's entry, as another replica of the edge notes a GitHub event
// it withheld (noteRepositoryGap), and waits for this relay's copy of the entry to carry it.
func (r *probeMarkRig) noteMark(t *testing.T, mark string) {
	t.Helper()
	if err := r.harness.sessions.SetRepositoryGap(testwait.Context(t), r.sessionID, mark, nil); err != nil {
		t.Fatalf("mark %s's entry with %s: %v", r.sessionID, mark, err)
	}
	testwait.Until(t, "the relay's copy of the session's entry to carry "+mark, func() (string, bool) {
		entry, _ := r.harness.sessions.Lookup(r.sessionID)
		return entry.RepositoryGap, entry.RepositoryGap == mark
	})
}

// probe ends the pause backoff and returns the probe's resend of the paused frame, once the relay
// counted it sent: the probe counts the gap it tells before it counts the copy (probeNATS).
func (r *probeMarkRig) probe(t *testing.T, sent float64) relayedFrame {
	t.Helper()
	r.fake.Set(r.backoff)
	resend := r.standIn.receive(t, 1)[0]
	if resend.msg.Reply != r.frame.msg.Reply || resend.seq != r.frame.seq {
		t.Fatalf("the copy after the backoff is %d on reply subject %s, want the probe's resend of %d on %s", resend.seq, resend.msg.Reply, r.frame.seq, r.frame.msg.Reply)
	}
	awaitCounts(t, r.met, outcomeCounts{outcomeSeries(outcomeSent): sent})
	return resend
}

// awaitMarkCleared waits until the session's entry in the bucket carries no repository mark.
func (r *probeMarkRig) awaitMarkCleared(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the session's entry to carry no repository mark", func() (string, bool) {
		entry, err := r.harness.sessions.Refresh(testwait.Context(t), r.sessionID)
		return entry.RepositoryGap, err == nil && entry.RepositoryGap == ""
	})
}

// A paused run's probe tells a repository mark once (probeNATS). Another replica of the edge
// notes a mark on the session's entry while the run pauses on a frame that carried none: the
// probe's resend of that frame carries Envoy-Gap with the reason repository_withheld and counts
// one gap notice, and the mark is cleared from the entry after the send. A later resend of that
// frame, while the entry carries the mark the frame carried, as where the clear after its send has
// not landed, carries the gap again and counts no further notice: it is no new notice. A later,
// distinct mark noted while the run pauses again on that frame, which already carries a gap, is a
// notice of its own: the next resend counts it, and the mark is cleared after that send.
func TestAProbeTellsARepositoryMarkItHasNotCarriedOnce(t *testing.T) {
	t.Parallel()
	const mark = "mark-of-another-replica"
	t.Run("a mark the probe's frame has not carried counts one notice, and the send clears it", func(t *testing.T) {
		t.Parallel()
		rig := pausedEdgeRelay(t, "ses_gap_probe_new_mark")
		rig.noteMark(t, mark)
		resend := rig.probe(t, 2)
		requireFrameGap(t, resend, true)
		if reason := resend.msg.Header.Get(bus.RelayHeaderGapReason); reason != bus.RelayGapRepositoryWithheld.Name() {
			t.Fatalf("the probe's resend carries Envoy-Gap-Reason %q, want %s", reason, bus.RelayGapRepositoryWithheld.Name())
		}
		requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
		rig.awaitMarkCleared(t)
	})
	t.Run("a resend of a frame that carried the mark counts none", func(t *testing.T) {
		t.Parallel()
		rig := pausedEdgeRelay(t, "ses_gap_probe_carried_mark")
		rig.noteMark(t, mark)
		requireFrameGap(t, rig.probe(t, 2), true)
		told := seriesValue(t, rig.met, gapSeries)
		rig.awaitMarkCleared(t)
		expireReceiptWait(t, rig.fake)
		rig.backoff = rig.fake.Now().Add(2 * relayPauseFirst)
		rig.fake.AwaitArmedAt(t, "the relay's second pause backoff", rig.backoff)
		rig.noteMark(t, mark)
		requireFrameGap(t, rig.probe(t, 3), true)
		requireCounts(t, rig.met, outcomeCounts{gapSeries: told})
	})
	t.Run("a later, distinct mark on a frame that carried a gap counts its own notice, and its send clears it", func(t *testing.T) {
		t.Parallel()
		rig := pausedEdgeRelay(t, "ses_gap_probe_later_mark")
		rig.noteMark(t, mark)
		requireFrameGap(t, rig.probe(t, 2), true)
		told := seriesValue(t, rig.met, gapSeries)
		rig.awaitMarkCleared(t)
		expireReceiptWait(t, rig.fake)
		rig.backoff = rig.fake.Now().Add(2 * relayPauseFirst)
		rig.fake.AwaitArmedAt(t, "the relay's second pause backoff", rig.backoff)
		rig.noteMark(t, "mark-of-a-later-event")
		requireFrameGap(t, rig.probe(t, 3), true)
		requireCounts(t, rig.met, outcomeCounts{gapSeries: told + 1})
		rig.awaitMarkCleared(t)
	})
}

// A probe's resend of a frame the session had leaves the pairing of an answered registration gap
// (gapAnswered) to the frame after it. The relay's start after the rewind tells the gap the answer
// told: the session's floor is below the stream's first sequence, since the acknowledged message
// and an unframed one after it are deleted, and a resume point at the floor tells the same gap in
// the registration's 200, which counts it. The registration wakes the paused run's probe, whose
// resend of the unanswered frame carries no gap and no new mark and leaves the mark answered; the
// session's received to it takes the run to the full restart, whose first frame carries Envoy-Gap
// and counts no second notice.
func TestAProbeResendLeavesAnAnswersGapPairingToTheNextFrame(t *testing.T) {
	t.Parallel()
	rig := startOutcomeRig(t)
	const sessionID = "ses_gap_probe_pairing"
	standIn := startSessionStandIn(t, rig.url, sessionID, answerByPrefix)
	rig.register(t, sessionID)
	rig.awaitStarted(t, sessionID)
	acked, ackedSeq := storeAs(t, rig.relayRig, sessionID, "done-")
	requireFrames(t, standIn.receive(t, 1), acked)
	awaitAcked(t, rig.consumers, sessionID, ackedSeq)
	_, unframedSeq := storeAs(t, rig.relayRig, "ses_gap_probe_pairing_other", "other-")
	paused, pausedSeq := storeAs(t, rig.relayRig, sessionID, "silent-")
	frames := standIn.receive(t, 1)
	requireFrames(t, frames, paused)
	for _, seq := range []uint64{ackedSeq, unframedSeq} {
		if err := rig.harness.client.JS().DeleteMsg(bus.Stream, seq); err != nil {
			t.Fatalf("delete the stored message at %d: %v", seq, err)
		}
	}
	if _, first := streamFirst(t, rig); first != pausedSeq || ackFloorStreamOf(t, rig, sessionID) != ackedSeq {
		t.Fatalf("UNKNOWN: after the deletes the stream's first sequence is %d and the consumer of %s has its floor at %d, want %d and %d",
			first, sessionID, ackFloorStreamOf(t, rig, sessionID), pausedSeq, ackedSeq)
	}
	requireAnswerGap(t, rig.subscribe(t, resumeAt(t, rig, sessionID, ackedSeq)), true)
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapAnswered {
		t.Fatalf("after the answer the mark of %s is %d, want answered", sessionID, mark)
	}

	sent := seriesValue(t, rig.met, outcomeSeries(outcomeSent))
	expireReceiptWait(t, rig.fake)
	probe := standIn.receive(t, 1)[0]
	if probe.msg.Reply != frames[0].msg.Reply {
		t.Fatalf("the copy after the pause came on reply subject %s, want the probe's resend on %s", probe.msg.Reply, frames[0].msg.Reply)
	}
	requireFrameGap(t, probe, false)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapAnswered {
		t.Fatalf("after the probe's resend the mark of %s is %d, want it answered still", sessionID, mark)
	}

	standIn.reply(probe, bus.RelayReplyReceived)
	restarted := standIn.receive(t, 1)[0]
	if restarted.seq != pausedSeq || restarted.msg.Reply == probe.msg.Reply {
		t.Fatalf("the frame after the rewind is %d on reply subject %s, want the restart's copy of %d", restarted.seq, restarted.msg.Reply, pausedSeq)
	}
	requireFrameGap(t, restarted, true)
	awaitCounts(t, rig.met, outcomeCounts{outcomeSeries(outcomeSent): sent + 2})
	requireCounts(t, rig.met, outcomeCounts{gapSeries: 1})
	if mark := gapMarkOf(rig, sessionID); mark != gapNone {
		t.Fatalf("after the restart's frame the mark of %s is %d, want none", sessionID, mark)
	}
	requireRewinds(t, rig.relayRig, sessionID, relayRewindReply.String())
}

// TestAGapAnUnchangedPassWithdrewCountsOnceWhateverTheFullPathAnswers settles a registration whose
// unchanged path computed an answer gap and set the session's mark, and whose entry write another
// write won or whose fence failed (registrationGap.withdrawn), so the full path answers in its
// place. The mark stands for that answer: a frame with Envoy-Gap the run sent meanwhile and the
// full path's own gap are one notice, and the registration's answer counts the frame's notice
// where it carries no gap of its own or is refused. Each row counts on its own deliveryOutcomes.
func TestAGapAnUnchangedPassWithdrewCountsOnceWhateverTheFullPathAnswers(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_withdrawn_gap"
	for _, row := range []struct {
		name       string
		frame      bool
		fullGap    bool
		refused    bool
		wantCounts float64
	}{
		{name: "the full path tells the gap", fullGap: true, wantCounts: 1},
		{name: "a frame told the gap, then the full path tells it", frame: true, fullGap: true, wantCounts: 1},
		{name: "the full path tells no gap", wantCounts: 0},
		{name: "a frame told the gap, then the full path tells none", frame: true, wantCounts: 1},
		{name: "a frame told the gap, then the registration is refused", frame: true, refused: true, wantCounts: 1},
		{name: "the registration is refused", refused: true, wantCounts: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			met := metrics.New()
			notices := &gapNotices{delivery: &sessionDelivery{outcomes: newDeliveryOutcomes(met)}}
			g := &registrationGap{notices: notices, sessionID: sessionID}
			g.found()
			if row.frame {
				notices.frameSent(sessionID, true)
			}
			g.withdrawn()
			if row.fullGap {
				g.found()
			}
			if row.refused {
				g.refused(logging.NewWithWriter("test", io.Discard))
			} else {
				g.answeredOK()
			}
			if got := seriesValue(t, met, gapSeries); got != row.wantCounts {
				t.Errorf("the registration counted %g gap notices, want %g", got, row.wantCounts)
			}
		})
	}
}

// A full path's entry write sets back only a point the unchanged path's write of its registration
// recorded and the full path's answer does not tell (registrationGap.toldToRestore): after that
// write recorded P over Q (recordedOver), a full path that tells no resume point's gap sets the
// entry back to Q where it still records P, and one over a write that replaced no point sets it
// back to none. A full path that tells P itself sets nothing back, and neither does one after an
// unchanged write that recorded no point. No row reads the bus.
func TestAFullPathSetsBackOnlyAToldPointItsUnchangedWriteRecordedAndItDidNotTell(t *testing.T) {
	t.Parallel()
	p := session.ToldResumePoint{StreamID: "stream-a", Seq: 41}
	q := session.ToldResumePoint{StreamID: "stream-a", Seq: 17}
	for _, row := range []struct {
		name           string
		told, replaced *session.ToldResumePoint
		fullTells      *session.ToldResumePoint
		wantRestore    *session.ToldResumePoint
		wantRecorded   *session.ToldResumePoint
		wantOK         bool
	}{
		{name: "the unchanged write recorded P over Q, and the full path tells none", told: &p, replaced: &q, wantRestore: &q, wantRecorded: &p, wantOK: true},
		{name: "the unchanged write recorded P over none, and the full path tells none", told: &p, wantRecorded: &p, wantOK: true},
		{name: "the unchanged write recorded P over Q, and the full path tells P", told: &p, replaced: &q, fullTells: &p},
		{name: "the unchanged write recorded no point over Q, and the full path tells none", replaced: &q},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			g := &registrationGap{sessionID: "ses_told_restore"}
			g.recordedOver(row.told, row.replaced, 7)
			restore, recorded, ok := g.toldToRestore(row.fullTells)
			if ok != row.wantOK || !sameToldPoint(restore, row.wantRestore) || !sameToldPoint(recorded, row.wantRecorded) {
				t.Errorf("toldToRestore(%+v) = %+v, %+v, %t; want %+v, %+v, %t", row.fullTells, restore, recorded, ok, row.wantRestore, row.wantRecorded, row.wantOK)
			}
		})
	}
}

// sameToldPoint reports whether two told resume points name the same stream and sequence, none
// being the same as none.
func sameToldPoint(a, b *session.ToldResumePoint) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}
