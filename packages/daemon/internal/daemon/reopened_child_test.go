package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestATodoReopensAClosedChildWhoseParentWasParkedUnseen(t *testing.T) {
	t.Parallel()
	moves := func(h *historyRig, status, changed string) intake.IssueHint {
		return h.storeLiveParent("issue.updated", status, true, map[string]any{"changed": []string{changed}})
	}
	for name, parent := range map[string]func(*historyRig, func()){
		"the park is read after the todo": func(h *historyRig, reopen func()) {
			park := moves(h, "backlog", "status")
			reopen()
			h.deliver(park)
		},
		"the parent is set to todo after it": func(h *historyRig, reopen func()) {
			moves(h, "backlog", "status")
			reopen()
			h.deliver(moves(h, "todo", "status"))
		},
		"an edit of the parent is read while the child works": func(h *historyRig, reopen func()) {
			moves(h, "backlog", "status")
			moves(h, "todo", "status")
			reopen()
			h.deliver(moves(h, "todo", "title"))
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := historyRigOf(t, rootEdit{name: "a rename", field: "title", before: liveParent, after: liveParent}, xpShape{unrecorded: true})
			listTwice := func() {
				for range 2 {
					h.list(false)
					h.admit()
				}
			}
			h.deliver(h.store(todoRoot))
			listTwice()
			h.deliver(h.store(otherClose))
			h.admit()
			if got := h.issue(); got.Tree != liveParent || got.StoppedBy != "" || got.Status != record.DoneStatus {
				t.Fatalf("before the park the child stands at %+v, want it closed in the tree of %s", h.end(), liveParent)
			}
			parent(h, func() {
				h.deliver(h.store(todoRoot))
				h.admit()
			})
			listTwice()
			if got := h.issue(); got.StoppedBy != "" || !record.InWorkflow(got) || len(h.failing) != 0 {
				t.Errorf("after its todo the child stands at %+v, stopped by %q, with failing events %q; want it at work", h.end(), got.StoppedBy, h.failing)
			}
		})
	}
}

func TestAStopReadLateEndsTheWorkBeneathAChildReopenedAfterIt(t *testing.T) {
	t.Parallel()
	for name, child := range map[string]struct {
		tree   string
		todoBy *dispatch.Actor
	}{
		"the child is the top of its own tree":                            {tree: gcMiddle},
		"the child is in the stopped tree, with no other tree beneath it": {tree: gcParent},
		"the child was closed after the stop, then a person's todo":       {tree: gcMiddle, todoBy: &gcPerson},
		"the child was closed after the stop, then a session's todo":      {tree: gcMiddle, todoBy: &gcManager},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, gcShapes[0], gcStopped, "")
			r.runningMember(smwMovedMember, child.tree, "Y9")
			r.recordUnder(smwMovedMember, gcMiddle)
			r.board.put(smwMovedMember, "in_progress", gcMiddle, false)
			if child.tree == gcParent {
				for _, key := range []string{gcGrandchild, gcHeld} {
					r.recordUnder(key, gcUnrelated)
					r.board.put(key, "in_progress", gcUnrelated, true)
				}
			}
			closes := func() { r.board.storeStatus(gcMiddle, gcStopped, record.DoneStatus, "status", "closed_at") }
			if child.todoBy == nil {
				closes()
			}
			move := r.localMove("backlog", gcPerson, "")
			if child.todoBy != nil {
				r.notices(gcPerson, "backlog", move.Revision, gcMiddle)
				closes()
				r.board.storeStatusBy(*child.todoBy, gcMiddle, gcStopped, "todo", "status", "closed_at")
			}
			r.board.storeStatus(gcMiddle, gcStopped, "in_progress", "status", "closed_at")
			reopened := r.running(gcMiddle, child.tree, gcStopped, "X")
			reopened.LastDispatchSeq = r.board.revision(gcMiddle)
			putOutboxIssue(t, r.pool, r.records, reopened)
			gcClaim(t, r.pool, gcMiddle, child.tree)
			r.read(move)
			const stage = "after the stop, read once the child was open again"
			if child.todoBy == &gcManager {
				r.requireRootStopped(stage, gcMiddle)
			} else {
				r.requireJoinedUntouched(stage, gcMiddle)
			}
			r.requireRootStopped(stage, smwMovedMember)
			if child.tree == gcMiddle {
				r.requireGrandchildStopped(stage)
			}
		})
	}
}
