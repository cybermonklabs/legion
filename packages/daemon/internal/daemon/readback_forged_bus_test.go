package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type agedNotificationClock struct{ stillClock }

func (agedNotificationClock) Now() time.Time { return time.Now().Add(time.Minute) }

func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, asked, sequenced, copied := r.key(1), r.key(2), r.key(3), r.key(4)
	stored, other := r.key(5), r.key(6)
	gates := []string{approved, sequenced, copied, stored, other}
	barriers := make(map[string]string)
	for i, key := range []string{approved, asked, sequenced, copied, other} {
		barrier := r.key(7 + i)
		barriers[key] = barrier
		gates = append(gates, barrier)
	}
	for _, key := range gates {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.waitingOnAsk(asked, "ask-"+asked)
	r.boot(func(o *overrides) { o.clock = agedNotificationClock{} })
	r.waitSeeded(record.OutboxKindGateSeed, gates...)
	for _, key := range gates {
		r.board.holdDocument("spec-" + key)
	}

	acknowledged := func(t *testing.T, delivered busEvent) {
		t.Helper()
		dispatchAcknowledged(t, r.js, r.cfg.Project, func() uint64 { return r.publish(delivered) })
	}
	forged := func(t *testing.T, delivered busEvent) uint64 {
		t.Helper()
		stream := r.publish(delivered)
		key := barriers[delivered.Key]
		approval := r.approval(key, "spec-"+key, 1, 2, busPerson)
		r.store(approval)
		r.serveStoredHistory(key)
		acknowledged(t, approval)
		r.waitProcessed(approval.ID)
		if gate := r.gate(key); !record.GateOpen(gate) {
			t.Fatalf("the stored approval behind dispatch-%d left %s's gate at %s", delivered.ID, key, gateShown(gate))
		}
		return stream
	}
	dropped := func(t *testing.T, delivered busEvent) {
		t.Helper()
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds dispatch-%d, which Dispatch does not store, want no record of it", delivered.ID)
		}
		r.assertOneNotStoredWarning(dispatchSubject(delivered.Key, delivered.Type), delivered.ID)
		if reads := r.board.idReadsOf(delivered.ID); len(reads) != 1 || reads[0].Issue != delivered.Key {
			t.Fatalf("the fake's reads of event %d = %v, want one, under %s", delivered.ID, reads, delivered.Key)
		}
	}
	retried := func(t *testing.T, delivered busEvent, stream uint64) {
		t.Helper()
		subject := dispatchSubject(delivered.Key, delivered.Type)
		from := len(r.board.idReadsOf(delivered.ID))
		if !testwait.Holds(2*taskCutoverObservation, testwait.Poll, func() bool { return len(r.board.idReadsOf(delivered.ID)) >= from+2 }) {
			t.Fatalf("the notice of absent event %d was read %d more times, want at least two more tries: its claimed revision %d is ahead of %s's workflow",
				delivered.ID, len(r.board.idReadsOf(delivered.ID))-from, delivered.Seq, delivered.Key)
		}
		if info := readbackConsumer(t, r); info.AckFloor.Stream >= stream {
			t.Fatalf("the notice of absent event %d at stream message %d was acknowledged (ack floor %d); want it unacknowledged and retrying",
				delivered.ID, stream, info.AckFloor.Stream)
		}
		if r.processed(delivered.ID) {
			t.Fatalf("processed_events holds dispatch-%d, which Dispatch does not store, want no record of it", delivered.ID)
		}
		if lines := r.notStoredLines(subject, delivered.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming dispatch-%d = %v, want none: its claimed revision %d is ahead of %s's workflow", delivered.ID, lines, delivered.Seq, delivered.Key)
		}
		if reads := r.board.idReadsOf(delivered.ID); slices.ContainsFunc(reads, func(read liveDispatchIDRead) bool { return read.Issue != delivered.Key }) {
			t.Fatalf("the fake's reads of event %d = %v, want each under %s", delivered.ID, reads, delivered.Key)
		}
	}

	t.Run("an artifact.approved naming a person", func(t *testing.T) {
		delivered := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		stream := forged(t, delivered)
		if gate := r.gate(approved); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no approval of id %d", approved, gateShown(gate), delivered.ID)
		}
		retried(t, delivered, stream)
	})

	t.Run("an ask.answered naming a person", func(t *testing.T) {
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		stream := forged(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
		retried(t, delivered, stream)
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		stream := forged(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
		retried(t, delivered, stream)
		next := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(next)
		r.serveStoredHistory(sequenced)
		// The issue's worker takes a status event by reading the issue and its history. It marks no
		// processed event and moves no recorded sequence for a status the record already holds: the
		// event is taken once its notification is acknowledged without a drop.
		acknowledged(t, next)
		if lines := r.notStoredLines(dispatchSubject(sequenced, next.Type), next.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's real event dispatch-%d = %v, want none: the forged event at 50 must not stop it", sequenced, next.ID, lines)
		}
		if root := r.recorded(sequenced); root.LastDispatchSeq > 2 {
			t.Fatalf("%s's recorded sequence after its next real event = %d, want at most 2", sequenced, root.LastDispatchSeq)
		}
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		genuine := r.approval(copied, "spec-"+copied, 1, 2, busPerson)
		r.store(genuine)
		r.serveStoredHistory(copied)
		forgery := genuine
		forgery.ID = r.freshID()
		forged(t, forgery)
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no event of id %d", copied, gateShown(gate), forgery.ID)
		}
		dropped(t, forgery)
		// Dispatch then stores an event of that id, the next in the issue's history: its envelope applies.
		envelope := forgery
		envelope.Seq = genuine.Seq + 1
		r.store(envelope)
		acknowledged(t, envelope)
		r.waitProcessed(envelope.ID)
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, envelope.ID, gateShown(gate))
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.issueUpdated(stored, "in_progress", 2)
		r.store(own)
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		stream := forged(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		retried(t, onOther, stream)
		r.serveStoredHistory(stored)
		acknowledged(t, own)
		if root := r.recorded(stored); root.LastDispatchSeq > 2 {
			t.Fatalf("%s's recorded sequence after its own envelope of dispatch-%d = %d, want at most 2", stored, own.ID, root.LastDispatchSeq)
		}
		reads := r.board.idReadsOf(own.ID)
		underOther := slices.DeleteFunc(slices.Clone(reads), func(read liveDispatchIDRead) bool { return read.Issue != other })
		underStored := slices.DeleteFunc(slices.Clone(reads), func(read liveDispatchIDRead) bool { return read.Issue != stored })
		if len(underOther) == 0 || len(underStored) == 0 || len(underOther)+len(underStored) != len(reads) {
			t.Fatalf("the fake's reads of event %d = %v, want reads under the other root and under %s only", own.ID, reads, stored)
		}
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})

	t.Run("a missing event at a visible revision does no close work", requireAbsentEventDoesNoCloseWork)
	t.Run("a missing stop notification at a visible revision is dropped at once", func(t *testing.T) {
		proof := newLiveProofThrough(t, workflowConfig(t, r.cfg.NatsURLs[0]), r.js, true)
		requireMissingStopWarning(t, newBusRigOn(proof))
	})
}
