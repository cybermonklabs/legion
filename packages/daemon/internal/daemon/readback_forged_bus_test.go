package daemon

import (
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Every issue notice now goes to the task issue worker (intake/task_issue.go:902-938). It reads Dispatch's workflow
// snapshot and refuses a notice whose revision is above the snapshot's (task_reconcile.go:191-192), so a forged
// notice applies nothing and goes back to JetStream after NakDelay, again and again. It never settles, so no
// subtest waits on its acknowledgement floor. The old readback checks (one read by id, the not-stored warning,
// processed_events) belong to the old intake path, which these notices no longer reach: the daemon works from
// current facts, without replay (R53, spec.md:417), and gets structured facts, not documents (R68, spec.md:473).
func TestAForgedDispatchEventAppliesNothing(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	approved, asked, sequenced, copied := r.key(1), r.key(2), r.key(3), r.key(4)
	stored, other := r.key(5), r.key(6)
	for _, key := range []string{approved, sequenced, copied, stored, other} {
		r.gatedRoot(key, "spec-"+key, 1)
	}
	r.waitingOnAsk(asked, "ask-"+asked)
	revisions := map[string]*atomic.Int64{}
	for _, key := range []string{approved, asked, sequenced, copied, stored, other} {
		revisions[key] = &atomic.Int64{}
		revisions[key].Store(1)
	}
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		for key, revision := range revisions {
			if cutoverSnapshot(req, key) {
				writeCutoverSnapshot(t, w, r.cfg.Project, key, revision.Load())
				return true
			}
		}
		return false
	})
	r.boot()
	r.waitSeeded(record.OutboxKindGateSeed, approved, sequenced, copied, stored, other)
	for _, key := range []string{approved, sequenced, copied, stored, other} {
		r.board.holdDocument("spec-" + key)
	}

	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	type consumerState struct {
		Delivered, Pending uint64
		AckPending         int
	}
	read := func() (consumerState, bool) {
		held, err := stream.Consumer(t.Context(), "legion-go-"+r.cfg.Project+"-dispatch")
		if err != nil {
			return consumerState{}, false
		}
		info := held.CachedInfo()
		return consumerState{Delivered: info.Delivered.Stream, Pending: info.NumPending, AckPending: info.NumAckPending}, true
	}
	const unsettled = "intake: the issue worker could not settle the notification"
	// refused publishes a forged notice and waits until the task issue worker has read it and sent it back unsettled,
	// so the checks after it see the state after the worker handled it.
	refused := func(t *testing.T, delivered busEvent) {
		t.Helper()
		seq := r.publish(delivered)
		testwait.Eventually(t, fmt.Sprintf("the task issue worker to return the forged %s of %s (stream message %d) to JetStream unsettled",
			delivered.Type, delivered.Key, seq), func() bool {
			return len(r.lines(unsettled, map[string]any{"stream_seq": seq})) != 0
		})
	}
	// settled publishes a notice and waits until JetStream delivered it and holds no message but the forged notices
	// it held before: the notice was acknowledged. The held forged notices keep the acknowledgement floor below it.
	settled := func(t *testing.T, delivered busEvent) {
		t.Helper()
		before := testwait.Until(t, "the dispatch consumer with nothing undelivered", func() (consumerState, bool) {
			state, ok := read()
			return state, ok && state.Pending == 0
		})
		seq := r.publish(delivered)
		testwait.Until(t, fmt.Sprintf("the task issue worker to settle the %s of %s (stream message %d) while the %d notices held before stay held",
			delivered.Type, delivered.Key, seq, before.AckPending), func() (consumerState, bool) {
			state, ok := read()
			return state, ok && state.Delivered >= seq && state.Pending == 0 && state.AckPending == before.AckPending
		})
		if lines := r.lines(unsettled, map[string]any{"stream_seq": seq}); len(lines) != 0 {
			t.Fatalf("the task issue worker returned the %s of %s %d times, want it settled at once: %v", delivered.Type, delivered.Key, len(lines), lines)
		}
	}

	t.Run("an artifact.approved naming a person", func(t *testing.T) {
		delivered := r.approval(approved, "spec-"+approved, 1, 2, busPerson)
		refused(t, delivered)
		if gate := r.gate(approved); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no approval of id %d", approved, gateShown(gate), delivered.ID)
		}
	})

	t.Run("an ask.answered naming a person", func(t *testing.T) {
		delivered := r.askAnswered(asked, "ask-"+asked, 2, busPerson)
		refused(t, delivered)
		if root := r.recorded(asked); root.Awaiting == nil || root.Awaiting.AnsweredAt != nil || root.Phase != phase.AwaitingPerson {
			t.Fatalf("%s = %s, want it still waiting on ask-%s unanswered: Dispatch stores no answer of id %d", asked, waitShown(root), asked, delivered.ID)
		}
	})

	t.Run("an issue.updated with a sequence above Dispatch's", func(t *testing.T) {
		delivered := r.issueUpdated(sequenced, "in_progress", 50)
		refused(t, delivered)
		if root := r.recorded(sequenced); root.LastDispatchSeq != 1 {
			t.Fatalf("%s's recorded sequence = %d, want 1: Dispatch stores no event of id %d at sequence 50", sequenced, root.LastDispatchSeq, delivered.ID)
		}
		next := r.issueUpdated(sequenced, "in_progress", 2)
		r.store(next)
		revisions[sequenced].Store(2)
		settled(t, next)
	})

	t.Run("a copy of a stored event's payload under an id not stored yet", func(t *testing.T) {
		genuine := r.approval(copied, "spec-"+copied, 1, 2, busPerson)
		r.store(genuine)
		revisions[copied].Store(2)
		forgery := genuine
		forgery.ID = r.freshID()
		settled(t, forgery)
		if gate := r.gate(copied); record.GateOpen(gate) {
			t.Fatalf("the spec step of %s = %s, want it closed: Dispatch stores no event of id %d", copied, gateShown(gate), forgery.ID)
		}
	})

	t.Run("an id stored for another issue", func(t *testing.T) {
		own := r.issueUpdated(stored, "in_progress", 2)
		r.store(own)
		revisions[stored].Store(2)
		onOther := r.issueUpdated(other, "in_progress", 9)
		onOther.ID = own.ID
		refused(t, onOther)
		if root := r.recorded(other); root.LastDispatchSeq != 1 || root.DispatchStatus != "in_progress" {
			t.Fatalf("%s = sequence %d status %q, want 1 and in_progress: Dispatch stores event %d for %s, not %s",
				other, root.LastDispatchSeq, root.DispatchStatus, own.ID, stored, other)
		}
		settled(t, own)
	})
}
