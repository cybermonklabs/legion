package daemon

import "testing"

func TestProbeAnOrdinaryReadmissionStarts(t *testing.T) {
	t.Parallel()
	person := rootStep{status: "in_progress"}
	sessionTodo := rootStep{status: "todo", session: "ses_other"}
	histories := []rootHistory{
		{name: "park, todo", steps: []rootStep{parkRoot, todoRoot}},
		{name: "park, todo, a person's in_progress", steps: []rootStep{parkRoot, todoRoot, person}},
		{name: "park, todo, a session's in_progress", steps: []rootStep{parkRoot, todoRoot, begunBySome}},
		{name: "park, todo, a person's in_progress, todo", steps: []rootStep{parkRoot, todoRoot, person, todoRoot}},
		{name: "park, todo, a session's in_progress, todo", steps: []rootStep{parkRoot, todoRoot, begunBySome, todoRoot}},
		{name: "park, todo, a session's in_progress, a session's todo", steps: []rootStep{parkRoot, todoRoot, begunBySome, sessionTodo}},
		{name: "park, todo, a person's in_progress, a park, todo", steps: []rootStep{parkRoot, todoRoot, person, parkRoot, todoRoot}},
		{name: "a person's close, todo, a person's in_progress", steps: []rootStep{otherClose, todoRoot, person}},
	}
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order, read := range readOrders {
				for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree} {
					h := newHistoryRig(t, edit)
					if edit.name == linkUnderALiveTree.name {
						h.deliver(h.store(editRoot))
						h.admit()
					}
					read(h, history.steps)
					h.list(false)
					h.admit()
					h.deliver()
					h.admit()
					end := h.end()
					start := "-"
					if end.Generation > 1 {
						start = "starts"
						if err := h.startReadmittedArchitect(end.Generation - 1); err != nil {
							start = "waits: " + err.Error()
						}
					}
					say("O|%s|%s|%s|%s|%+v", start, edit.name, order, history.name, end)
				}
			}
		})
	}
}
