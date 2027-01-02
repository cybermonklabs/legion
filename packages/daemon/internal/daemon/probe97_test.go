package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestProbe97(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{renameOfAFreeRoot, renameOfALinkedRoot} {
		for _, row := range []struct {
			name          string
			alone         bool
			before, after []rootStep
		}{
			{name: "a session's todo", before: []rootStep{parkRoot}, after: []rootStep{sessionTodo}},
			{name: "the controller's todo", before: []rootStep{parkRoot}, after: []rootStep{controlTodo}},
			{name: "a todo through Legion", before: []rootStep{parkRoot}, after: []rootStep{askedTodo}},
			{name: "a session's park, a session's todo", before: []rootStep{sessionPark}, after: []rootStep{sessionTodo}},
			{name: "a stop from above and its own park", before: []rootStep{stopFromAbove, parkRoot}, after: []rootStep{todoRoot}},
			{name: "nothing beneath, a person's todo", alone: true, before: []rootStep{parkRoot}, after: []rootStep{todoRoot}},
			{name: "nothing beneath, a session's todo", alone: true, before: []rootStep{parkRoot}, after: []rootStep{sessionTodo}},
		} {
			t.Run(edit.name+", "+row.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				r := h.asTree()
				recordtest.Seed(t, h.pool, h.issue(), phase.Verifying)
				if !row.alone {
					r.runningRoot(beneathRoot, xpRoot, "Y9")
				}
				h.storeAll(row.before)
				if !row.alone {
					r.notices(gcPerson, "backlog", h.board.revision(xpRoot), beneathRoot)
					r.read(r.moveBeneath("todo"))
					r.requireStoppedBy("premise", beneathRoot, "")
				}
				h.storeAll(row.after)
				say := func(stage string) {
					root := h.issue()
					beneath := "none"
					if !row.alone {
						beneath = readIssue(t, h.pool, beneathRoot).StoppedBy
					}
					t.Logf("PROBE97|%s|%s|%s|phase=%s gen=%d stopped=%q last=%d readmitted=%d|beneath stopped=%q", edit.name, row.name, stage, root.Phase, root.Generation, root.StoppedBy, root.LastDispatchSeq, root.ReadmittedSeq, beneath)
				}
				h.list(false)
				h.list(false)
				say("listed")
				h.deliver(h.store(editRoot))
				say("edited")
			})
		}
	}
}
