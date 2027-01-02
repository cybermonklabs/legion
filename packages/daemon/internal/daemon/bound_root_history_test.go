package daemon

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

var linkToATask = rootEdit{name: "a link to a task", field: "parent", after: liveParent, binds: true}

var renameOfABoundRoot = rootEdit{name: "a rename of a root a task binds", field: "title", before: liveParent, after: liveParent, bound: true}

var taskEdits = []rootEdit{linkToATask, renameOfABoundRoot}

var boundEdits = []rootEdit{
	{name: "a link from a task to no parent", field: "parent", before: liveParent, bound: true, unbinds: true},
	linkToATask,
	renameOfABoundRoot,
}

func sameEndWhereATaskBinds(t *testing.T, edit rootEdit, history rootHistory, order string, free rootEnd) {
	t.Helper()
	want := history.endsIn(order)
	if history.endsBound != "" {
		edit, want = renameOfABoundRoot, history.endsBound
	}
	if want == "" || history.closeUnreadWhereBound && order != "in order" {
		return
	}
	got := endOfHistory(t, edit, history, order)
	if got.Ends != want || got.Failing != "" || got.Kept == free.Kept && got.Carried != free.Carried {
		t.Errorf("with %s the root ends at\n%+v\nwant it %s, and as many kept failures carried as with no task,\n%+v", edit.name, got, want, free)
	}
	if waits := got.ClosedOnChecks && !edit.unbinds; got.Ends == "runs" && got.Start != firstRun && waits == (got.Start == "starts") {
		t.Errorf("with %s the root ends at\n%+v\nwant its start to wait for the task only after a verified close", edit.name, got)
	}
}

func TestASessionsTodoReopensNoVerifiedCloseOfARootATaskBinds(t *testing.T) {
	t.Parallel()
	history := rootHistory{steps: []rootStep{provenClose, editRoot, {status: "todo", session: "ses_other"}}}
	got := endOfHistory(t, linkToATask, history, "in order")
	if got.Ends != "stopped" || !got.ClosedOnChecks || got.Generation != 1 || got.ReadmittedSeq != 0 {
		t.Errorf("the root ends at %+v, want its verified close to stand", got)
	}
}

func TestAPersonsTodoStartsARootParkedAfterACloseThatNeverArrived(t *testing.T) {
	t.Parallel()
	for name, steps := range map[string][]rootStep{
		"a park": {parkRoot, todoRoot},
		"a park and the label removed in one edit, the label again":                {{status: "backlog", unlabels: true}, relabelled, todoRoot},
		"a move to in_progress and the label removed in one edit, the label again": {{status: "in_progress", unlabels: true}, relabelled, todoRoot},
	} {
		for _, edit := range []rootEdit{renameOfAFreeRoot, linkEdits[len(linkEdits)-1], renameOfABoundRoot} {
			t.Run(name+"/"+edit.name, func(t *testing.T) {
				t.Parallel()
				h := newHistoryRig(t, edit)
				serving := h.issue().Generation
				h.store(provenClose)
				for _, step := range steps {
					h.deliver(h.store(step))
					h.admit()
				}
				if got := h.end(); got.Ends != "runs" || !got.Slotted || got.Failing != "" {
					t.Fatalf("a person's todo after %s and a close that never arrived leaves %+v, want the root to run", name, got)
				}
				if err := h.startReadmittedArchitect(serving); err != nil {
					t.Errorf("the start after that todo = %v, want the architect to start", err)
				}
			})
		}
	}
}

func TestAListingOfAnEditKeepsTheVerifiedCloseOfARoot(t *testing.T) {
	t.Parallel()
	for _, edit := range []rootEdit{renameOfAFreeRoot, linkUnderALiveTree, renameOfABoundRoot, linkToATask} {
		t.Run(edit.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, edit)
			h.deliver(h.store(provenClose), h.store(failedCheck))
			h.admit()
			h.store(editRoot)
			h.list(false)
			h.admit()
			if root := h.issue(); !root.VerifiedClosedRoot() {
				t.Fatalf("a listing that shows the edit leaves %+v, want the verified close to stand", root)
			}
			h.store(todoRoot)
			h.list(false)
			h.admit()
			if got := h.end(); got.Ends != "runs" || got.Kept != 1 || got.Carried != 1 || got.Failing != "" {
				t.Errorf("a person's todo then leaves %+v, want the root running with its failed check kept and carried into its next change", got)
			}
		})
	}
}

type unreadableLogBoard struct{ *historyBoard }

func (unreadableLogBoard) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("the log cannot be read")
}

func TestTheHandlersTakeAStopOfARootATaskBindsWithoutItsHistory(t *testing.T) {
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
