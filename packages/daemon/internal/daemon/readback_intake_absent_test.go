package daemon

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

type readbackForgery struct {
	name      string
	seed      func(r *busRig, key string)
	ready     func(r *busRig, key string)
	event     func(r *busRig, key string, seq int64) busEvent
	untouched func(t *testing.T, r *busRig, key string, id int64)
	taken     func(t *testing.T, r *busRig, key string, event busEvent)
}

var readbackForgeries = []readbackForgery{
	{
		name: "approval",
		seed: func(r *busRig, key string) { r.gatedRoot(key, "spec-"+key, 1) },
		ready: func(r *busRig, key string) {
			r.waitSeeded(record.OutboxKindGateSeed, key)
			r.board.holdDocument("spec-" + key)
		},
		event: func(r *busRig, key string, seq int64) busEvent {
			return r.approval(key, "spec-"+key, 1, seq, busPerson)
		},
		untouched: func(t *testing.T, r *busRig, key string, id int64) {
			if gate := r.gate(key); record.GateOpen(gate) {
				t.Errorf("the forged approval %d opened %s's gate: %s", id, key, gateShown(gate))
			}
		},
		taken: func(t *testing.T, r *busRig, key string, event busEvent) {
			if gate := r.gate(key); !record.GateOpen(gate) {
				t.Errorf("the genuine approval %d left %s's gate at %s", event.ID, key, gateShown(gate))
			}
			readbackRequireReceipts(t, r, event.ID, 1)
		},
	},
	{
		name:  "answer",
		seed:  func(r *busRig, key string) { r.waitingOnAsk(key, "ask-"+key) },
		ready: func(*busRig, string) {},
		event: func(r *busRig, key string, seq int64) busEvent { return r.askAnswered(key, "ask-"+key, seq, busPerson) },
		untouched: func(t *testing.T, r *busRig, key string, id int64) {
			if root := r.recorded(key); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
				t.Errorf("the forged answer %d changed %s's wait: %s", id, key, waitShown(root))
			}
			if answers := r.answeredByAsk(key); len(answers) != 0 {
				t.Errorf("the forged answer %d logged %d answers of ask-%s, want none", id, len(answers), key)
			}
		},
		taken: func(t *testing.T, r *busRig, key string, event busEvent) {
			if answers := r.answeredByAsk(key); len(answers) != 1 {
				t.Errorf("the genuine answer %d logged %d answers of ask-%s, want one", event.ID, len(answers), key)
			}
			readbackRequireReceipts(t, r, event.ID, 1)
		},
	},
	{
		name:  "issue update",
		seed:  func(r *busRig, key string) { r.seedRoot(r.rootAt(key, phase.Admitted)) },
		ready: func(*busRig, string) {},
		event: func(r *busRig, key string, seq int64) busEvent { return readbackPriorityUpdate(r, key, seq, 1) },
		untouched: func(t *testing.T, r *busRig, key string, id int64) {
			if root := r.recorded(key); root.Priority.String() == "P1" || root.PrioritySeq != 0 || root.LastDispatchSeq != 1 {
				t.Errorf("the forged update %d changed %s: priority %s at %d, sequence %d; want the seeded priority and sequence 1",
					id, key, root.Priority.String(), root.PrioritySeq, root.LastDispatchSeq)
			}
		},
		taken: func(t *testing.T, r *busRig, key string, event busEvent) {
			if root := r.recorded(key); root.Priority.String() != "P1" || root.PrioritySeq != event.Seq {
				t.Errorf("the genuine update %d left %s at priority %s at %d, want P1 at %d", event.ID, key, root.Priority.String(), root.PrioritySeq, event.Seq)
			}
		},
	},
}

func readbackForged(t *testing.T, kind readbackForgery, genuineAfter bool) {
	t.Helper()
	r := newBusRig(t)
	key := r.key(1)
	kind.seed(r, key)
	r.boot()
	kind.ready(r, key)
	readbackFillHistory(r, key, 2, 2)
	forged := kind.event(r, key, 2)
	readbackRequireAbsentNotice(t, r, forged)
	kind.untouched(t, r, key, forged.ID)
	if !genuineAfter {
		return
	}
	genuine := kind.event(r, key, 3)
	r.store(genuine)
	r.board.feed(key, genuine.Seq)
	if !readbackSettled(t, r, r.publish(genuine)) {
		t.Fatalf("the genuine %s %d stayed unacknowledged", kind.name, genuine.ID)
	}
	kind.taken(t, r, key, genuine)
	if reads := r.board.idReadsOf(genuine.ID); len(reads) != 1 || reads[0].Issue != key {
		t.Errorf("the reads of the genuine %s %d = %+v, want one, under %s", kind.name, genuine.ID, reads, key)
	}
	if warnings := r.notStoredLines(dispatchSubject(key, genuine.Type), genuine.ID); len(warnings) != 0 {
		t.Errorf("the genuine %s %d was warned about as absent: %+v", kind.name, genuine.ID, warnings)
	}
	readbackRequireReceipts(t, r, forged.ID, 0)
}

func TestReadbackWarnsAndAcknowledgesEachForgedEventAtAVisibleRevision(t *testing.T) {
	t.Parallel()
	for _, kind := range readbackForgeries {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			readbackForged(t, kind, false)
		})
	}
}

func TestReadbackAForgedEventChangesNoWorkAndMakesNoReceipt(t *testing.T) {
	t.Parallel()
	for _, kind := range readbackForgeries {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			r := newBusRig(t)
			key := r.key(1)
			kind.seed(r, key)
			r.boot()
			kind.ready(r, key)
			readbackFillHistory(r, key, 2, 2)
			forged := kind.event(r, key, 2)
			readbackRequireAbsentNotice(t, r, forged)
			kind.untouched(t, r, key, forged.ID)
			if spawns := slices.DeleteFunc(r.rt.Calls(), func(call fake.Call) bool { return call.Method != "Spawn" }); len(spawns) != 0 {
				t.Errorf("the forged %s %d started processes %+v", kind.name, forged.ID, spawns)
			}
			readbackRequireReceipts(t, r, forged.ID, 0)
		})
	}
}

func TestReadbackTakesTheGenuineEventOnceAfterAForgedEvent(t *testing.T) {
	t.Parallel()
	for _, kind := range readbackForgeries {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			readbackForged(t, kind, true)
		})
	}
}

func TestReadbackAppliesACopiedPayloadOnlyOnceItsIDIsStored(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	key := r.key(1)
	artifact := "spec-" + key
	r.gatedRoot(key, artifact, 1)
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, key)
	r.board.holdDocument(artifact)
	original := r.approval(key, artifact, 1, 2, busPerson)
	r.store(original)
	r.board.feed(key, 2)
	copied := original
	copied.ID = r.freshID()
	readbackRequireAbsentNotice(t, r, copied)
	if gate := r.gate(key); record.GateOpen(gate) {
		t.Errorf("the copy under absent id %d opened %s's gate: %s", copied.ID, key, gateShown(gate))
	}
	copied.Seq = 3
	r.store(copied)
	r.board.feed(key, 3)
	if seq := r.publish(copied); !readbackSettled(t, r, seq) {
		t.Fatalf("the copy %d did not settle once Dispatch stored it at revision 3", copied.ID)
	}
	if gate := r.gate(key); !record.GateOpen(gate) {
		t.Errorf("the stored person approval %d left %s's gate at %s, want it open", copied.ID, key, gateShown(gate))
	}
	readbackRequireReceipts(t, r, copied.ID, 1)
	readbackRequireReceipts(t, r, original.ID, 0)
}

func TestReadbackTakesAnEventOnlyFromTheIssueDispatchStoresItFor(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	owner, other := r.key(1), r.key(2)
	for _, key := range []string{owner, other} {
		r.seedRoot(r.rootAt(key, phase.Admitted))
	}
	r.boot()
	readbackFillHistory(r, other, 2, 2)
	stored := readbackPriorityUpdate(r, owner, 2, 1)
	r.store(stored)
	r.board.feed(owner, 2)
	offered := stored.with(map[string]any{"key": other})
	offered.Key = other
	readbackRequireAbsentNotice(t, r, offered)
	if issue := r.recorded(other); issue.LastDispatchSeq != 1 || issue.Priority.String() == "P1" {
		t.Errorf("event %d, stored for %s, changed %s: sequence %d, priority %s", stored.ID, owner, other, issue.LastDispatchSeq, issue.Priority.String())
	}
	if seq := r.publish(stored); !readbackSettled(t, r, seq) {
		t.Fatalf("event %d did not settle on its own issue %s", stored.ID, owner)
	}
	if got := r.recorded(owner).Priority.String(); got != "P1" {
		t.Errorf("event %d left its own issue %s at priority %s, want P1", stored.ID, owner, got)
	}
	reads := r.board.idReadsOf(stored.ID)
	if len(reads) != 2 || reads[0].Issue != other || reads[1].Issue != owner {
		t.Errorf("the reads of event %d = %+v, want one under %s and then one under %s", stored.ID, reads, other, owner)
	}
	if warnings := r.notStoredLines(dispatchSubject(owner, stored.Type), stored.ID); len(warnings) != 0 {
		t.Errorf("event %d on its own issue was warned about as absent: %+v", stored.ID, warnings)
	}
	subject := dispatchSubject(other, offered.Type)
	warned := len(r.notStoredLines(subject, stored.ID))
	if seq := r.publish(offered); !readbackSettled(t, r, seq) {
		t.Fatalf("a notice naming event %d under %s stayed unacknowledged after the event settled on %s", stored.ID, other, owner)
	}
	if got := len(r.notStoredLines(subject, stored.ID)); got != warned+1 {
		t.Errorf("after event %d settled on %s, a notice naming it under %s got %d warnings beside the %d before, want one more", stored.ID, owner, other, got-warned, warned)
	}
	if reads := r.board.idReadsOf(stored.ID); len(reads) != 3 || reads[2].Issue != other {
		t.Errorf("the reads of event %d = %+v, want a third one under %s", stored.ID, reads, other)
	}
	if issue := r.recorded(other); issue.LastDispatchSeq != 1 || issue.Priority.String() == "P1" {
		t.Errorf("event %d, settled for %s, changed %s: sequence %d, priority %s", stored.ID, owner, other, issue.LastDispatchSeq, issue.Priority.String())
	}
}
