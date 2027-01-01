package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type verifiedRootParentTodoBoard struct {
	*xpBoard
	close, link, todo intake.IssueHint
	boundAtClose      bool
	linkReads         atomic.Int64
}

func (b *verifiedRootParentTodoBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		row.Project, _, _ = strings.Cut(key, "-")
	}
	return row, err
}

func (b *verifiedRootParentTodoBoard) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	raw, found, err := b.xpBoard.IssueEvent(ctx, key, id)
	if found && key == xpRoot && id == b.link.Event {
		b.linkReads.Add(1)
	}
	return raw, found, err
}

func (b *verifiedRootParentTodoBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	if err != nil || key != xpRoot || b.close.Event == 0 {
		return snapshot, err
	}
	ref := func(hint intake.IssueHint) map[string]int64 {
		return map[string]int64{"event_id": hint.Event, "sequence": hint.Revision}
	}
	fence := max(b.close.Revision, b.link.Revision, b.todo.Revision)
	if snapshot.People != nil && snapshot.People.Status.Changed != nil {
		fence = max(fence, snapshot.People.Status.Changed.Sequence)
	}
	readmission := map[string]any{
		"close":                ref(b.close),
		"close_was_root":       !b.boundAtClose,
		"parent_change_seq":    b.link.Revision,
		"root_start_fence_seq": fence,
	}
	if b.todo.Event != 0 {
		readmission["close_clear"] = ref(b.todo)
		if b.link.Event == 0 {
			readmission["todo"] = ref(b.todo)
		}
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

func TestVerifiedRootParentTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                         string
		boundAtClose, bindAfterClose bool
		laterMove, laterTodo         bool
	}{
		{name: "bound-before-close", boundAtClose: true},
		{name: "plain-link-after-close"},
		{name: "bound-after-close", bindAfterClose: true},
		{name: "bound-superseded-todo", boundAtClose: true, laterMove: true},
		{name: "linked-latest-todo", laterMove: true, laterTodo: true},
	} {
		for _, delivery := range []string{"direct", "reload-and-list"} {
			if tc.laterMove && !tc.laterTodo && delivery != "direct" || tc.laterTodo && delivery == "direct" {
				continue
			}
			t.Run(tc.name+"/"+delivery, func(t *testing.T) {
				t.Parallel()
				rig := newXPRig(t, xpShape{taskParent: tc.boundAtClose})
				board := &verifiedRootParentTodoBoard{xpBoard: rig.board, boundAtClose: tc.boundAtClose}
				rig.w.dispatch, rig.queue.client = board, board
				parent := xpParent
				if !tc.boundAtClose {
					parent = ""
					board.put(xpRoot, "in_progress", "", true)
				}
				if _, err := rig.pool.Exec(t.Context(), `update issues set parent = nullif($2, ''), handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent); err != nil {
					t.Fatal(err)
				}
				store := func(kind, status string, actor dispatch.Actor, changed []string, extra map[string]any) intake.IssueHint {
					board.setStatus(xpRoot, status)
					payload := map[string]any{"key": xpRoot, "title": xpRoot, "status": status, "parent": record.ParentOf(parent),
						"labels": []string{dispatch.LegionLabel}, "rank": "Y", "resolved_repo": gcRepo, "changed": changed}
					for key, value := range extra {
						payload[key] = value
					}
					return board.store(xpRoot, kind, actor, payload)
				}
				state := func(stage string, got record.Issue) {
					t.Helper()
					var closedAt time.Time
					if got.ClosedOnChecksAt != nil {
						closedAt = *got.ClosedOnChecksAt
					}
					t.Logf("%s: tree=%q phase=%s status=%s dispatch_status=%s generation=%d readmitted_seq=%d cursor=%d local_parent=%q Dispatch_parent=%q stopped_by=%q stop_seq=%d verified_closed_root=%t closed_on_checks_at=%v",
						stage, got.Tree, got.Phase, got.Status, got.DispatchStatus, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq,
						intake.ParentKey(got.Parent), parent, got.StoppedBy, got.StopSeq, got.VerifiedClosedRoot(), closedAt)
				}

				before := rig.issue()
				if before.Tree != xpRoot || intake.ParentKey(before.Parent) != parent || before.VerifiedClosedRoot() {
					state("before close", before)
					t.Fatal("fixture did not start with a local tree root")
				}
				closedAt := time.Date(2026, 12, 27, 12, 0, 2, 0, time.UTC)
				daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}
				board.close = store("issue.closed", record.DoneStatus, daemon, []string{"status", "closed_at"}, map[string]any{
					"closed_at": closedAt, "close": map[string]string{"disposition": "verified", "request_id": "34cfec54-94f1-4e10-b0f3-1b4407ecdaf9"},
				})
				rig.read(board.close)
				closed := rig.issue()
				state("after verified close", closed)
				if closed.Tree != xpRoot || closed.ClosedOnChecksAt == nil || !closed.ClosedOnChecksAt.Equal(closedAt) ||
					closed.Status != record.DoneStatus || closed.Phase != phase.Done ||
					closed.LastDispatchSeq != board.close.Revision || closed.Generation != before.Generation {
					t.Fatalf("close event %d at revision %d did not leave the same generation locally verified closed", board.close.Event, board.close.Revision)
				}
				if !tc.boundAtClose {
					parent = xpParent
					board.mu.Lock()
					board.issues[xpRoot].parent, board.issues[xpRoot].taskParent = parent, tc.bindAfterClose
					board.mu.Unlock()
					board.link = store("issue.updated", record.DoneStatus, gcPerson, []string{"parent"}, map[string]any{"closed_at": closedAt})
					board.link.ParentChanged, board.link.Lifecycle = true, false
					rig.read(board.link)
					if board.linkReads.Load() == 0 {
						t.Fatalf("worker did not read parent event %d at revision %d", board.link.Event, board.link.Revision)
					}
					_, fact, err := intake.ReadTaskIssueChange(t.Context(), board.IssueEvent, board.link)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := intake.ApplyFact(t.Context(), rig.pool, "dispatch", intake.DispatchEventID(board.link.Event), fact, rig.w.handlers...); err != nil {
						t.Fatalf("record parent event %d: %v", board.link.Event, err)
					}
					linked := rig.issue()
					state("after parent link", linked)
					if linked.Tree != xpRoot || intake.ParentKey(linked.Parent) != parent || linked.LastDispatchSeq != board.link.Revision ||
						linked.ClosedOnChecksAt == nil || !linked.ClosedOnChecksAt.Equal(closedAt) ||
						linked.Status != record.DoneStatus || linked.Phase != phase.Done || linked.Generation != closed.Generation {
						t.Fatalf("parent event %d at revision %d did not update the local link and retain the verified close", board.link.Event, board.link.Revision)
					}
				}

				board.todo = store("issue.updated", "todo", gcPerson, []string{"status", "closed_at"}, map[string]any{"closed_at": nil})
				wantTodo := board.todo
				if tc.laterMove {
					store("issue.updated", "in_progress", gcPerson, []string{"status"}, nil)
					if tc.laterTodo {
						wantTodo = store("issue.updated", "todo", gcPerson, []string{"status"}, nil)
					} else {
						rig.read(board.todo)
						if got := rig.issue(); got.Generation != closed.Generation {
							state("after superseded Todo", got)
							t.Fatalf("superseded Todo at revision %d started another generation", board.todo.Revision)
						}
						return
					}
				}
				snapshot, err := board.WorkflowSnapshot(t.Context(), xpRoot)
				if err != nil {
					t.Fatal(err)
				}
				if (snapshot.Parent != nil) != (tc.boundAtClose || tc.bindAfterClose) ||
					snapshot.Parent != nil && (snapshot.Parent.Issue != parent || snapshot.Parent.TaskKey == "") {
					t.Fatalf("unexpected task binding at Todo: %+v", snapshot.Parent)
				}
				if delivery == "direct" {
					rig.read(board.todo)
				} else {
					rig.read(intake.IssueHint{Issue: xpRoot, Reload: true})
					state("after reload before listing", rig.issue())
					if tc.laterTodo {
						got := rig.issue()
						if got.Generation != closed.Generation+1 || got.ReadmittedSeq != wantTodo.Revision {
							t.Fatalf("reload did not readmit the root at the current Todo %d", wantTodo.Revision)
						}
					}
					rows, err := board.ListIssues(t.Context(), rig.w.dispatchProject, nil)
					if err != nil {
						t.Fatal(err)
					}
					if err := rig.w.reconcileTaskAdmission(t.Context(), rows, false); err != nil {
						t.Fatalf("reconcile the listing after reload: %v", err)
					}
					rig.pass()
					rig.settle()
				}
				check := func(stage string) {
					t.Helper()
					got := rig.issue()
					state(stage, got)
					if got.Tree != xpRoot || got.Generation != closed.Generation+1 || got.ReadmittedSeq != wantTodo.Revision ||
						got.LastDispatchSeq != wantTodo.Revision || !record.InWorkflow(got) || got.StoppedBy != "" {
						t.Errorf("Todo event %d at revision %d should readmit the local root in generation %d", wantTodo.Event, wantTodo.Revision, closed.Generation+1)
					}
				}
				check("after first Todo read")
				rig.read(wantTodo)
				check("after Todo redelivery")
				if got := rig.issue(); got.Generation == closed.Generation+1 && got.ReadmittedSeq == wantTodo.Revision {
					t.Run("architect launch", func(t *testing.T) {
						start := supervise.Claim{Token: mustClaimToken(t, xpRoot, claim.RoleArchitect), Issue: xpRoot, Tree: xpRoot,
							Role: claim.RoleArchitect, Generation: got.Generation, ServingGeneration: closed.Generation}
						if err := rig.w.checkArchitectProcessStart(t.Context(), start); err != nil {
							t.Errorf("the architect of %s cannot start readmitted generation %d: %v", xpRoot, got.Generation, err)
						}
					})
				}
			})
		}
	}
}
