package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type probeRedGap struct {
	*historyBoard
	lacks int64
}

func (b probeRedGap) without(events []json.RawMessage) []json.RawMessage {
	return slices.DeleteFunc(slices.Clone(events), func(raw json.RawMessage) bool {
		var event struct {
			Seq int64 `json:"seq"`
		}
		return json.Unmarshal(raw, &event) == nil && event.Seq == b.lacks
	})
}

func (b probeRedGap) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.historyBoard.EventsPage(ctx, key, after)
	if key == xpRoot {
		page.Events = b.without(page.Events)
	}
	return page, err
}

func (b probeRedGap) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	events, err := b.historyBoard.EventsAfter(ctx, key, after)
	if key == xpRoot {
		events = b.without(events)
	}
	return events, err
}

func TestProbeRedRows(t *testing.T) {
	t.Parallel()
	free := rootEdit{name: "free", field: "title"}
	link := rootEdit{name: "link live", field: "parent", after: liveParent}
	idle := rootEdit{name: "link idle", field: "parent", after: idleParent}
	person, some := rootStep{status: "in_progress"}, rootStep{status: "in_progress", session: "ses_other"}
	control := rootStep{status: "todo", session: "ses_controller", role: "controller"}
	asked := rootStep{status: "todo", session: dispatch.DaemonSession(xpRoot), asked: true}
	for _, row := range []struct {
		name  string
		known int
		edits []rootEdit
		steps []rootStep
		order []string
	}{
		{"V Ip Tc C", 0, []rootEdit{free, link, idle}, []rootStep{provenClose, person, control, editRoot}, []string{"in order", "by a listing after each step", "only by listings"}},
		{"V Is Tc C", 0, []rootEdit{free, link, idle}, []rootStep{provenClose, some, control, editRoot}, []string{"in order", "by a listing after each step", "only by listings"}},
		{"U V", 0, []rootEdit{free}, []rootStep{{unlabels: true}, provenClose}, []string{"in order", "only by listings", "by a listing after each step"}},
		{"known P, Ta C P", 1, []rootEdit{free, link}, []rootStep{parkRoot, asked, editRoot, parkRoot}, []string{"in order", "in order, each todo lost"}},
		{"known P, Ta C P T", 1, []rootEdit{free, link}, []rootStep{parkRoot, asked, editRoot, parkRoot, todoRoot}, []string{"in order", "in order, each todo lost"}},
		{"known P, C T O Ts", 1, []rootEdit{free, link}, []rootStep{parkRoot, editRoot, todoRoot, otherClose, {status: "todo", session: "ses_other"}}, []string{"in order", "in order, each todo lost"}},
	} {
		for _, edit := range row.edits {
			for _, order := range row.order {
				t.Run(row.name+"/"+edit.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					got := endOfHistory(t, edit, rootHistory{known: row.known, steps: row.steps}, order)
					t.Errorf("ZZR %s|%s|%s|%+v", row.name, edit.name, order, got)
				})
			}
		}
	}
	for _, edit := range []rootEdit{free, {name: "linked", field: "title", before: liveParent, after: liveParent}} {
		t.Run("gate/"+edit.name, func(t *testing.T) {
			t.Parallel()
			h := newHistoryRig(t, edit)
			serving := h.issue().Generation
			for _, step := range []rootStep{provenClose, todoRoot} {
				h.deliver(h.store(step))
				h.admit()
			}
			before := h.issue()
			board := probeRedGap{h.served, before.LastDispatchSeq + 1}
			h.w.dispatch, h.queue.client = board, board
			h.storeAll([]rootStep{editRoot, editRoot})
			t.Errorf("ZZR gate|%s|readmitted %t|start = %v", edit.name, before.Readmitted() != nil, h.startReadmittedArchitect(serving))
		})
	}
	for name, failure := range map[string]error{
		"plain": errors.New("Dispatch history is unavailable"),
		"503":   &dispatch.Error{Status: http.StatusServiceUnavailable, Code: "UNAVAILABLE", Message: "try again"},
		"403":   &dispatch.Error{Status: http.StatusForbidden, Code: "FORBIDDEN", Message: "no"},
	} {
		t.Run("standing/"+name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			useStandingStatusWorker(t, rig)
			rig.client.move(t, reconcileRunning, "title", func(issue *dispatch.IssueSummary) { issue.Title = "The title Dispatch shows" })
			rig.client.move(t, reconcileRunning, "status", func(issue *dispatch.IssueSummary) { issue.Status = "needs_review" })
			rig.client.logErrs = map[string]error{reconcileRunning: failure}
			left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			got := readIssue(t, rig.w.pool, reconcileRunning)
			t.Errorf("ZZR standing|%s|revision %d status %q|owed by the reconcile %t, by the worker %v", name, got.LastDispatchSeq, got.DispatchStatus, left.issues[reconcileRunning], rig.w.taskIssues.retryReads)
			delete(rig.client.logErrs, reconcileRunning)
			left = rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
			got = readIssue(t, rig.w.pool, reconcileRunning)
			t.Errorf("ZZR standing|%s|after the next listing: revision %d status %q owed %t", name, got.LastDispatchSeq, got.DispatchStatus, left.issues[reconcileRunning])
		})
	}
}
