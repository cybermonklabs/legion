package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type gapReadmissionBoard struct {
	*readmissionHistoryBoard
	missing int64
	refuse  bool
	ranges  atomic.Int64
}

func (b *gapReadmissionBoard) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	page, err := b.xpBoard.EventsPage(ctx, key, after)
	if err != nil || key != xpRoot {
		return page, err
	}
	b.ranges.Add(1)
	if b.refuse {
		return dispatch.EventPage{}, &dispatch.Error{Status: http.StatusForbidden, Message: "the event range is unavailable"}
	}
	for i, raw := range page.Events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		if event.Seq == b.missing {
			page.Events = slices.Delete(page.Events, i, i+1)
			break
		}
	}
	return page, nil
}

func (b *gapReadmissionBoard) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	page, err := b.EventsPage(ctx, key, after)
	return page.Events, err
}

func TestAClosedListingTakesTheVerifiedCloseWhenDispatchRefusesEventRanges(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newXPRig(t, xpShape{})
	if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
		t.Fatal(err)
	}
	rig.board.put(xpRoot, "in_progress", "", true)
	board := &gapReadmissionBoard{readmissionHistoryBoard: newReadmissionHistoryBoard(t, rig, false), refuse: true}
	rig.w.dispatch, rig.queue.client = board, board
	closed := storeReadmissionHistoryClose(rig.board)
	rows, err := board.ListIssues(ctx, rig.w.dispatchProject, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := rig.w.reconcileTaskAdmission(ctx, rows, false); err != nil {
		t.Fatal(err)
	}
	rig.settle()
	if got := rig.issue(); !got.VerifiedClosedRoot() || got.LastDispatchSeq != closed.Revision {
		t.Fatalf("listing did not take the verified close at %d: %+v", closed.Revision, got)
	}
	if reads := board.ranges.Load(); reads != 0 || rig.queue.owesRetry() {
		t.Fatalf("listing read %d unavailable ranges and owes retry %t", reads, rig.queue.owesRetry())
	}
}

func TestAListingReadmitsARootAcrossAGapAfterItsVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                 string
		legacy               bool
		missing              int64
		held, linked, missed bool
	}{
		{name: "complete history"},
		{name: "older Dispatch with complete history", legacy: true},
		{name: "the range omits the close", missing: 2},
		{name: "the range omits the priority edit", missing: 3},
		{name: "a held root with a missing edit", missing: 3, held: true},
		{name: "a plain-linked root whose close and Todo were missed", missing: 3, linked: true, missed: true},
		{name: "a linked root on older Dispatch with complete history", legacy: true, linked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			var parent string
			if tc.linked {
				parent = "LEGION-541"
				rig.board.put(parent, "in_progress", "", false)
			}
			if _, err := rig.pool.Exec(ctx, `update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", parent, true)
			board := &gapReadmissionBoard{readmissionHistoryBoard: newReadmissionHistoryBoard(t, rig, tc.legacy), missing: tc.missing}
			rig.w.dispatch, rig.queue.client = board, board
			closed := storeReadmissionHistoryClose(rig.board)
			if !tc.missed {
				rig.read(closed)
				if got := rig.issue(); !got.VerifiedClosedRoot() || got.LastDispatchSeq != closed.Revision || got.Generation != 1 {
					t.Fatalf("the daemon did not observe the verified close: %+v", got)
				}
			}
			if tc.held {
				if _, err := rig.pool.Exec(ctx, `update issues set stopped_by = key, stop_seq = $2 where key = $1`, xpRoot, closed.Revision); err != nil {
					t.Fatal(err)
				}
			}
			edit := storeReadmissionHistoryMove(rig.board, "issue.updated", record.DoneStatus, dispatch.Actor{Kind: "session", ID: "ses_other"},
				[]string{"priority"}, map[string]any{"priority": "high"})
			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
			if closed.Revision != 2 || edit.Revision != 3 || todo.Revision != 4 {
				t.Fatalf("expected close, edit and Todo at revisions 2, 3 and 4: %v %v %v", closed, edit, todo)
			}
			if tc.missing != 0 {
				omitted := closed
				if tc.missing == edit.Revision {
					omitted = edit
				}
				page, err := board.EventsPage(ctx, xpRoot, tc.missing-1)
				if err != nil {
					t.Fatal(err)
				}
				for _, raw := range page.Events {
					var event struct {
						ID int64 `json:"id"`
					}
					if err := json.Unmarshal(raw, &event); err != nil || event.ID == omitted.Event {
						t.Fatalf("the range still has the omitted event %d: %s, %v", omitted.Event, raw, err)
					}
				}
				if _, found, err := board.IssueEvent(ctx, xpRoot, omitted.Event); err != nil || !found {
					t.Fatalf("the exact event %d remains available: found=%t, error=%v", omitted.Event, found, err)
				}
			}
			reads := board.ranges.Load()
			rows, err := board.ListIssues(ctx, rig.w.dispatchProject, nil)
			if err != nil {
				t.Fatal(err)
			}
			if err := rig.w.reconcileTaskAdmission(ctx, rows, false); err != nil {
				t.Fatal(err)
			}
			rig.settle()
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision || got.LastDispatchSeq != todo.Revision {
				t.Fatalf("listing left generation %d, readmission %d and cursor %d instead of starting generation 2 on Todo %d",
					got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, todo.Revision)
			}
			rig.read(todo)
			if !tc.legacy && board.ranges.Load() != reads {
				t.Errorf("listing and delivery read %d event ranges after the verified close", board.ranges.Load()-reads)
			}
			if got := rig.issue(); got.Generation != 2 || rig.queue.owesRetry() {
				t.Fatalf("late delivery did not settle in generation 2: generation=%d, owes retry=%t", got.Generation, rig.queue.owesRetry())
			}
		})
	}
}

type gapStoppedRootBoard struct {
	*gapReadmissionBoard
	park, todo report.TaskLifecycleEvent
}

func (b *gapStoppedRootBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.gapReadmissionBoard.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		snapshot.Lifecycle.Last, snapshot.Lifecycle.Resumed = &b.park, &b.todo
	}
	return snapshot, err
}

func TestAStoppedRootTakesAPersonsTodoAfterAMissingEdit(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"listing", "delivery", "refused linked admission"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			var parent string
			if first == "refused linked admission" {
				parent = "LEGION-541"
				rig.board.put(parent, "in_progress", "", false)
			}
			if _, err := rig.pool.Exec(ctx, `update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", parent, true)
			base := newReadmissionHistoryBoard(t, rig, false)
			rig.w.dispatch, rig.queue.client = base, base
			park := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"status"}, nil)
			rig.read(park)
			if got := rig.issue(); got.StoppedBy != xpRoot || got.LastDispatchSeq != park.Revision {
				t.Fatalf("the daemon did not observe the park: %+v", got)
			}
			edit := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"title"}, map[string]any{"title": "Revised title"})
			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status"}, nil)
			person := report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID}
			board := &gapStoppedRootBoard{
				gapReadmissionBoard: &gapReadmissionBoard{readmissionHistoryBoard: base, missing: edit.Revision},
				park: report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "backlog", Cause: "backlog", Labeled: true, Actor: person, Parent: parent},
				todo: report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "todo", Labeled: true, Actor: person, ClearsSeq: park.Revision, Parent: parent},
			}
			rig.w.dispatch, rig.queue.client = board, board
			if first == "refused linked admission" {
				handlers := rig.queue.lifecycleHandlers
				rig.queue.lifecycleHandlers = []intake.Handler{rig.w.engine}
				err := rig.queue.reconcile(ctx, todo)
				rig.queue.lifecycleHandlers = handlers
				if err == nil || !strings.Contains(err.Error(), "the Todo did not readmit generation") {
					t.Fatalf("the stop release must fail when admission refuses the Todo, got %v", err)
				}
				if got := rig.issue(); got.StoppedBy != xpRoot || got.Generation != 1 || got.LastDispatchSeq != park.Revision {
					t.Fatalf("the refused admission changed the held root: %+v", got)
				}
				id := intake.DispatchEventID(todo.Event)
				if applied, err := intake.Applied(ctx, rig.pool, "dispatch", []string{id}); err != nil || applied[id] {
					t.Fatalf("the refused admission applied the Todo receipt: %v, %v", applied, err)
				}
			}
			if first == "listing" {
				rows, err := board.ListIssues(ctx, rig.w.dispatchProject, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := rig.w.reconcileTaskAdmission(ctx, rows, false); err != nil {
					t.Fatal(err)
				}
				rig.settle()
			} else {
				rig.read(todo)
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision || got.StoppedBy != "" {
				t.Fatalf("%s left the root stopped or did not readmit at Todo %d: %+v", first, todo.Revision, got)
			}
			rig.read(todo)
			if reads := board.ranges.Load(); reads != 0 || rig.queue.owesRetry() {
				t.Fatalf("%s and repeat delivery read %d ranges and owe retry %t", first, reads, rig.queue.owesRetry())
			}
		})
	}
}
