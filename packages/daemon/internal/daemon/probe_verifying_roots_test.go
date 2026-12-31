package daemon

import (
	"fmt"
	"os"
	"testing"
)

func verifyingEnd(t *testing.T, edit rootEdit, history rootHistory, order string) rootEnd {
	t.Helper()
	h := newHistoryRig(t, edit)
	h.exec(`update issues set phase = 'verifying', status = 'testing', dispatch_status = 'testing' where key = $1`, xpRoot)
	h.exec(`delete from slots where issue = $1`, xpRoot)
	h.board.setStatus(xpRoot, "testing")
	h.status = "testing"
	for _, step := range history.steps[:history.known] {
		h.deliver(h.store(step))
		h.admit()
	}
	readOrders[order](h, history.steps[history.known:])
	h.list(false)
	h.admit()
	h.deliver()
	h.admit()
	return h.end()
}

func TestProbeVerifyingRoots(t *testing.T) {
	t.Parallel()
	sessionTodo := rootStep{status: "todo", session: "ses_other"}
	personWork := rootStep{status: "in_progress"}
	histories := []rootHistory{
		{name: "edit", steps: []rootStep{editRoot}},
		{name: "edit, todo", steps: []rootStep{editRoot, todoRoot}},
		{name: "todo, edit", steps: []rootStep{todoRoot, editRoot}},
		{name: "known edit, todo", known: 1, steps: []rootStep{editRoot, todoRoot}},
		{name: "edit, park", steps: []rootStep{editRoot, parkRoot}},
		{name: "park, edit, todo", steps: []rootStep{parkRoot, editRoot, todoRoot}},
		{name: "known park, edit, todo", known: 1, steps: []rootStep{parkRoot, editRoot, todoRoot}},
		{name: "park, todo, edit", steps: []rootStep{parkRoot, todoRoot, editRoot}},
		{name: "todo, edit, park", steps: []rootStep{todoRoot, editRoot, parkRoot}},
		{name: "edit, a session's todo", steps: []rootStep{editRoot, sessionTodo}},
		{name: "edit, a person's in_progress, todo", steps: []rootStep{editRoot, personWork, todoRoot}},
		{name: "close, edit, todo", steps: []rootStep{verifiedClose, editRoot, todoRoot}},
		{name: "label removed, edit", steps: []rootStep{{unlabels: true}, editRoot}},
	}
	edits := append(append([]rootEdit{}, linkEdits...), probeEdits...)
	for _, history := range histories {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order := range readOrders {
				want := verifyingEnd(t, renameOfAFreeRoot, history, order)
				fmt.Fprintf(os.Stdout, "VPROBE|free|%s|%s|%s|%+v\n", renameOfAFreeRoot.name, order, history.name, want)
				for _, edit := range edits {
					got := verifyingEnd(t, edit, history, order)
					mark := "same"
					if got.Ends != want.Ends {
						mark = "OTHER-END"
					} else if got.Failing != want.Failing {
						mark = "FAILING"
					} else if got != want {
						mark = "detail"
					}
					fmt.Fprintf(os.Stdout, "VPROBE|%s|%s|%s|%s|%+v\n", mark, edit.name, order, history.name, got)
				}
			}
		})
	}
}
