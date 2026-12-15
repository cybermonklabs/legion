package cistore

import (
	"bytes"
	"context"
	"encoding/json"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The heads the rows of this file write, three SHAs of the captured run's repository.
const (
	shaA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	shaB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	shaC = "cccccccccccccccccccccccccccccccccccccccc"
)

// runOn is the captured run, queued, on the head sha as its run n: each n is another check run of
// the head, so each is a change of the head's record.
func runOn(t *testing.T, sha string, n int) contracts.CIObservation {
	t.Helper()
	o := capturedRunAt(t, "queued")
	o.SHA = sha
	o.CheckRunID += uint64(n) * 100
	return o
}

// recordSetting records on in the rig's publishing state as a revision loop's start records it,
// and answers the state as it stands after.
func (r *revisionRig) recordSetting(t *testing.T, on bool) publishingState {
	t.Helper()
	state, err := r.store.recordSetting(testwait.Context(t), on)
	if err != nil {
		t.Fatalf("record the setting: %v", err)
	}
	return state
}

// publishing is the rig's publishing state as the stream's leader holds it.
func (r *revisionRig) publishing(t *testing.T) publishingState {
	t.Helper()
	entry, err := r.handle.GetFromLeader(testwait.Context(t), publishingKey)
	if err != nil {
		t.Fatalf("read the publishing state: %v", err)
	}
	var state publishingState
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatal(err)
	}
	return state
}

// sendHold holds a store's sends of one head before each reads the head to commit its first send
// (Store.sendHook): each held send is reported on entered, and none goes on until release.
type sendHold struct {
	entered chan struct{}
	release func()
}

// holdSends holds store's sends of head, none where head is the zero head. It sets the store's hook,
// so it runs before the store's revision loop starts.
func holdSends(store *Store, head cievidence.Head) *sendHold {
	released := make(chan struct{})
	var once sync.Once
	hold := &sendHold{entered: make(chan struct{}, 1), release: func() { once.Do(func() { close(released) }) }}
	if head == (cievidence.Head{}) {
		return hold
	}
	store.sendHook = func(ctx context.Context, sent cievidence.Head) {
		if sent != head {
			return
		}
		select {
		case hold.entered <- struct{}{}:
		default:
		}
		select {
		case <-released:
		case <-ctx.Done():
		}
	}
	return hold
}

// restart starts a revision loop with the setting on, on a store of the rig's buckets of its own as a
// process started again opens them, and answers the func that stops it and the hold of held's sends
// (holdSends).
func (r *revisionRig) restart(t *testing.T, on bool, held cievidence.Head) (func(), *sendHold) {
	t.Helper()
	store := r.reopen(t)
	hold := holdSends(store, held)
	_, stop := r.startLoop(t, store, RevisionLoopConfig{Revisions: r.js, Send: on})
	return stop, hold
}

// activate commits o through w with a loop whose setting is on, takes the revision from durable,
// waits until the head of o is activated and owes nothing, and stops the loop. It answers the
// publishing state.
func (r *revisionRig) activate(t *testing.T, w headWriter, durable jetstream.Consumer, o contracts.CIObservation) publishingState {
	t.Helper()
	stop, _ := r.restart(t, true, cievidence.Head{})
	w.change(t, r, o)
	r.receive(t, durable, 1)
	r.awaitSnapshot(t, evidenceHead(o), "the head activated, its revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
	stop()
	return r.publishing(t)
}

// headWriter is a writer of a head's evidence that a row commits its changes through: the listener's
// fold (Store.Record) or Dispatch's writer (Writer.RecordRuns), with the store whose head fence its
// change goes through.
type headWriter struct {
	name  string
	store func(r *revisionRig) *Store
	write func(ctx context.Context, r *revisionRig, o contracts.CIObservation) error
}

var headWriters = []headWriter{
	{name: "the listener fold", store: func(r *revisionRig) *Store { return r.store },
		write: func(ctx context.Context, r *revisionRig, o contracts.CIObservation) error {
			return r.store.Record(ctx, o)
		}},
	{name: "cistore.Writer", store: func(r *revisionRig) *Store { return r.writer.store },
		write: func(ctx context.Context, r *revisionRig, o contracts.CIObservation) error {
			_, err := r.writer.RecordRuns(ctx, []contracts.CIObservation{o})
			return err
		}},
}

// change commits o through w.
func (w headWriter) change(t *testing.T, r *revisionRig, o contracts.CIObservation) {
	t.Helper()
	if err := w.write(t.Context(), r, o); err != nil {
		t.Fatalf("the change of run %d on %s through %s: %v", o.CheckRunID, o.SHA, w.name, err)
	}
}

// staleOnce has store's next head snapshot decide under old, a read of the publishing state from
// before, and each later one under the state the stream's leader answers. It answers the number of
// snapshots read since.
func staleOnce(store *Store, old publishingState) *int {
	reads := new(int)
	store.publishingHook = func(state publishingState) publishingState {
		*reads++
		if *reads == 1 {
			return old
		}
		return state
	}
	return reads
}

// Activation is per head within the publishing epoch (D3, R4, R8): every row runs once through the
// listener's fold and once through cistore.Writer, on a real NATS server.
//
//   - Across the switch from off to on, head A freezes, publishes and is acknowledged while B's
//     sender is held before it commits: a change of B whose writer read the setting before the
//     switch, and one whose writer read it after, each join B's unsent revision, counted, since A's
//     publication activates nothing of B's. B's own first frozen send activates it and leaves
//     eligible_from where A's acknowledgement put it, and after it B's healthy changes join nothing.
//   - A head first written in an already-on epoch, its sender held before its first frozen commit,
//     owes one revision for four changes, three joins counted, and never more; once released, one
//     revision carries the four from the first change's sequence to the fourth's, with the whole
//     record, and the changes after it join nothing.
//   - A restart with the setting unchanged keeps the epoch and B's activation: two healthy changes
//     are two revisions.
//   - An activated head restarted with the setting off, with no head write between, joins three
//     changes into one revision, two joins counted, and nothing waits.
//   - On, off and on again: the second turn on starts a new epoch with no eligibility boundary, B is
//     not activated in it until its own first frozen send, joins until then, and joins nothing after.
//   - A writer whose read of the setting is from before the on-restart and B's own frozen send reads
//     again at B's newer epoch and joins nothing; and one whose read is from before the off-restart,
//     on, waits rather than join, and its next read joins.
func TestActivationIsPerHeadWithinThePublishingEpoch(t *testing.T) {
	for _, w := range headWriters {
		t.Run(w.name, func(t *testing.T) {
			t.Run("A publishes while B is not activated", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headA, headB := evidenceHead(runOn(t, shaA, 0)), evidenceHead(runOn(t, shaB, 0))
				stopOff, _ := r.restart(t, false, cievidence.Head{})
				off := r.publishing(t)
				w.change(t, r, runOn(t, shaA, 0))
				w.change(t, r, runOn(t, shaB, 0))
				b0 := r.snapshot(t, headB).source.Seq
				stopOff()

				stopOn, hold := r.restart(t, true, headB)
				on := r.publishing(t)
				if on.Epoch <= off.Epoch || on.Setting != settingOn {
					t.Fatalf("turning the setting on left %+v after %+v, want a new epoch", on, off)
				}
				if got := r.receive(t, durable, 1)[0].revision; got.Head() != headA {
					t.Fatalf("the stream took %s's revision first, want A's while B's sender is held", got.Head())
				}
				testwait.Receive(t, "B's held send", hold.entered)
				r.awaitSnapshot(t, headA, "A activated, its revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
				eligible := testwait.Until(t, "the eligibility boundary of A's acknowledgement", func() (time.Time, bool) {
					from := r.publishing(t).EligibleFrom
					return from, !from.IsZero()
				})

				// B's writer whose read of the setting is from before the switch, and then one whose
				// read is after it, each join B's unsent revision: A's publication activates nothing
				// of B's.
				staleOnce(w.store(r), off)
				w.change(t, r, runOn(t, shaB, 1))
				w.store(r).publishingHook = nil
				w.change(t, r, runOn(t, shaB, 2))
				snap := r.snapshot(t, headB)
				if owed := snap.owed(); snap.activated() || len(owed) != 1 || owed[0].LowestSeq != b0 || owed[0].Seq != snap.source.Seq ||
					snap.source.Ledger.Joined != 2 || snap.source.Ledger.Mode != modeJoining {
					t.Fatalf("B's changes after A's publication owe %+v with ledger %+v (activated %t), want them joined to B's unsent revision and counted", owed, snap.source.Ledger, snap.activated())
				}
				b2 := snap.source.Seq

				hold.release()
				got := r.receive(t, durable, 1)[0].revision
				if got.Head() != headB || got.LowestSeq != b0 || got.Seq != b2 || len(got.Record.CheckRuns) != 3 {
					t.Fatalf("B's revision is %s %d to %d with %d runs, want %d to %d carrying its three runs", got.Head(), got.LowestSeq, got.Seq, len(got.Record.CheckRuns), b0, b2)
				}
				r.awaitSnapshot(t, headB, "B activated, its revision marked", func(snap headSnapshot) bool {
					return snap.activated() && snap.sent.Activated == on.Epoch && len(snap.owed()) == 0
				})
				if state := r.publishing(t); !state.EligibleFrom.Equal(eligible) || state.Epoch != on.Epoch {
					t.Fatalf("B's activation moved the publishing state to %+v, want eligible from %s in epoch %d", state, eligible, on.Epoch)
				}
				stopOn()

				w.change(t, r, runOn(t, shaB, 3))
				b3 := r.snapshot(t, headB).source.Seq
				w.change(t, r, runOn(t, shaB, 4))
				snap = r.snapshot(t, headB)
				if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{b3, b3}) || owed[1].owedRange != (owedRange{snap.source.Seq, snap.source.Seq}) ||
					snap.source.Ledger.Joined != 2 || snap.source.Ledger.Mode != modeSending {
					t.Fatalf("two changes after B's first frozen send owe %+v with ledger %+v, want a revision each and no join", owed, snap.source.Ledger)
				}
			})

			t.Run("a new head of an already-on epoch, its sender held before its first frozen send", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headC := evidenceHead(runOn(t, shaC, 0))
				writes := watchHeadWrites(t, r.conn)
				stop, hold := r.restart(t, true, headC)
				var seqs []uint64
				for n := range 4 {
					w.change(t, r, runOn(t, shaC, n))
					seqs = append(seqs, r.snapshot(t, headC).source.Seq)
					if n == 0 {
						testwait.Receive(t, "C's held send", hold.entered)
					}
				}
				snap := r.snapshot(t, headC)
				if owed := snap.owed(); snap.activated() || len(owed) != 1 || owed[0].owedRange != (owedRange{seqs[0], seqs[3]}) ||
					snap.source.Ledger.Changes != 4 || snap.source.Ledger.Joined != 3 {
					t.Fatalf("four changes of a fresh head owe %+v with ledger %+v, want one revision of the four and three joins", owed, snap.source.Ledger)
				}
				for _, msg := range writes.ledgered() {
					if ledger := ledgerOf(t, msg); len(ledger.Owed) > 1 || ledger.Mode != modeJoining {
						t.Fatalf("the write %s (%s) of the fresh head says it owes %+v in mode %q, want one revision at most, joining", msg.Subject, ledger.Delta.Kind, ledger.Owed, ledger.Mode)
					}
				}

				hold.release()
				got := r.receive(t, durable, 1)[0].revision
				if got.LowestSeq != seqs[0] || got.Seq != seqs[3] || len(got.Record.CheckRuns) != 4 {
					t.Fatalf("the fresh head's revision covers %d to %d with %d runs, want %d to %d with the four", got.LowestSeq, got.Seq, len(got.Record.CheckRuns), seqs[0], seqs[3])
				}
				r.awaitSnapshot(t, headC, "C activated, its revision marked", func(snap headSnapshot) bool { return snap.activated() && len(snap.owed()) == 0 })
				stop()

				w.change(t, r, runOn(t, shaC, 4))
				fifth := r.snapshot(t, headC).source.Seq
				w.change(t, r, runOn(t, shaC, 5))
				snap = r.snapshot(t, headC)
				if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{fifth, fifth}) || owed[1].owedRange != (owedRange{snap.source.Seq, snap.source.Seq}) ||
					snap.source.Ledger.Joined != 3 {
					t.Fatalf("the changes after C's first frozen send owe %+v with ledger %+v, want a revision each and no join", owed, snap.source.Ledger)
				}
			})

			t.Run("an unchanged setting's restart keeps the epoch and the activation", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headB := evidenceHead(runOn(t, shaB, 0))
				on := r.activate(t, w, durable, runOn(t, shaB, 0))

				stop, hold := r.restart(t, true, headB)
				if again := r.publishing(t); again.Setting != on.Setting || again.Epoch != on.Epoch || !again.EligibleFrom.Equal(on.EligibleFrom) {
					t.Fatalf("a restart with the setting unchanged moved the publishing state from %+v to %+v", on, again)
				}
				if !r.snapshot(t, headB).activated() {
					t.Fatal("a restart with the setting unchanged forgot B's activation")
				}
				w.change(t, r, runOn(t, shaB, 1))
				b1 := r.snapshot(t, headB).source.Seq
				testwait.Receive(t, "B's held send", hold.entered)
				w.change(t, r, runOn(t, shaB, 2))
				snap := r.snapshot(t, headB)
				b2 := snap.source.Seq
				if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{b1, b1}) || owed[1].owedRange != (owedRange{b2, b2}) || snap.source.Ledger.Joined != 0 {
					t.Fatalf("two healthy changes after the restart owe %+v with ledger %+v, want a revision each", owed, snap.source.Ledger)
				}
				hold.release()
				got := r.receive(t, durable, 2)
				for i, want := range []uint64{b1, b2} {
					if got[i].revision.LowestSeq != want || got[i].revision.Seq != want {
						t.Fatalf("revision %d covers %d to %d, want the change %d alone", i, got[i].revision.LowestSeq, got[i].revision.Seq, want)
					}
				}
				stop()
			})

			t.Run("an activated head restarted with the setting off joins, and nothing waits", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headB := evidenceHead(runOn(t, shaB, 0))
				on := r.activate(t, w, durable, runOn(t, shaB, 0))
				before := r.snapshot(t, headB)

				stop, _ := r.restart(t, false, cievidence.Head{})
				if off := r.publishing(t); off.Setting != settingOff || off.Epoch != on.Epoch {
					t.Fatalf("turning the setting off left %+v, want off in epoch %d", off, on.Epoch)
				}
				if snap := r.snapshot(t, headB); snap.frontier != before.frontier || snap.activated() {
					t.Fatalf("the off restart wrote B's state (frontier %d, was %d) or left B activated (%t)", snap.frontier, before.frontier, snap.activated())
				}
				waited := false
				w.store(r).slotHook = func(cievidence.Head) { waited = true }
				var seqs []uint64
				for n := 1; n <= 3; n++ {
					w.change(t, r, runOn(t, shaB, n))
					seqs = append(seqs, r.snapshot(t, headB).source.Seq)
				}
				w.store(r).slotHook = nil
				snap := r.snapshot(t, headB)
				if owed := snap.owed(); waited || len(owed) != 1 || owed[0].owedRange != (owedRange{seqs[0], seqs[2]}) ||
					snap.source.Ledger.Joined != 2 || snap.source.Ledger.Mode != modeJoining || snap.source.Ledger.Setting != settingOff {
					t.Fatalf("three changes of the activated head while off owe %+v with ledger %+v (a change waited: %t), want one revision, two joins and no wait", owed, snap.source.Ledger, waited)
				}
				if last := r.streamLastSeq(t); last != 1 {
					t.Fatalf("the stream holds %d revisions, want the first alone while the setting is off", last)
				}
				stop()
			})

			t.Run("on, off and on again", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headB := evidenceHead(runOn(t, shaB, 0))
				first := r.activate(t, w, durable, runOn(t, shaB, 0))

				stopOff, _ := r.restart(t, false, cievidence.Head{})
				w.change(t, r, runOn(t, shaB, 1))
				b1 := r.snapshot(t, headB).source.Seq
				w.change(t, r, runOn(t, shaB, 2))
				stopOff()

				stopOn, hold := r.restart(t, true, headB)
				second := r.publishing(t)
				if second.Epoch <= first.Epoch || !second.EligibleFrom.IsZero() {
					t.Fatalf("turning the setting on again left %+v after epoch %d, want a new epoch with no eligibility boundary", second, first.Epoch)
				}
				testwait.Receive(t, "B's held send", hold.entered)
				if r.snapshot(t, headB).activated() {
					t.Fatal("B is activated in the new epoch before its own first frozen send in it")
				}
				w.change(t, r, runOn(t, shaB, 3))
				snap := r.snapshot(t, headB)
				b3 := snap.source.Seq
				if owed := snap.owed(); len(owed) != 1 || owed[0].owedRange != (owedRange{b1, b3}) || snap.source.Ledger.Joined != 2 || snap.source.Ledger.Mode != modeJoining {
					t.Fatalf("B's changes before its first frozen send in the new epoch owe %+v with ledger %+v, want one revision and two joins", owed, snap.source.Ledger)
				}
				hold.release()
				got := r.receive(t, durable, 1)[0].revision
				if got.LowestSeq != b1 || got.Seq != b3 || len(got.Record.CheckRuns) != 4 {
					t.Fatalf("B's revision covers %d to %d with %d runs, want %d to %d with B's four runs", got.LowestSeq, got.Seq, len(got.Record.CheckRuns), b1, b3)
				}
				r.awaitSnapshot(t, headB, "B activated in the new epoch", func(snap headSnapshot) bool {
					return snap.activated() && snap.sent.Activated == second.Epoch && len(snap.owed()) == 0
				})
				if state := r.publishing(t); state.EligibleFrom.IsZero() {
					t.Fatalf("the first acknowledgement of the new epoch left no eligibility boundary: %+v", state)
				}
				stopOn()

				w.change(t, r, runOn(t, shaB, 4))
				b4 := r.snapshot(t, headB).source.Seq
				w.change(t, r, runOn(t, shaB, 5))
				snap = r.snapshot(t, headB)
				if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{b4, b4}) || owed[1].owedRange != (owedRange{snap.source.Seq, snap.source.Seq}) ||
					snap.source.Ledger.Joined != 2 {
					t.Fatalf("two changes after B's first frozen send in the new epoch owe %+v with ledger %+v, want a revision each and no join", owed, snap.source.Ledger)
				}
			})

			t.Run("a writer's old read of the setting", func(t *testing.T) {
				r := newRevisionRig(t, evidenceBucketConfig())
				r.makeStream(t, nil)
				durable := r.durable(t)
				headB := evidenceHead(runOn(t, shaB, 0))
				stopOff, _ := r.restart(t, false, cievidence.Head{})
				off := r.publishing(t)
				stopOff()
				on := r.activate(t, w, durable, runOn(t, shaB, 1))
				w.change(t, r, runOn(t, shaB, 2))
				b2 := r.snapshot(t, headB).source.Seq

				// An off read from before the on-restart and B's frozen send: B's state names the newer
				// epoch, so the writer reads again, finds B activated, and joins nothing.
				reads := staleOnce(w.store(r), off)
				w.change(t, r, runOn(t, shaB, 3))
				w.store(r).publishingHook = nil
				snap := r.snapshot(t, headB)
				b3 := snap.source.Seq
				if owed := snap.owed(); *reads < 2 || len(owed) != 2 || owed[0].owedRange != (owedRange{b2, b2}) || owed[1].owedRange != (owedRange{b3, b3}) ||
					snap.source.Ledger.Joined != 0 || snap.source.Ledger.Epoch != on.Epoch {
					t.Fatalf("a change under an off read of epoch %d owes %+v with ledger %+v after %d reads, want it read again at epoch %d and joined to nothing",
						off.Epoch, owed, snap.source.Ledger, *reads, on.Epoch)
				}

				// An on read from before the off-restart: B counts as activated under it, so the change
				// waits for a slot rather than join, and its next read, off, joins it.
				stop, _ := r.restart(t, false, cievidence.Head{})
				waited := false
				w.store(r).slotHook = func(cievidence.Head) { waited = true }
				reads = staleOnce(w.store(r), on)
				w.change(t, r, runOn(t, shaB, 4))
				w.store(r).publishingHook, w.store(r).slotHook = nil, nil
				snap = r.snapshot(t, headB)
				if owed := snap.owed(); !waited || *reads < 2 || len(owed) != 2 || owed[0].owedRange != (owedRange{b2, b2}) || owed[1].owedRange != (owedRange{b3, snap.source.Seq}) ||
					snap.source.Ledger.Joined != 1 {
					t.Fatalf("a change under an old on read owes %+v with ledger %+v (waited %t, %d reads), want it to wait, then join the unsent revision", owed, snap.source.Ledger, waited, *reads)
				}
				stop()
			})
		})
	}
}

// After a failed send of the queued state, while the stream refuses across the changes in progress
// and completed, those changes join one revision and are counted (R4). The failed send was the
// head's first frozen send of the epoch, so the head is activated, and the joins are the failed-send
// rule's. The queued revision stays owed with the text its send carried. The in-progress change
// starts the second revision, and the completed change joins it, counted once, carrying the head's
// whole record as it stands. No write of the head says it owes a third. Once the stream takes
// revisions, the queued revision's send again carries its first text, then one revision carries the
// completed check, with the in-progress change's sequence as its lowest and the completed change's as
// its own.
func TestTheChangesAfterAFailedSendJoinOneRevisionAndAreCounted(t *testing.T) {
	fake := standingFake()
	r := newRevisionRig(t, evidenceBucketConfig())
	durable, free := r.fillStream(t)
	writes := watchHeadWrites(t, r.conn)
	r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
	o := capturedRunAt(t, "queued")
	head := evidenceHead(o)
	observeEvidence(t, r.store, o)
	failed := assertOwedAfterAFailure(t, r, head, failFullStream)
	if !r.snapshot(t, head).activated() {
		t.Fatal("the failed first send did not activate the head: the test would not exercise the failed-send rule")
	}
	observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
	progress := r.snapshot(t, head).source.Seq
	observeEvidence(t, r.store, capturedRunAt(t, "completed"))
	snap := r.snapshot(t, head)
	completed := snap.source.Seq
	if owed := snap.owed(); len(owed) != 2 || !owed[0].kept || owed[0].Seq != failed.seq || !bytes.Equal(snap.source.Kept.Text, failed.text) ||
		owed[1].owedRange != (owedRange{progress, completed}) || snap.source.Ledger.Changes != 3 || snap.source.Ledger.Joined != 1 || snap.source.Ledger.Mode != modeJoining {
		t.Fatalf("the changes after the failed send owe %+v with ledger %+v, want the failed revision kept with its text and one revision from %d to %d, one join counted",
			owed, snap.source.Ledger, progress, completed)
	}
	if runs := snap.source.revision().Record.CheckRuns; len(runs) != 1 || runs[0].Status != cievidence.RunCompleted {
		t.Fatalf("the joined revision carries %+v, want the head's record as it stands, its run completed", runs)
	}
	assertNoHeadOwesAThird(t, r.evidence, writes)

	free()
	stream, err := r.js.Stream(t.Context(), cievidence.RevisionsStream)
	if err != nil {
		t.Fatal(err)
	}
	config := stream.CachedInfo().Config
	config.MaxMsgs = -1
	if _, err := r.js.UpdateStream(t.Context(), config); err != nil {
		t.Fatalf("let the stream take every revision: %v", err)
	}
	fake.AwaitArmedAt(t, "the failed send's wait", fake.Now().Add(revisionRetry.Wait(0)))
	fake.Advance(revisionRetry.Wait(0))
	got := r.receive(t, durable, 2)
	if got[0].revision.Seq != failed.seq || !bytes.Equal(got[0].Data, failed.text) {
		t.Fatalf("the send again carried %d with %d bytes, want the failed revision %d with its first text", got[0].revision.Seq, len(got[0].Data), failed.seq)
	}
	joined := got[1].revision
	if joined.LowestSeq != progress || joined.Seq != completed || len(joined.Record.CheckRuns) != 1 || joined.Record.CheckRuns[0].Status != cievidence.RunCompleted {
		t.Fatalf("the joined revision covers %d to %d carrying %+v, want %d to %d with the completed check", joined.LowestSeq, joined.Seq, joined.Record.CheckRuns, progress, completed)
	}
	final := r.awaitSnapshot(t, head, "both revisions marked", func(snap headSnapshot) bool { return len(snap.owed()) == 0 })
	if ledger := final.ledger(); ledger.Changes != 3 || ledger.Joined != 1 {
		t.Fatalf("the head's ledger counts %d changes and %d joined, want 3 and 1", ledger.Changes, ledger.Joined)
	}
	assertNoHeadOwesAThird(t, r.evidence, writes)
}

// While ENVOY_CI_REVISIONS is absent or off, nothing is published and each head's changes join one
// owed revision carrying the head's whole record as it stands, the joined changes counted (R8, D3).
// One start has the setting absent and the next has it off; head A's changes go through the
// listener's fold, head B's through cistore.Writer. A head that owes none owes one revision, and its
// later changes join it; no write of either head says it owes more. Each start's hourly line names
// the setting off, counts the changes and the joined changes, and names the revisions owed at its
// end, one for each head. After a restart with the setting on, each owed revision is published, its
// lowest covered sequence its first carried change and its sequence its last, with every run.
func TestTheSettingOffJoinsEachHeadsChangesIntoOneOwedRevision(t *testing.T) {
	r := newRevisionRig(t, evidenceBucketConfig())
	r.makeStream(t, nil)
	durable := r.durable(t)
	writes := watchHeadWrites(t, r.conn)
	fold, writer := headWriters[0], headWriters[1]
	headA, headB := evidenceHead(runOn(t, shaA, 0)), evidenceHead(runOn(t, shaB, 0))
	first := map[cievidence.Head]uint64{}
	changes := map[cievidence.Head]int{}
	change := func(w headWriter, sha string) {
		head := evidenceHead(runOn(t, sha, 0))
		w.change(t, r, runOn(t, sha, changes[head]))
		if changes[head] == 0 {
			first[head] = r.snapshot(t, head).source.Seq
		}
		changes[head]++
	}

	for i, value := range []string{"", "off"} {
		on, err := CIRevisionsSetting(value)
		if err != nil || on {
			t.Fatalf("CIRevisionsSetting(%q) = %v, %v; want off", value, on, err)
		}
		a := r.startAccounted(t, r.reopen(t), RevisionLoopConfig{Revisions: r.js, Send: on})
		if state := r.publishing(t); state.Setting != settingOff {
			t.Fatalf("a start with %q recorded %+v, want the setting off", value, state)
		}
		change(fold, shaA)
		change(fold, shaA)
		change(writer, shaB)
		change(writer, shaB)
		// The first start's heads owe none before it, so each first change starts a revision and
		// the second joins it; the second start's changes all join the revisions owed.
		joined, owedStart := int64(2), int64(0)
		if i == 1 {
			joined, owedStart = 4, 2
		}
		line := a.endHour(t)[repoOf(runOn(t, shaA, 0))]
		if line["setting"] != settingOff || num(line, "changes") != 4 || num(line, "joined") != joined || num(line, "owed_start") != owedStart ||
			num(line, "owed_end") != 2 || published(line) != 0 || line["complete"] != true || !balanced(line) {
			t.Fatalf("the hourly line of the start with %q is %v, want the setting off, four changes, %d joined, %d owed at its start and two at its end",
				value, line, joined, owedStart)
		}
		a.stop()
	}
	if last := r.streamLastSeq(t); last != 0 {
		t.Fatalf("the stream holds %d revisions, want none while the setting is off", last)
	}
	owed := map[cievidence.Head]owedRange{}
	for _, head := range []cievidence.Head{headA, headB} {
		snap := r.snapshot(t, head)
		ranges := snap.owed()
		if len(ranges) != 1 || ranges[0].owedRange != (owedRange{first[head], snap.source.Seq}) || snap.source.Ledger.Changes != uint64(changes[head]) ||
			snap.source.Ledger.Joined != uint64(changes[head]-1) || snap.source.Ledger.Setting != settingOff || snap.source.Ledger.Mode != modeJoining {
			t.Fatalf("%s owes %+v with ledger %+v after %d changes while off, want one revision of them all, every change after the first joined", head, ranges, snap.source.Ledger, changes[head])
		}
		if runs := snap.source.revision().Record.CheckRuns; len(runs) != changes[head] {
			t.Fatalf("%s's owed revision carries %d runs, want its whole record of %d", head, len(runs), changes[head])
		}
		owed[head] = ranges[0].owedRange
	}
	for _, msg := range writes.ledgered() {
		if ledger := ledgerOf(t, msg); len(ledger.Owed) > 1 {
			t.Fatalf("the write %s says its head owes %+v while the setting is off, want one revision", msg.Subject, ledger.Owed)
		}
	}

	r.restart(t, true, cievidence.Head{})
	for _, got := range r.receive(t, durable, 2) {
		head := got.revision.Head()
		if want, ok := owed[head]; !ok || got.revision.LowestSeq != want.LowestSeq || got.revision.Seq != want.Seq || len(got.revision.Record.CheckRuns) != changes[head] {
			t.Fatalf("published %s %d to %d with %d runs, want its owed revision %+v with %d runs", head, got.revision.LowestSeq, got.revision.Seq, len(got.revision.Record.CheckRuns), want, changes[head])
		}
		delete(owed, head)
	}
}

// A restart with the setting off keeps each revision a head owes, at most two, and rewrites none
// (R8, D3, "Setting off at restart"). The restart itself writes no head. A head owing a revision whose
// send failed and a second that collects later changes keeps both, the first with the text its send
// carried, and its later changes join the second, counted. A head owing two revisions whose sends
// never started keeps both, and its later changes join only the last eligible unsent one. No head owes
// a third, and after a restart with the setting on each head's revisions are published in the order
// of their sequence, each with the text it owed. A loop whose setting is off keeps the publishing
// state from the bucket's age, as no lease holder does then.
func TestTurningTheSettingOffKeepsTheRevisionsAHeadOwes(t *testing.T) {
	t.Run("a failed revision and a collecting one", func(t *testing.T) {
		fake := standingFake()
		r := newRevisionRig(t, evidenceBucketConfig())
		durable, free := r.fillStream(t)
		writes := watchHeadWrites(t, r.conn)
		_, stop := r.startLoop(t, r.store, RevisionLoopConfig{Revisions: r.js, Send: true, Clock: fake})
		o := capturedRunAt(t, "queued")
		head := evidenceHead(o)
		observeEvidence(t, r.store, o)
		failed := assertOwedAfterAFailure(t, r, head, failFullStream)
		observeEvidence(t, r.store, capturedRunAt(t, "in_progress"))
		collecting := r.snapshot(t, head).source.Seq
		observeEvidence(t, r.store, capturedRunAt(t, "completed"))
		before := r.snapshot(t, head)
		if owed := before.owed(); len(owed) != 2 || owed[1].LowestSeq != collecting || before.source.Ledger.Joined != 1 {
			t.Fatalf("the head owes %+v with ledger %+v, want the failed revision and a second that collected a join", owed, before.source.Ledger)
		}
		stop()

		stopOff, _ := r.restart(t, false, cievidence.Head{})
		if after := r.snapshot(t, head); after.frontier != before.frontier {
			t.Fatalf("the off restart wrote the head (frontier %d, was %d)", after.frontier, before.frontier)
		}
		for n := 1; n <= 2; n++ {
			later := capturedRunAt(t, "queued")
			later.CheckRunID += uint64(n) * 100
			observeEvidence(t, r.store, later)
		}
		snap := r.snapshot(t, head)
		if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{failed.seq, failed.seq}) || !bytes.Equal(snap.source.Kept.Text, failed.text) ||
			owed[1].owedRange != (owedRange{collecting, snap.source.Seq}) || snap.source.Ledger.Joined != 3 || snap.source.Ledger.Changes != 5 {
			t.Fatalf("the later changes while off owe %+v with ledger %+v, want the failed revision as it was and the second collecting them, three joins", owed, snap.source.Ledger)
		}
		assertNoHeadOwesAThird(t, r.evidence, writes)
		stopOff()

		free()
		stream, err := r.js.Stream(t.Context(), cievidence.RevisionsStream)
		if err != nil {
			t.Fatal(err)
		}
		config := stream.CachedInfo().Config
		config.MaxMsgs = -1
		if _, err := r.js.UpdateStream(t.Context(), config); err != nil {
			t.Fatalf("let the stream take every revision: %v", err)
		}
		r.restart(t, true, cievidence.Head{})
		got := r.receive(t, durable, 2)
		if got[0].revision.Seq != failed.seq || !bytes.Equal(got[0].Data, failed.text) ||
			got[1].revision.LowestSeq != collecting || got[1].revision.Seq != snap.source.Seq || len(got[1].revision.Record.CheckRuns) != 3 {
			t.Fatalf("published %d then %d to %d, want the failed revision %d with its first text, then %d to %d with the three runs",
				got[0].revision.Seq, got[1].revision.LowestSeq, got[1].revision.Seq, failed.seq, collecting, snap.source.Seq)
		}
	})

	t.Run("two revisions whose sends never started", func(t *testing.T) {
		r := newRevisionRig(t, evidenceBucketConfig())
		r.makeStream(t, nil)
		durable := r.durable(t)
		writes := watchHeadWrites(t, r.conn)
		fold := headWriters[0]
		head := evidenceHead(runOn(t, shaB, 0))
		r.activate(t, fold, durable, runOn(t, shaB, 0))
		fold.change(t, r, runOn(t, shaB, 1))
		second := r.snapshot(t, head).source.Seq
		fold.change(t, r, runOn(t, shaB, 2))
		before := r.snapshot(t, head)
		third := before.source.Seq
		if owed := before.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{second, second}) || owed[1].owedRange != (owedRange{third, third}) {
			t.Fatalf("the activated head owes %+v, want two revisions whose sends never started", owed)
		}

		stopOff, _ := r.restart(t, false, cievidence.Head{})
		if after := r.snapshot(t, head); after.frontier != before.frontier || len(after.owed()) != 2 || after.source.Ledger.Joined != before.source.Ledger.Joined {
			t.Fatalf("the off restart wrote the head or merged its revisions: %+v, was %+v", after.source.Ledger, before.source.Ledger)
		}
		fold.change(t, r, runOn(t, shaB, 3))
		fold.change(t, r, runOn(t, shaB, 4))
		snap := r.snapshot(t, head)
		if owed := snap.owed(); len(owed) != 2 || owed[0].owedRange != (owedRange{second, second}) || !bytes.Equal(snap.source.Kept.Text, before.source.Kept.Text) ||
			owed[1].owedRange != (owedRange{third, snap.source.Seq}) || snap.source.Ledger.Joined != 2 {
			t.Fatalf("the later changes while off owe %+v with ledger %+v, want the kept revision as it was and the last one collecting both", owed, snap.source.Ledger)
		}
		assertNoHeadOwesAThird(t, r.evidence, writes)
		stopOff()

		r.restart(t, true, cievidence.Head{})
		got := r.receive(t, durable, 2)
		if got[0].revision.Seq != second || !bytes.Equal(got[0].Data, before.source.Kept.Text) ||
			got[1].revision.LowestSeq != third || got[1].revision.Seq != snap.source.Seq || len(got[1].revision.Record.CheckRuns) != 5 {
			t.Fatalf("published %d then %d to %d, want the kept revision %d with its text, then %d to %d with the head's five runs",
				got[0].revision.Seq, got[1].revision.LowestSeq, got[1].revision.Seq, second, third, snap.source.Seq)
		}
	})

	t.Run("an off loop keeps the publishing state from the bucket's age", func(t *testing.T) {
		fake := clocktest.New(time.Now())
		r := newRevisionRig(t, evidenceBucketConfig())
		r.startLoop(t, r.reopen(t), RevisionLoopConfig{Clock: fake})
		recorded, err := r.handle.GetFromLeader(testwait.Context(t), publishingKey)
		if err != nil {
			t.Fatal(err)
		}
		fake.AwaitArmedAt(t, "the off loop's check of the publishing state", fake.Now().Add(publishingCheck))
		fake.Advance(publishingRefresh + publishingCheck)
		refreshed := testwait.Until(t, "the publishing state written again", func() (natsgo.KeyValueEntry, bool) {
			entry, err := r.handle.GetFromLeader(testwait.Context(t), publishingKey)
			return entry, err == nil && entry.Revision() > recorded.Revision()
		})
		if !bytes.Equal(refreshed.Value(), recorded.Value()) {
			t.Fatalf("the off loop wrote the publishing state %s, want it unchanged, %s", refreshed.Value(), recorded.Value())
		}
	})
}
