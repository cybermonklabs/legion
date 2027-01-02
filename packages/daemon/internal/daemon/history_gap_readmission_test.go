package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type gapReadmissionBoard struct {
	*rootReadmissionBoard
	missing      int64
	refuse       bool
	ranges       atomic.Int64
	refusedEvent atomic.Int64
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

func (b *gapReadmissionBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	if key == xpRoot && id == b.refusedEvent.Load() {
		return nil, false, &dispatch.Error{Status: http.StatusForbidden, Message: "the exact Todo is unavailable"}
	}
	return b.xpBoard.IssueEvent(ctx, key, id)
}

func provePersonalDoneActor(event json.RawMessage) json.RawMessage {
	return json.RawMessage(strings.Replace(string(event), `"actor":{`, `"actor":{"proven":true,`, 1))
}

func TestAuthorizedRootTodoCarriesThePersonalDoneFailureAfterRestart(t *testing.T) {
	t.Parallel()
	const result, commit, check = "7ac44e3d-ff55-4eab-918b-336a1ab25c99", "8d393bec13e211a3d9c8d00b5ea2fa543897ebea", "production"
	ctx := t.Context()
	rig := newXPRig(t, xpShape{})
	if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
		t.Fatal(err)
	}
	rig.board.put(xpRoot, "in_progress", "", true)
	board := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board}, refuse: true}
	rig.w.dispatch, rig.queue.client = board, board
	board.close = storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
		map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
			"close": map[string]any{"disposition": "ordinary", "production_results_pending": true}})
	rig.board.mu.Lock()
	key := gcEventKey{issue: xpRoot, id: board.close.Event}
	rig.board.events[key] = provePersonalDoneActor(rig.board.events[key])
	rig.board.mu.Unlock()
	rig.read(board.close)
	if closed := rig.issue(); closed.Status != record.DoneStatus || closed.ClosedOnChecksAt != nil || closed.Generation != 1 {
		t.Fatalf("personal Done must close the original generation without verified-close state: %+v", closed)
	}
	failure := rig.board.store(xpRoot, "result.recorded", gcPerson,
		map[string]any{"issue": xpRoot, "check_issue": xpRoot, "result_id": result, "check_block_id": check,
			"verdict": "fail", "commit_sha": commit, "after_personal_done": board.close.Revision})
	board.failures = []intake.IssueHint{failure}
	board.todo = storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"},
		map[string]any{"closed_at": nil})

	queue, err := newTaskIssueQueue(rig.w, board, rig.queue.apply)
	if err != nil {
		t.Fatal(err)
	}
	queue.life, queue.lifecycleHandlers = rig.w.life, rig.w.handlers
	rig.w.taskIssues, rig.queue, rig.w.caughtUp = queue, queue, nil
	reconcileRootListing(rig)
	rig.read(board.todo)
	if got := rig.issue(); got.Generation != 2 || got.NextChange != 2 || got.ReadmittedSeq != board.todo.Revision || got.ClosedOnChecksAt != nil {
		t.Fatalf("authorized Todo and replay must start one next change without a verified close: %+v", got)
	}
	failures, err := store.ReadOnly(ctx, rig.pool, "read the next change's failed checks", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
		return record.NewStore().OpenDefects(ctx, tx, xpRoot)
	})
	if err != nil || !slices.ContainsFunc(failures, func(got record.Defect) bool {
		return got.Kind == record.DefectKindCheck && got.Result == result && got.Head == commit && got.Check == check && got.CarriedBy == 2
	}) {
		t.Fatalf("the next change must carry the exact production failure: %+v (%v)", failures, err)
	}
}

func TestAListingReadmitsARootAcrossAGapAfterItsVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                                  string
		legacy, held, refuse, missedClose     bool
		listClose, closeOnly, restart, direct bool
		refuseExact, refuseClose              bool
		missing                               int64
	}{
		{name: "complete history"},
		{name: "older Dispatch with complete history", legacy: true},
		{name: "the range omits the close", missing: 2},
		{name: "the range omits the priority edit", missing: 3},
		{name: "a held root with a missing edit", missing: 3, held: true},
		{name: "closed listing with event ranges refused", refuse: true, listClose: true, closeOnly: true},
		{name: "Todo after a status-only close listing", refuse: true, listClose: true},
		{name: "Todo after a status-only close listing and restart", refuse: true, listClose: true, restart: true},
		{name: "direct Todo after a status-only close listing and restart", refuse: true, listClose: true, restart: true, direct: true},
		{name: "direct Todo after a status-only close when the exact close is unavailable", refuse: true, listClose: true, restart: true, direct: true, refuseClose: true},
		{name: "missed close and Todo with event ranges refused", refuse: true, missedClose: true},
		{name: "missed close and Todo after restart with event ranges refused", refuse: true, missedClose: true, restart: true},
		{name: "missed close and Todo with the exact Todo unavailable", refuseExact: true, missedClose: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			board := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board, legacy: tc.legacy},
				missing: tc.missing, refuse: tc.refuse}
			rig.w.dispatch, rig.queue.client = board, board
			closed := storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
				map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
					"close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}})
			board.close = closed
			if tc.listClose {
				reconcileRootListing(rig)
				got := rig.issue()
				if got.Status != record.DoneStatus || got.DispatchStatus != record.DoneStatus || got.ClosedOnChecksAt != nil ||
					got.LastDispatchSeq != closed.Revision || got.Generation != 1 || board.ranges.Load() != 0 || rig.queue.owesRetry() {
					t.Fatalf("the listing must record only the closed status without reading history: %+v, ranges=%d", got, board.ranges.Load())
				}
				if tc.closeOnly {
					return
				}
			} else if !tc.missedClose {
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
			board.todo = todo
			if tc.refuseExact {
				board.refusedEvent.Store(todo.Event)
			}
			if tc.refuseClose {
				board.refusedEvent.Store(closed.Event)
			}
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
				var hasTodo bool
				for _, raw := range page.Events {
					var event struct {
						ID int64 `json:"id"`
					}
					if err := json.Unmarshal(raw, &event); err != nil || event.ID == omitted.Event {
						t.Fatalf("the range still has the omitted event %d: %s, %v", omitted.Event, raw, err)
					}
					hasTodo = hasTodo || event.ID == todo.Event
				}
				if !hasTodo {
					t.Fatal("the gapped range does not contain Todo")
				}
				if _, found, err := board.IssueEvent(ctx, xpRoot, omitted.Event); err != nil || !found {
					t.Fatalf("the exact event %d remains available: found=%t, error=%v", omitted.Event, found, err)
				}
			}
			if tc.restart {
				queue, err := newTaskIssueQueue(rig.w, board, rig.queue.apply)
				if err != nil {
					t.Fatal(err)
				}
				queue.life, queue.lifecycleHandlers = rig.w.life, rig.w.handlers
				rig.w.taskIssues, rig.queue = queue, queue
				rig.w.caughtUp = nil
			}
			reads := board.ranges.Load()
			if tc.direct {
				rig.read(todo)
			} else {
				reconcileRootListing(rig)
				if tc.listClose {
					rig.pass()
					rig.settle()
				}
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision || got.LastDispatchSeq != todo.Revision ||
				(got.ClosedOnChecksAt != nil) == tc.listClose || got.StoppedBy != "" {
				t.Fatalf("listing did not admit generation 2 at Todo %d with the expected close evidence: %+v", todo.Revision, got)
			}
			board.refusedEvent.Store(0)
			rig.read(todo)
			if ranges := board.ranges.Load() - reads; (ranges > 0) != (tc.legacy || tc.refuseExact) {
				t.Errorf("listing and delivery read %d event ranges, expected ordered fallback %t", ranges, tc.legacy || tc.refuseExact)
			}
			if got := rig.issue(); got.Generation != 2 || got.ReadmittedSeq != todo.Revision ||
				got.LastDispatchSeq != todo.Revision || rig.queue.owesRetry() {
				t.Fatalf("late delivery moved the readmission at Todo %d or left a retry: %+v", todo.Revision, got)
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

func TestAStatusOnlyCloseWaitsWhenItsTodoCannotBeRead(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"reload", "a Todo notice with a later workflow revision"} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			gap := &gapReadmissionBoard{rootReadmissionBoard: &rootReadmissionBoard{xpBoard: rig.board}, refuse: true}
			rig.w.dispatch, rig.queue.client = gap, gap
			park := storeReadmissionHistoryMove(rig.board, "issue.updated", "backlog", gcPerson, []string{"status"}, nil)
			close := storeReadmissionHistoryMove(rig.board, "issue.closed", record.DoneStatus, gcPerson, []string{"status", "closed_at"},
				map[string]any{"closed_at": time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC),
					"close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"}})
			gap.close = close
			reconcileRootListing(rig)
			if got := rig.issue(); got.Status != record.DoneStatus || got.ClosedOnChecksAt != nil || got.StoppedBy != "" ||
				got.LastDispatchSeq != close.Revision || got.Generation != 1 {
				t.Fatalf("expected a status-only close before Todo: %+v", got)
			}

			todo := storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
			gap.todo = todo
			gap.refusedEvent.Store(todo.Event)
			person := report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID}
			board := &gapStoppedRootBoard{
				gapReadmissionBoard: gap,
				park: report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "backlog", Cause: "backlog", Labeled: true, Actor: person},
				todo: report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "todo", Labeled: true, Actor: person, ClearsSeq: park.Revision},
			}
			rig.w.dispatch, rig.queue.client = board, board
			hint := todo
			if kind == "reload" {
				hint = intake.IssueHint{Issue: xpRoot, Revision: todo.Revision, Reload: true}
			} else {
				storeReadmissionHistoryMove(rig.board, "issue.updated", "todo", gcPerson, []string{"title"}, map[string]any{"title": "Revised title"})
			}
			reads := gap.ranges.Load()
			if err := rig.queue.reconcile(ctx, hint); err == nil {
				t.Error("the worker settled the Todo despite the unavailable reads")
			}
			if kind == "reload" && gap.ranges.Load() == reads {
				t.Error("the worker did not fall back to ordered history when the exact Todo was unavailable")
			}
			if got := rig.issue(); got.Status != record.DoneStatus || got.Generation != 1 || got.ReadmittedSeq != 0 ||
				got.LastDispatchSeq != close.Revision || got.ClosedOnChecksAt != nil {
				t.Errorf("the unread Todo changed the closed run: %+v", got)
			}
			id := intake.DispatchEventID(todo.Event)
			applied, err := intake.Applied(ctx, rig.pool, "dispatch", []string{id})
			if err != nil || applied[id] {
				t.Errorf("the worker recorded the unread Todo as applied: %v, %v", applied, err)
			}
		})
	}
}

func TestAStoppedRootTakesAPersonsTodoAfterAMissingEdit(t *testing.T) {
	t.Parallel()
	for _, first := range []string{"listing", "delivery"} {
		t.Run(first, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			rig.board.put(xpRoot, "in_progress", "", true)
			base := &rootReadmissionBoard{xpBoard: rig.board}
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
				gapReadmissionBoard: &gapReadmissionBoard{rootReadmissionBoard: base, missing: edit.Revision},
				park: report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "backlog", Cause: "backlog", Labeled: true, Actor: person},
				todo: report.TaskLifecycleEvent{ID: todo.Event, Seq: todo.Revision, By: xpRoot, BySeq: park.Revision,
					Status: "todo", Labeled: true, Actor: person, ClearsSeq: park.Revision},
			}
			rig.w.dispatch, rig.queue.client = board, board
			if first == "listing" {
				reconcileRootListing(rig)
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

func TestWorkflowReadmissionFiltersLinkedRoots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, tree, parent string
		bound              bool
		parentChange       int64
		keep               bool
	}{
		{name: "unlinked root", tree: xpRoot, parentChange: 3, keep: true},
		{name: "local parent", tree: xpRoot, parent: xpParent},
		{name: "task binding", tree: xpRoot, bound: true},
		{name: "parent edited after close", tree: xpRoot, parentChange: 5},
		{name: "bound child", tree: xpParent, parent: xpParent, bound: true, parentChange: 5, keep: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := &record.Issue{Key: xpRoot, Tree: tc.tree, Parent: record.ParentOf(tc.parent)}
			receipt := &report.TaskReadmission{Close: &report.TaskLifecycleEventRef{ID: 7003, Seq: 4}, ParentChangeSeq: tc.parentChange}
			shown := dispatch.WorkflowSnapshot{Issue: xpRoot, Lifecycle: &report.TaskLifecycle{CloseSeq: 4, Readmission: receipt}}
			if tc.bound {
				shown.Parent = &dispatch.WorkflowTaskReference{Issue: xpParent, TaskKey: "child"}
			}
			got := workflowReadmissionForIssue(shown, local)
			if got.Lifecycle.CloseSeq != 4 || shown.Lifecycle.Readmission != receipt ||
				(got.Lifecycle.Readmission != nil) != tc.keep {
				t.Fatalf("kept receipt %t, want %t, or changed original lifecycle: %+v", got.Lifecycle.Readmission != nil, tc.keep, shown.Lifecycle)
			}
		})
	}
}
