package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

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

type unreadableLogBoard struct{ *historyBoard }

func (unreadableLogBoard) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("the log cannot be read")
}

func TestADeliveredStopOfARootATaskBindsNeedsNoReadOfItsLog(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]rootStep{"a park": parkRoot, "a move to triage": {status: "triage"}, "the label removed": {unlabels: true}} {
		for _, root := range []struct {
			name  string
			bound bool
			ends  string
		}{{"a task binds the root", true, "stopped"}, {"the root has only a link", false, "runs"}} {
			t.Run(name+", "+root.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, rootEdit{field: "title", before: liveParent, after: liveParent, bound: root.bound})
				h.w.dispatch = unreadableLogBoard{h.served}
				h.store(editRoot)
				hint := h.store(stop)
				stored, _, err := h.board.IssueEvent(t.Context(), xpRoot, hint.Event)
				if err != nil {
					t.Fatal(err)
				}
				event, _, err := intake.DecodeDispatchEvent("LEGION", xpRoot, stored)
				if err != nil {
					t.Fatal(err)
				}
				prepared, err := h.w.prepareObserved(t.Context(), event.(intake.DispatchIssue))
				if err != nil {
					t.Fatal(err)
				}
				applyFact(t, h.pool, "dispatch", intake.DispatchEventID(hint.Event), prepared, h.w.handlers...)
				if got := h.end(); got.Ends != root.ends {
					t.Errorf("after the event of the stop the root ends at\n%+v\nwant it %s", got, root.ends)
				}
			})
		}
	}
}
