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
		shape             gcShape
		key, tree, parent string
		by                dispatch.Actor
		held              bool
	}{
		"a person reopens the top of its own tree":                                {shape: gcShapes[0], key: gcMiddle, tree: gcMiddle, parent: gcStopped, by: gcPerson},
		"a person reopens a member of the stopped tree, with no tree beneath it":  {shape: gcShapes[0], key: gcMiddle, tree: gcParent, parent: gcStopped, by: gcPerson},
		"a session reopens a member of the stopped tree, with no tree beneath it": {shape: gcShapes[0], key: gcMiddle, tree: gcParent, parent: gcStopped, by: gcManager, held: true},
		"a person reopens the top of its own tree, below an unrecorded issue":     {shape: gcShapes[5], key: gcGrandchild, tree: gcGrandchild, parent: gcMiddle, by: gcPerson},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newGCRig(t, gcLocal, child.shape, gcStopped, "")
			r.runningMember(smwMovedMember, child.tree, "Y9")
			r.recordUnder(smwMovedMember, child.key)
			r.board.put(smwMovedMember, "in_progress", child.key, false)
			if child.tree == gcParent {
				for _, key := range []string{gcGrandchild, gcHeld} {
					r.recordUnder(key, gcUnrelated)
					r.board.put(key, "in_progress", gcUnrelated, true)
				}
			}
			r.board.storeStatus(child.key, child.parent, record.DoneStatus, "status", "closed_at")
			move := r.localMove("backlog", gcPerson, "")
			r.board.storeStatusBy(child.by, child.key, child.parent, "todo", "status", "closed_at")
			r.board.storeStatus(child.key, child.parent, "in_progress", "status")
			reopened := r.running(child.key, child.tree, child.parent, "X")
			reopened.LastDispatchSeq = r.board.revision(child.key)
			putOutboxIssue(t, r.pool, r.records, reopened)
			if child.key == gcMiddle {
				gcClaim(t, r.pool, gcMiddle, child.tree)
			}
			r.read(move)
			const stage = "after the stop, read once the child was open again"
			if child.held {
				r.requireRootStopped(stage, child.key)
			} else {
				r.requireJoinedUntouched(stage, child.key)
			}
			r.requireRootStopped(stage, smwMovedMember)
			if child.tree == gcMiddle {
				r.requireGrandchildStopped(stage)
			}
		})
	}
}
