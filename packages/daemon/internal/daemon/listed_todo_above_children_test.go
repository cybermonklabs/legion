package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

const beneathRoot = "LEGION-561"

func (h *historyRig) running(key string, labeled bool) *gcRig {
	h.t.Helper()
	r := &gcRig{t: h.t, pool: h.pool, records: h.w.records, board: h.board.gcBoard, queue: h.queue, engine: h.engine}
	if labeled {
		r.runningRoot(key, xpRoot, "Y9")
	} else {
		r.runningMember(key, xpRoot, "Y9")
	}
	return r
}

func (r *gcRig) setToTodo(key, parent string) intake.IssueHint {
	r.t.Helper()
	r.board.setStatus(key, "todo")
	return r.board.store(key, "issue.updated", gcPerson, map[string]any{"key": key, "title": key, "status": "todo", "rank": "Y9",
		"labels": r.board.labelsOf(key), "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": parent})
}

func TestAListedTodoOfARootLeavesAnIssueBeneathItAtItsOwnLaterTodo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		root          rootEdit
		labeled       bool
		before, after []rootStep
	}{
		{name: "a missed park", root: renameOfAFreeRoot, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed park above an issue with the label", root: renameOfAFreeRoot, labeled: true, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed park of a root with a parent", root: renameOfALinkedRoot, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
		{name: "a missed removal of its label", root: renameOfAFreeRoot, before: []rootStep{unlabelled}, after: []rootStep{relabelled, todoRoot}},
		{name: "a missed park and verified close of a root with a parent", root: renameOfALinkedRoot, before: []rootStep{parkRoot, provenClose}, after: []rootStep{todoRoot}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, row.root)
			r := h.running(beneathRoot, row.labeled)
			h.storeAll(row.before)
			r.read(r.setToTodo(beneathRoot, xpRoot))
			r.requireStoppedBy("premise: at its own todo", beneathRoot, "")
			h.storeAll(row.after)
			h.list(false)
			r.requireStoppedBy("after the listing that shows its parent at todo", beneathRoot, "")
			r.requireStoppedBy("after the listing that shows it at todo", xpRoot, "")
		})
	}
}

func TestAListedTodoOfARootStillTakesAMissedStop(t *testing.T) {
	t.Parallel()
	t.Run("its own park where nothing stands beneath it", func(t *testing.T) {
		t.Parallel()
		h := newHistoryRig(t, renameOfAFreeRoot)
		h.storeAll([]rootStep{parkRoot, todoRoot})
		h.list(false)
		if got := h.issue(); got.Generation != 2 || got.StoppedBy != "" {
			t.Errorf("%s stands as %+v; want a new run at its todo after the park", xpRoot, got)
		}
	})
	t.Run("a stop from above with an issue beneath it", func(t *testing.T) {
		t.Parallel()
		h := newHistoryRig(t, renameOfALinkedRoot)
		r := h.running(beneathRoot, false)
		h.storeAll([]rootStep{stopFromAbove, sessionTodo})
		h.list(false)
		r.requireStoppedBy("after a session's todo that follows the stop from above", xpRoot, liveParent)
		r.requireStoppedBy("beneath a root that the stop from above reached", beneathRoot, liveParent)
	})
}
