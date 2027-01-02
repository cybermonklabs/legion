package daemon

import (
	"testing"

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
	for name, place := range map[string]struct {
		shape               gcShape
		child, tree, parent string
	}{
		"the child is the top of its own tree":                            {gcShapes[0], gcMiddle, gcMiddle, gcStopped},
		"the child is in the stopped tree, with no other tree beneath it": {gcShapes[0], gcMiddle, gcParent, gcStopped},
		"the child is the top of its own tree, below an unrecorded issue": {gcShapes[5], gcGrandchild, gcGrandchild, gcMiddle},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, place.shape, gcStopped, "")
			r.runningMember(smwMovedMember, place.tree, "Y9")
			r.recordUnder(smwMovedMember, place.child)
			r.board.put(smwMovedMember, "in_progress", place.child, false)
			if place.tree == gcParent {
				for _, key := range []string{gcGrandchild, gcHeld} {
					r.recordUnder(key, gcUnrelated)
					r.board.put(key, "in_progress", gcUnrelated, true)
				}
			}
			r.board.storeStatus(place.child, place.parent, record.DoneStatus, "status", "closed_at")
			move := r.localMove("backlog", gcPerson, "")
			r.board.storeStatus(place.child, place.parent, "in_progress", "status", "closed_at")
			reopened := r.running(place.child, place.tree, place.parent, "X")
			reopened.LastDispatchSeq = r.board.revision(place.child)
			putOutboxIssue(t, r.pool, r.records, reopened)
			if place.child == gcMiddle {
				gcClaim(t, r.pool, gcMiddle, place.tree)
			}
			r.read(move)
			const stage = "after the stop, read once the child was open again"
			r.requireJoinedUntouched(stage, place.child)
			r.requireRootStopped(stage, smwMovedMember)
			if place.tree == gcMiddle {
				r.requireGrandchildStopped(stage)
			}
		})
	}
}
