package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// processedAs says whether processed_events holds id under source.
func (r *busRig) processedAs(source, id string) bool {
	r.t.Helper()
	var taken bool
	if err := r.st.Pool().QueryRow(context.Background(), "select exists(select 1 from processed_events where source = $1 and event_id = $2)",
		source, id).Scan(&taken); err != nil {
		r.t.Fatalf("read the processed event %s %s: %v", source, id, err)
	}
	return taken
}

// mark writes id under source to processed_events, as an earlier delivery or catch-up left it.
func (r *busRig) mark(source, id string) {
	r.t.Helper()
	r.seed("the mark "+source+" "+id, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.records.MarkProcessed(ctx, tx, source, id)
		return err
	})
}

// position is the stream sequence the daemon's Dispatch consumer has recorded as applied
// (consumer_positions), 0 for none.
func (r *busRig) position() uint64 {
	r.t.Helper()
	var seq int64
	if err := r.st.Pool().QueryRow(context.Background(), "select coalesce(max(stream_seq), 0) from consumer_positions where consumer = $1",
		"legion-go-"+r.cfg.Project+"-dispatch").Scan(&seq); err != nil {
		r.t.Fatalf("read the Dispatch consumer's position: %v", err)
	}
	return uint64(seq)
}

// catchUpMark is the catch-up's own mark of the event at seq of key's generation.
func catchUpMark(key string, generation uint64, seq int64) string {
	return fmt.Sprintf("awaiting-catch-up:event:%s:%d:%d", key, generation, seq)
}

// showApproved shows artifact approved by the person at version, its latest.
func (r *busRig) showApproved(artifact string, version int) {
	r.board.approvals.showBody(artifact, artifactShown("", reviewShown("approved", version, version, busPerson, "person", nil, 5, time.Now().UTC())))
}

// caughtUpRoot records key handed its work at Dispatch's sequence 6 (its catch-up cursor), in
// phase at with waiting, gated where gate is given, and has the fake serve its event log at
// lastSeq.
func (r *busRig) caughtUpRoot(key string, at phase.Phase, generation uint64, waiting *record.Awaiting, lastSeq int64, gates ...record.DesignGate) {
	r.t.Helper()
	root := r.rootAt(key, at)
	root.Generation, root.Awaiting, root.LastDispatchSeq = generation, waiting, 6
	r.seedRoot(root, gates...)
	r.seed("the handout of "+key, func(ctx context.Context, tx pgx.Tx) error { return r.records.StartHandout(ctx, tx, key) })
	r.board.feed(key, lastSeq)
}

// A live delivery of an event that the boot's catch-up already applied is a duplicate, with no
// read of Dispatch (dispatch://INFRA-6845 D-19): the catch-up marks the event's Dispatch id beside
// its own mark, for a fact the live path applies with no preparation. On the test bus, against the
// fake Dispatch's event log: the catch-up applies a person's answer of the ask a root waits on and
// marks both `awaiting-catch-up:event:<key>:<generation>:<seq>` and `dispatch-<id>`; the answer's
// envelope then makes no read, writes the duplicate line, records the stream position, and leaves
// the root as the catch-up left it. A catch-up that meets `dispatch-<id>` marked already, by the
// live delivery that came first or by an earlier generation of the same root, applies the event
// under its own row and commits. The deploy edge: a store holding the old release's mark alone,
// the root's cursor past it, reads the envelope back once, changes nothing and records the
// position. And the race of a person's handover: a labelled root waits at boot while Dispatch
// shows a person parked it and then approved its spec; the catch-up applies the approval with no
// `dispatch-<id>` mark, since the live path prepares an approval; the park's envelope and then
// the approval's come on the bus while the fake holds every status write, the approval takes one
// read, and once the writes are released one `todo` write for the root reaches the fake.
//
// The live delivery that comes first in the second row, and the earlier generation of the third,
// are stood for by the processed_events rows they leave, written before the boot.
func TestALiveEventTheCatchUpAppliedIsADuplicateWithNoRead(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	caught, live, later, deployed, raced := r.key(1), r.key(2), r.key(3), r.key(4), r.key(5)

	// 1. A root waiting on its question, whose person's answer at 9 the catch-up applies.
	r.caughtUpRoot(caught, phase.AwaitingPerson, 1, &record.Awaiting{Ask: "ask-" + caught, Since: record.EventMark{Seq: 6}}, 9)
	r.seed("the ask of "+caught, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutRootAsk(ctx, tx, record.RootAsk{Issue: caught, Ask: "ask-" + caught, Kind: record.AskQuestion, Open: true, Seq: 6,
			WaitingOn: "human", WaitingOnSeq: 6, ByTree: true})
	})
	answer := r.askAnswered(caught, "ask-"+caught, 9, busPerson)
	r.store(answer)

	// 2 and 3. Roots whose gates opened, so the catch-up reads them, each with an answer at 9 in
	// its window whose dispatch-<id> is marked already: by the live delivery, and by the catch-up
	// of the root's first generation.
	opened := func(key string) record.DesignGate {
		r.showApproved("spec-"+key, 1)
		return record.DesignGate{Step: record.DesignStepSpec, ArtifactID: "spec-" + key, LatestVersion: 1, ApprovedVersion: new(1),
			ApprovedMark: record.EventMark{Seq: 5}, EverOpened: true}
	}
	r.caughtUpRoot(live, phase.Admitted, 1, nil, 9, opened(live))
	liveAnswer := r.askAnswered(live, "ask-"+live, 9, busPerson)
	r.store(liveAnswer)
	r.mark("dispatch", fmt.Sprintf("dispatch-%d", liveAnswer.ID))
	r.caughtUpRoot(later, phase.Admitted, 2, nil, 9, opened(later))
	laterAnswer := r.askAnswered(later, "ask-"+later, 9, busPerson)
	r.store(laterAnswer)
	r.mark("daemon", catchUpMark(later, 1, 9))
	r.mark("dispatch", fmt.Sprintf("dispatch-%d", laterAnswer.ID))

	// 4. The old release's mark alone, and the root's cursor past it.
	r.caughtUpRoot(deployed, phase.Admitted, 1, nil, 9)
	deployedAnswer := r.askAnswered(deployed, "ask-"+deployed, 9, busPerson)
	r.store(deployedAnswer)
	r.mark("daemon", catchUpMark(deployed, 1, 9))
	r.seed("the cursor of "+deployed, func(ctx context.Context, tx pgx.Tx) error { return r.records.SetCaughtUp(ctx, tx, deployed, 9) })

	// 5. A labelled root waiting on its gate, which Dispatch shows the person parked at 9 and then
	// approved at 10.
	r.showDraft("spec-"+raced, 1)
	r.caughtUpRoot(raced, phase.AwaitingPerson, 1, &record.Awaiting{GateVersion: 1, Artifact: "spec-" + raced, Since: record.EventMark{Seq: 6}}, 10,
		record.DesignGate{Step: record.DesignStepSpec, ArtifactID: "spec-" + raced, LatestVersion: 1})
	r.board.placeParked(raced, "backlog", "spec-"+raced)
	park := r.issueUpdated(raced, "backlog", 9)
	approval := r.approval(raced, "spec-"+raced, 1, 10, busPerson)
	r.store(park)
	r.store(approval)

	r.boot()

	t.Run("the catch-up's answer, delivered live, is a duplicate with no read", func(t *testing.T) {
		testwait.Eventually(t, "the catch-up's mark of "+caught+"'s answer", func() bool { return r.processedAs("daemon", catchUpMark(caught, 1, 9)) })
		if id := fmt.Sprintf("dispatch-%d", answer.ID); !r.processedAs("dispatch", id) {
			t.Fatalf("processed_events holds no (dispatch, %s) beside the catch-up's own mark, want both: the live path applies the answer with no preparation", id)
		}
		before := r.recorded(caught)
		seq := r.publish(answer)
		r.handled(seq)
		if reads := r.board.idReadsOf(answer.ID); len(reads) != 0 {
			t.Fatalf("the fake's reads of event %d = %v, want none for a duplicate", answer.ID, reads)
		}
		if lines := r.lines("an intake fact was delivered again and dropped as already applied", map[string]any{"event_id": fmt.Sprintf("dispatch-%d", answer.ID)}); len(lines) != 1 {
			t.Fatalf("duplicate lines of dispatch-%d = %v, want one", answer.ID, lines)
		}
		if position := r.position(); position < seq {
			t.Fatalf("the Dispatch consumer's position = %d, want it at the duplicate's stream message %d or past it", position, seq)
		}
		if after := r.recorded(caught); after.Phase != before.Phase || after.LastDispatchSeq != before.LastDispatchSeq || waitShown(after) != waitShown(before) {
			t.Fatalf("%s after the duplicate = %s at %d, want it as the catch-up left it, %s at %d", caught, waitShown(after), after.LastDispatchSeq,
				waitShown(before), before.LastDispatchSeq)
		}
	})

	t.Run("a catch-up after the live delivery applies under its own row", func(t *testing.T) {
		testwait.Eventually(t, "the catch-up's mark of "+live+"'s answer", func() bool { return r.processedAs("daemon", catchUpMark(live, 1, 9)) })
	})

	t.Run("a later generation's catch-up applies under its own row", func(t *testing.T) {
		testwait.Eventually(t, "the second generation's catch-up mark of "+later+"'s answer", func() bool {
			return r.processedAs("daemon", catchUpMark(later, 2, 9))
		})
	})

	t.Run("the deploy edge: the old release's mark alone", func(t *testing.T) {
		before := r.recorded(deployed)
		seq := r.publish(deployedAnswer)
		r.handled(seq)
		if reads := r.board.idReadsOf(deployedAnswer.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one: the old release's mark names no Dispatch id", deployedAnswer.ID, reads)
		}
		if after := r.recorded(deployed); after.Phase != before.Phase || after.LastDispatchSeq != before.LastDispatchSeq || waitShown(after) != waitShown(before) {
			t.Fatalf("%s after the envelope = %s at %d, want it unchanged, %s at %d", deployed, waitShown(after), after.LastDispatchSeq, waitShown(before),
				before.LastDispatchSeq)
		}
		if position := r.position(); position < seq {
			t.Fatalf("the Dispatch consumer's position = %d, want it at stream message %d or past it", position, seq)
		}
	})

	t.Run("the race of a person's handover", func(t *testing.T) {
		testwait.Eventually(t, "the catch-up's mark of "+raced+"'s approval", func() bool { return r.processedAs("daemon", catchUpMark(raced, 1, 10)) })
		if id := fmt.Sprintf("dispatch-%d", approval.ID); r.processedAs("dispatch", id) {
			t.Fatalf("processed_events holds (dispatch, %s), want none: the live path prepares a person's approval, so the catch-up leaves it unmarked", id)
		}
		release := r.board.holdWrites()
		r.applied(park)
		r.handled(r.publish(approval))
		if reads := r.board.idReadsOf(approval.ID); len(reads) != 1 {
			t.Fatalf("the fake's reads of event %d = %v, want one: the approval's live delivery takes its read", approval.ID, reads)
		}
		release()
		r.waitDelivered(raced)
		if got := r.todoWrites(raced); got != 1 {
			t.Fatalf("todo writes of %s = %d, want one: the person's handover", raced, got)
		}
	})
}
