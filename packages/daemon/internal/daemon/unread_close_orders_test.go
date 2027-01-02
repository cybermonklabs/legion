package daemon

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type unreadCloseOrdersBoard struct {
	*xpBoard
	disposition string
	readmission bool
}

func (b unreadCloseOrdersBoard) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, issue)
	if err != nil || issue != xpRoot || snapshot.Revision < 2 {
		return snapshot, err
	}
	park := map[string]any{"event_id": 7001, "sequence": 2, "cause": "backlog", "by": xpRoot, "by_seq": 2,
		"actor": gcPerson, "status": "backlog", "labeled": true}
	lifecycle := map[string]any{"last": park, "holding": park, "hold_sequence": 2}
	if b.readmission {
		lifecycle["readmission"] = map[string]int64{}
	}
	if snapshot.Revision >= 3 {
		lifecycle["holding"], lifecycle["hold_sequence"] = nil, 0
		lifecycle["resumed"] = map[string]any{"event_id": 7002, "sequence": 3, "by": xpRoot, "by_seq": 2,
			"actor": gcPerson, "status": "todo", "labeled": true, "clears_sequence": 2}
	}
	if b.disposition != "" && snapshot.Revision >= 4 {
		lifecycle["close_sequence"] = 4
		lifecycle["readmission"] = map[string]any{"root_start_fence_seq": 4}
		if b.disposition == "verified" {
			readmission := map[string]any{"close": map[string]any{"event_id": 7003, "sequence": 4},
				"close_was_root": true, "root_start_fence_seq": 4}
			if snapshot.Revision >= 6 {
				readmission["root_start_fence_seq"], readmission["invalid_root_move_seq"] = 6, 6
			}
			lifecycle["readmission"] = readmission
		}
	}
	payload, err := json.Marshal(map[string]any{"lifecycle": lifecycle})
	if err != nil {
		return snapshot, err
	}
	err = json.Unmarshal(payload, &snapshot)
	return snapshot, err
}

func (b unreadCloseOrdersBoard) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	row, err := b.xpBoard.IssueRow(ctx, issue)
	if err == nil {
		row.Project, _, _ = strings.Cut(issue, "-")
	}
	return row, err
}

func (b unreadCloseOrdersBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	rows, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, rows), err
}

func TestAnUnreadCloseDoesNotLeaveTheIssueWorkerRetrying(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, order, disposition string
	}{
		{"late", "late", "ordinary"},
		{"newest first", "newest first", "ordinary"},
		{"after listing", "after listing", "ordinary"},
		{"after listing and admission", "after listing and admission", "ordinary"},
		{"after restart", "after restart", "ordinary"},
		{"verified late", "late", "verified"},
		{"verified newest first", "newest first", "verified"},
		{"verified after listing", "after listing", "verified"},
		{"verified after listing and admission", "after listing and admission", "verified"},
		{"verified after restart", "after restart", "verified"},
		{"verified close and later In Progress seen only by listing", "listing only", "verified"},
		{"late without a close", "late", ""},
		{"listing without a close", "listing only", ""},
		{"older Dispatch listing without a close", "legacy listing only", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newXPRig(t, xpShape{})
			if _, err := r.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			r.board.put(xpRoot, "in_progress", "", true)
			board := unreadCloseOrdersBoard{xpBoard: r.board, disposition: tc.disposition, readmission: tc.order == "listing only"}
			r.w.dispatch, r.queue.client = board, board
			store := func(kind, status string, actor dispatch.Actor, changed []string, extra map[string]any) intake.IssueHint {
				payload := map[string]any{"key": xpRoot, "title": xpRoot, "status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel},
					"resolved_repo": gcRepo, "changed": changed, "parent": nil}
				for key, value := range extra {
					payload[key] = value
				}
				r.board.setStatus(xpRoot, status)
				hint := r.board.store(xpRoot, kind, actor, payload)
				hint.Lifecycle = slices.Contains(changed, "status") && (status == "todo" || status == "backlog")
				return hint
			}
			deliver := func(hint intake.IssueHint) {
				t.Helper()
				answered := make(chan error, 1)
				retry := r.queue.retryAfter(ctx, hint)
				if !r.queue.offer(ctx, hint, func(err error) { retry(err); answered <- err }) {
					t.Fatalf("the worker did not accept revision %d", hint.Revision)
				}
				if err := testwait.Receive(t, "the worker to answer the event", answered); err != nil {
					t.Errorf("worker at revision %d: %v", hint.Revision, err)
				}
				r.settle()
			}
			admit := func() {
				t.Helper()
				r.pass()
				drainFixtureRank(t, r.pool, r.w.admission, board, r.w.handlers...)
				r.settle()
			}
			list := func(boot bool) {
				t.Helper()
				rows, err := board.ListIssues(ctx, r.w.dispatchProject, nil)
				if err != nil {
					t.Fatal(err)
				}
				if err := r.w.reconcileTaskAdmission(ctx, rows, boot); err != nil {
					t.Fatal(err)
				}
				r.settle()
			}
			park := store("issue.updated", "backlog", gcPerson, []string{"status"}, nil)
			deliver(park)
			admit()
			if got := r.issue(); got.StoppedBy != xpRoot || got.StopSeq != park.Revision || got.LastDispatchSeq != park.Revision {
				t.Fatalf("premise: the daemon did not take the person's park: %+v", got)
			}
			todo := store("issue.updated", "todo", gcPerson, []string{"status"}, nil)
			hints := []intake.IssueHint{todo}
			status := "todo"
			changed := []string{"status"}
			if tc.disposition != "" {
				status = record.DoneStatus
				changed = append(changed, "closed_at")
				var request any
				if tc.disposition == "verified" {
					request = "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"
				}
				hints = append(hints, store("issue.closed", status, gcPerson, []string{"status"}, map[string]any{
					"closed_at": time.Now().UTC(), "close": map[string]any{"disposition": tc.disposition, "request_id": request}}))
			}
			edit := store("issue.updated", status, gcPerson, []string{"title"}, map[string]any{"title": "Edited after Todo"})
			progress := store("issue.updated", "in_progress", dispatch.Actor{Kind: "session", ID: "ses_other"}, changed, map[string]any{"closed_at": nil})
			if park.Event != 7001 || park.Revision != 2 || todo.Event != 7002 || todo.Revision != 3 ||
				edit.Revision != int64(len(hints)+3) || progress.Revision != edit.Revision+1 {
				t.Fatalf("test events differ from the workflow projection: %v", append(hints, edit, progress))
			}
			hints = append(hints, edit, progress)
			switch tc.order {
			case "listing only", "legacy listing only":
				hints = nil
			case "newest first":
				slices.Reverse(hints)
			case "after listing":
				list(false)
			case "after listing and admission":
				list(false)
				admit()
			case "after restart":
				queue, err := newTaskIssueQueue(r.w, board, r.queue.apply)
				if err != nil {
					t.Fatal(err)
				}
				queue.life, queue.lifecycleHandlers = r.w.life, r.w.handlers
				r.w.taskIssues, r.queue = queue, queue
				r.w.caughtUp = nil
				list(true)
				if err := r.w.catchUpAwaiting(ctx); err != nil {
					t.Fatal(err)
				}
				deliver(intake.IssueHint{Issue: xpRoot, Revision: progress.Revision, Reload: true})
			}
			for _, hint := range hints {
				deliver(hint)
			}
			list(false)
			admit()
			for range 4 {
				if r.w.owesIssueReconcile() {
					r.w.reconcileOwed(ctx)
				}
				if !r.queue.owesRetry() {
					break
				}
				r.queue.retry(ctx)
				r.settle()
			}
			got := r.issue()
			t.Logf("%s: phase=%s status=%s stopped_by=%q generation=%d cursor=%d owes_retry=%t slotted=%t", tc.name,
				got.Phase, got.Status, got.StoppedBy, got.Generation, got.LastDispatchSeq, r.queue.owesRetry(), r.slotted())
			if r.queue.owesRetry() {
				t.Error("the worker still owes a read of the unchanged Dispatch issue")
			}
			if tc.disposition != "" && got.StoppedBy != xpRoot {
				t.Errorf("the root lost the person's park at %d: %+v", park.Revision, got)
			}
			if tc.disposition == "verified" && tc.order == "listing only" {
				if got.ClosedOnChecksAt != nil || got.Status != "backlog" || got.LastDispatchSeq != park.Revision ||
					got.Generation != 1 || got.ReadmittedSeq != 0 {
					t.Errorf("the open listing changed the held run: %+v", got)
				}
				return
			}
			if tc.order == "legacy listing only" {
				if got.StoppedBy != xpRoot || got.Generation != 1 || got.LastDispatchSeq != park.Revision || got.ReadmittedSeq != 0 {
					t.Errorf("the older Dispatch listing changed the held root: %+v", got)
				}
			} else if tc.disposition == "" && (got.StoppedBy != "" || got.Generation != 2 || got.ReadmittedSeq != todo.Revision) {
				t.Errorf("the root did not readmit on the person's Todo at revision %d: %+v", todo.Revision, got)
			}
			if tc.disposition == "verified" && (got.Status != record.DoneStatus || got.ClosedOnChecksAt == nil ||
				got.Generation != 1 || got.LastDispatchSeq != 4) {
				t.Errorf("the worker did not keep the verified close at revision 4: %+v", got)
			}
		})
	}
}
