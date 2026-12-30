package daemon

import (
	"net/http"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	faults := newBusReadFaults(r)
	approved, asked, sequenced, copied := r.key(1), r.key(2), r.key(3), r.key(4)
	stored, other, lookedUp, paged := r.key(5), r.key(6), r.key(7), r.key(8)
	gated := []string{approved, sequenced, copied, stored, other, lookedUp, paged}
	for _, key := range gated {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.waitingOnAsk(asked, "ask-"+asked)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, gated...)
	for _, key := range gated {
		r.board.holdDocument("spec-" + key)
	}

	forged := func(t *testing.T, delivered busEvent) {
		t.Helper()
		r.handled(r.publish(delivered))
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
	stoppedAt := func(t *testing.T, stop busEvent) {
		t.Helper()
		if root := r.recorded(stop.Key); root.LastDispatchSeq != stop.Seq || root.StoppedBy != stop.Key {
			t.Fatalf("%s after dispatch-%d settled = sequence %d stopped by %q, want %d and stopped by itself",
				stop.Key, stop.ID, root.LastDispatchSeq, root.StoppedBy, stop.Seq)
		}
	}
	retried := func(t *testing.T, stop busEvent, read busRead) {
		t.Helper()
		faults.fail(stop.Key, read, 1)
		r.handled(r.publish(stop))
		if failed := faults.failures(stop.Key, read); failed != 1 {
			t.Fatalf("the stand-in failed %d %s reads of %s, want the one it was set to fail", failed, read, stop.Key)
		}
		stoppedAt(t, stop)
		if lines := r.notStoredLines(dispatchSubject(stop.Key, stop.Type), stop.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming dispatch-%d = %v, want none: Dispatch stores it and its failed %s read was transient", stop.ID, lines, read)
		}
	}

	t.Run("an artifact.approved naming a person", func(t *testing.T) {
		r.board.feed(approved, 1)
		delivered := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		forged(t, delivered)
		if gate := r.gate(approved); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no approval of id %d", approved, gateShown(gate), delivered.ID)
		}
		dropped(t, delivered)
	})

	t.Run("an ask.answered naming a person", func(t *testing.T) {
		r.board.feed(asked, 1)
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		forged(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
		dropped(t, delivered)
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		r.board.feed(sequenced, 1)
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		forged(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
		dropped(t, delivered)
		r.board.show(sequenced, "backlog")
		next := r.storeNext(sequenced, func(seq int64) busEvent { return r.issueUpdated(sequenced, "backlog", seq) })
		r.handled(r.publish(next))
		stoppedAt(t, next)
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		r.board.feed(copied, 1)
		genuine := r.storeNext(copied, func(seq int64) busEvent { return r.approval(copied, "spec-"+copied, 1, seq, busPerson) })
		forgery := genuine
		forgery.ID = r.freshID()
		forged(t, forgery)
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no event of id %d", copied, gateShown(gate), forgery.ID)
		}
		dropped(t, forgery)
		kept := r.storeNext(copied, func(seq int64) busEvent {
			kept := forgery
			kept.Seq = seq
			return kept
		})
		r.handled(r.publish(kept))
		if gate := r.gate(copied); !record.GateOpen(gate) {
			t.Fatalf("the spec step of %s after the real envelope of dispatch-%d = %s, want it open", copied, forgery.ID, gateShown(gate))
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		r.board.feed(stored, 1)
		r.board.feed(other, 1)
		r.board.show(stored, "backlog")
		own := r.storeNext(stored, func(seq int64) busEvent { return r.issueUpdated(stored, "backlog", seq) })
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		forged(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		dropped(t, onOther)
		r.handled(r.publish(own))
		stoppedAt(t, own)
		if reads := r.board.idReadsOf(own.ID); len(reads) != 2 || reads[1] != (liveDispatchIDRead{Issue: stored, ID: own.ID}) {
			t.Fatalf("the fake's reads of event %d = %v, want the other root's and then %s's", own.ID, reads, stored)
		}
		if lines := r.notStoredLines(dispatchSubject(stored, own.Type), own.ID); len(lines) != 0 {
			t.Fatalf("the drop lines naming %s's own envelope = %v, want none", stored, lines)
		}
	})

	t.Run("a stored stop whose first read by its id fails", func(t *testing.T) {
		r.board.feed(lookedUp, 1)
		r.board.show(lookedUp, "backlog")
		stop := r.storeNext(lookedUp, func(seq int64) busEvent { return r.issueUpdated(lookedUp, "backlog", seq) })
		retried(t, stop, busIDLookup)
	})

	t.Run("a stored stop whose first read of the history before it fails", func(t *testing.T) {
		r.board.feed(paged, 1)
		r.storeNext(paged, func(seq int64) busEvent {
			return r.issueUpdated(paged, "in_progress", seq).with(map[string]any{"changed": []string{"title"}})
		})
		r.board.show(paged, "backlog")
		stop := r.storeNext(paged, func(seq int64) busEvent { return r.issueUpdated(paged, "backlog", seq) })
		retried(t, stop, busHistoryRead)
	})
}

type busRead string

const (
	busIDLookup    busRead = "id lookup"
	busHistoryRead busRead = "history"
)

type busReadFault struct {
	issue string
	read  busRead
}

type busReadFaults struct {
	mu      sync.Mutex
	pending map[busReadFault]int
	failed  map[busReadFault]int
}

func newBusReadFaults(r *busRig) *busReadFaults {
	faults := &busReadFaults{pending: map[busReadFault]int{}, failed: map[busReadFault]int{}}
	cutoverBoard(r, faults.serve)
	return faults
}

func (f *busReadFaults) fail(issue string, read busRead, times int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pending[busReadFault{issue: issue, read: read}] += times
}

func (f *busReadFaults) failures(issue string, read busRead) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.failed[busReadFault{issue: issue, read: read}]
}

func (f *busReadFaults) serve(w http.ResponseWriter, req *http.Request) bool {
	key := issueOfDispatchPath(req.URL.Path)
	if req.Method != http.MethodGet || key == "" || req.URL.Path != "/api/v1/issues/"+key+"/events" {
		return false
	}
	fault := busReadFault{issue: key, read: busHistoryRead}
	if req.URL.Query().Has("ids") {
		fault.read = busIDLookup
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.pending[fault] == 0 {
		return false
	}
	f.pending[fault]--
	f.failed[fault]++
	answerRefusal(w, http.StatusServiceUnavailable, "UNAVAILABLE", "Dispatch cannot read the event log of "+key+" now")
	return true
}
