package daemon

import "testing"

var linkToATask = rootEdit{name: "a link to a task", field: "parent", after: liveParent, binds: true}

var taskEdits = []rootEdit{
	linkToATask,
	{name: "a rename of a root a task binds", field: "title", before: liveParent, after: liveParent, bound: true},
}

func TestARootATaskBindsTakesThePersonsStopsAndTodos(t *testing.T) {
	t.Parallel()
	for _, history := range rootHistories {
		if history.ends == "" {
			continue
		}
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			for order := range readOrders {
				for _, edit := range append([]rootEdit{{name: "a link from a task to no parent", field: "parent", before: liveParent, bound: true, unbinds: true}}, taskEdits...) {
					if got, want := endOfHistory(t, edit, history, order), history.endsIn(order); got.Ends != want || got.Failing != "" {
						t.Errorf("read %s, with %s the root ends at\n%+v\nwant it %s", order, edit.name, got, want)
					}
				}
			}
		})
	}
}

func TestASessionsTodoReopensNoVerifiedCloseOfARootATaskBinds(t *testing.T) {
	t.Parallel()
	history := rootHistory{steps: []rootStep{verifiedClose, editRoot, {status: "todo", session: "ses_other"}}}
	got := endOfHistory(t, linkToATask, history, "in order")
	if got.Ends != "stopped" || !got.ClosedOnChecks || got.Generation != 1 || got.ReadmittedSeq != 0 {
		t.Errorf("the root ends at %+v, want its verified close to stand", got)
	}
}
