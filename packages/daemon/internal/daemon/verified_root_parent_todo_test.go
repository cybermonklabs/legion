package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type rootReadmissionBoard struct {
	*xpBoard
	legacy            bool
	personal          bool
	previousVerified  int64
	parentAtClose     string
	close, link, todo intake.IssueHint
	failures          []intake.IssueHint
}

func (b *rootReadmissionBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		row.Project, _, _ = strings.Cut(key, "-")
	}
	return row, err
}

func (b *rootReadmissionBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	listed, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, listed), err
}

func (b *rootReadmissionBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	if err != nil || key != xpRoot || b.legacy {
		return snapshot, err
	}
	ref := func(hint intake.IssueHint) map[string]int64 {
		return map[string]int64{"event_id": hint.Event, "sequence": hint.Revision}
	}
	readmission := map[string]any{
		"close_was_root":                   b.close.Event != 0 && b.parentAtClose == "",
		"parent_change_seq":                b.link.Revision,
		"previous_verified_root_close_seq": b.previousVerified,
		"root_start_fence_seq":             max(b.close.Revision, b.link.Revision, b.todo.Revision),
	}
	if b.close.Event != 0 {
		kind := "close"
		if b.personal {
			kind = "personal_close"
		}
		readmission[kind] = ref(b.close)
	}
	if b.todo.Event != 0 {
		readmission["close_clear"] = ref(b.todo)
		if b.link.Event == 0 {
			readmission["todo"] = ref(b.todo)
		}
	}
	if len(b.failures) != 0 {
		failures := make([]map[string]int64, 0, len(b.failures))
		for _, failure := range b.failures {
			failures = append(failures, ref(failure))
		}
		readmission["failures"] = failures
	}
	payload, err := json.Marshal(map[string]any{"lifecycle": map[string]any{
		"close_sequence": b.close.Revision,
		"readmission":    readmission,
	}})
	if err != nil {
		return snapshot, err
	}
	err = json.Unmarshal(payload, &snapshot)
	return snapshot, err
}

func storeReadmissionHistoryMove(board *xpBoard, kind, status string, actor dispatch.Actor, changed []string, extra map[string]any) intake.IssueHint {
	board.setStatus(xpRoot, status)
	board.mu.Lock()
	parent := record.ParentOf(board.issues[xpRoot].parent)
	board.mu.Unlock()
	payload := map[string]any{"key": xpRoot, "title": xpRoot, "status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel},
		"resolved_repo": gcRepo, "changed": changed, "parent": parent}
	for key, value := range extra {
		payload[key] = value
	}
	return board.store(xpRoot, kind, actor, payload)
}

func reconcileRootListing(rig *xpRig) {
	rig.t.Helper()
	ctx := rig.t.Context()
	rows, err := rig.w.dispatch.ListIssues(ctx, rig.w.dispatchProject, nil)
	if err != nil {
		rig.t.Fatal(err)
	}
	if err := rig.w.reconcileTaskAdmission(ctx, rows, false); err != nil {
		rig.t.Fatal(err)
	}
	rig.settle()
}

func TestVerifiedRootParentTodo(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name                        string
		parentAtClose, parentAtTodo string
		bound, listingsOnly         bool
		generation                  uint64
	}{
		{name: "bound-before-close", parentAtClose: xpParent, parentAtTodo: xpParent, bound: true, generation: 2},
		{name: "plain-link-after-close", parentAtTodo: xpParent, generation: 2},
		{name: "link-removed-while-closed", parentAtClose: xpParent, generation: 1},
		{name: "link-changed-after-close", parentAtClose: xpParent, parentAtTodo: "ACME-3", generation: 2},
		{name: "link-set-after-close", parentAtTodo: xpParent, listingsOnly: true, generation: 2},
	} {
		deliveries := []string{"direct", "missed"}
		if history.listingsOnly {
			deliveries = []string{"listing-only"}
		}
		for _, delivery := range deliveries {
			t.Run(history.name+"/"+delivery, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				rig := newXPRig(t, xpShape{taskParent: history.bound})
				board := &rootReadmissionBoard{xpBoard: rig.board, parentAtClose: history.parentAtClose}
				rig.w.dispatch, rig.queue.client = board, board
				parent := history.parentAtClose
				if parent == "" {
					board.put(xpRoot, "in_progress", "", true)
				}
				if history.parentAtTodo != "" && history.parentAtTodo != xpParent {
					board.put(history.parentAtTodo, "in_progress", "", true)
				}
				if _, err := rig.pool.Exec(ctx, `update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent); err != nil {
					t.Fatal(err)
				}
				list := func() {
					reconcileRootListing(rig)
					rig.pass()
					rig.settle()
				}
				state := func(stage string) record.Issue {
					t.Helper()
					got := rig.issue()
					t.Logf("%s: tree=%q phase=%s status=%s dispatch_status=%s generation=%d readmitted_seq=%d cursor=%d local_parent=%q Dispatch_parent=%q stopped_by=%q verified_close=%t",
						stage, got.Tree, got.Phase, got.Status, got.DispatchStatus, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq,
						intake.ParentKey(got.Parent), parent, got.StoppedBy, got.ClosedOnChecksAt != nil)
					return got
				}
				closedAt := time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC)
				checkClosed := func(stage string, seq int64) {
					t.Helper()
					got := state(stage)
					if got.Tree != xpRoot || got.Generation != 1 || got.Phase != phase.Done || got.LastDispatchSeq != seq ||
						intake.ParentKey(got.Parent) != parent || !history.listingsOnly &&
						(got.ClosedOnChecksAt == nil || !got.ClosedOnChecksAt.Equal(closedAt)) {
						t.Fatalf("want the local tree closed in generation 1 at revision %d with parent %q", seq, parent)
					}
				}
				daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}
				board.close = storeReadmissionHistoryMove(board.xpBoard, "issue.closed", record.DoneStatus, daemon, []string{"status", "closed_at"}, map[string]any{
					"closed_at": closedAt, "close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"},
				})
				if history.listingsOnly {
					list()
				} else {
					rig.read(board.close)
				}
				checkClosed("after close", board.close.Revision)

				if parent != history.parentAtTodo {
					parent = history.parentAtTodo
					board.mu.Lock()
					board.issues[xpRoot].parent = parent
					board.mu.Unlock()
					board.link = storeReadmissionHistoryMove(board.xpBoard, "issue.updated", record.DoneStatus, gcPerson, []string{"parent"}, map[string]any{"closed_at": closedAt})
					board.link.ParentChanged, board.link.Lifecycle = true, false
					if history.listingsOnly {
						list()
					} else {
						rig.read(board.link)
						_, fact, err := intake.ReadTaskIssueChange(ctx, board.IssueEvent, board.link)
						if err != nil {
							t.Fatal(err)
						}
						if _, err := intake.ApplyFact(ctx, rig.pool, "dispatch", intake.DispatchEventID(board.link.Event), fact, rig.w.handlers...); err != nil {
							t.Fatalf("record parent edit at revision %d: %v", board.link.Revision, err)
						}
					}
					checkClosed("after parent edit", board.link.Revision)
				}

				board.todo = storeReadmissionHistoryMove(board.xpBoard, "issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
				snapshot, err := board.WorkflowSnapshot(ctx, xpRoot)
				if err != nil {
					t.Fatal(err)
				}
				if (snapshot.Parent != nil) != history.bound || snapshot.Parent != nil && (snapshot.Parent.Issue != parent || snapshot.Parent.TaskKey == "") {
					t.Fatalf("unexpected task binding at Todo: %+v", snapshot.Parent)
				}
				if delivery == "direct" {
					rig.read(board.todo)
				} else {
					list()
				}

				wantCursor, wantReadmitted := board.todo.Revision, board.todo.Revision
				if history.generation == 1 {
					wantCursor, wantReadmitted = board.link.Revision, 0
				}
				got := state("after Todo")
				if got.Tree != xpRoot || intake.ParentKey(got.Parent) != parent || got.StoppedBy != "" ||
					got.Generation != history.generation || got.LastDispatchSeq != wantCursor || got.ReadmittedSeq != wantReadmitted ||
					record.InWorkflow(got) != (history.generation == 2) {
					t.Fatalf("Todo revision %d: want generation %d, cursor %d, readmission %d, parent %q",
						board.todo.Revision, history.generation, wantCursor, wantReadmitted, parent)
				}
				if !history.listingsOnly && history.generation == 2 {
					start := supervise.Claim{Token: mustClaimToken(t, xpRoot, claim.RoleArchitect), Issue: xpRoot, Tree: xpRoot,
						Role: claim.RoleArchitect, Generation: got.Generation, ServingGeneration: 1}
					err := rig.w.checkArchitectProcessStart(ctx, start)
					t.Logf("architect start for generation %d: %v", got.Generation, err)
					if history.bound && !errors.Is(err, supervise.ErrLaunchWaits) {
						t.Errorf("want the architect start of the root that a task of its parent binds to wait, got %v", err)
					}
					if !history.bound && err != nil {
						t.Errorf("want the architect of the linked root to start, got %v", err)
					}
				}
			})
		}
	}
}
