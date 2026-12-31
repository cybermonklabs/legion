package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestProbeStartAfterEachHistory(t *testing.T) {
	t.Parallel()
	sessionTodo := rootStep{status: "todo", session: "ses_other"}
	histories := append([]rootHistory{
		{name: "S close, todo, a session's in_progress, edit", steps: []rootStep{verifiedClose, todoRoot, begunBySome, editRoot}},
		{name: "S close, todo, a session's in_progress, a session's todo, edit", steps: []rootStep{verifiedClose, todoRoot, begunBySome, sessionTodo, editRoot}},
		{name: "S close, todo, a person's in_progress, edit", steps: []rootStep{verifiedClose, todoRoot, {status: "in_progress"}, editRoot}},
		{name: "S close, todo, a session's in_progress, edit, todo", steps: []rootStep{verifiedClose, todoRoot, begunBySome, editRoot, todoRoot}},
		{name: "S close, failed check, todo, a person's close, edit, todo", steps: []rootStep{verifiedClose, failedCheck, todoRoot, otherClose, editRoot, todoRoot}},
		{name: "S close, failed check, edit, todo, a person's close, todo", steps: []rootStep{verifiedClose, failedCheck, editRoot, todoRoot, otherClose, todoRoot}},
	}, rootHistories...)
	edits := append([]rootEdit{renameOfAFreeRoot, linkUnderALiveTree, unlink}, probeEdits...)
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order, read := range readOrders {
				for _, edit := range edits {
					h := newHistoryRig(t, edit)
					for _, step := range history.steps[:history.known] {
						h.deliver(h.store(step))
						if !history.waits {
							h.admit()
						}
					}
					read(h, history.steps[history.known:])
					h.list(false)
					h.admit()
					h.deliver()
					h.admit()
					end := h.end()
					start := "-"
					if end.Ends == "runs" && end.Generation > 1 {
						start = "starts"
						if err := h.startReadmittedArchitect(end.Generation - 1); err != nil {
							start = "waits: " + err.Error()
						}
					}
					say("S|%s|%s|%s|%s|%+v", start, edit.name, order, history.name, end)
				}
			}
		})
	}
}

func TestProbeAParentsStopArrivesBeforeAnOlderTodoOfAClosedRoot(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"in order", "the notice first", "a listing first"} {
		r := newXPRig(t, xpShape{})
		h := &historyRig{xpRig: r, served: &historyBoard{xpBoard: r.board}, edit: rootEdit{field: "title", before: xpParent, after: xpParent}, parent: xpParent, status: "in_progress", labeled: true}
		h.w.dispatch, h.queue.client = h.served, h.served
		h.deliver(h.store(verifiedClose))
		h.admit()
		todo := h.store(todoRoot)
		notice := h.board.store(xpRoot, intake.StopReachedEventType, gcPerson, map[string]any{"by": xpStopped, "by_seq": xpBySeq, "cause": "backlog"})
		switch order {
		case "in order":
			h.deliver(todo, notice)
		case "the notice first":
			h.deliver(notice, todo)
		case "a listing first":
			h.list(false)
			h.admit()
			h.deliver(notice, todo)
		}
		h.list(false)
		h.admit()
		h.deliver()
		h.admit()
		end := h.end()
		say("NOTICE|%s|start=%v|%+v", order, h.startReadmittedArchitect(1), end)
	}
}
