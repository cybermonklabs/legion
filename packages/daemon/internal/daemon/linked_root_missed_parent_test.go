package daemon

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type missedPlainLinkBoard struct {
	*linkedAskedTodoBoard
	link int64
}

func (b missedPlainLinkBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.linkedAskedTodoBoard.WorkflowSnapshot(ctx, key)
	if err != nil || key != xpRoot {
		return snapshot, err
	}
	payload, err := json.Marshal(map[string]any{"lifecycle": map[string]any{"last": b.lifecycle.Last, "holding": b.lifecycle.Holding,
		"hold_sequence": b.lifecycle.HoldSeq, "unattributed_todo": b.lifecycle.UnattributedTodo,
		"readmission": map[string]int64{"parent_change_seq": b.link}}})
	if err != nil {
		return snapshot, err
	}
	snapshot.Lifecycle = nil
	err = json.Unmarshal(payload, &snapshot)
	return snapshot, err
}

func (b missedPlainLinkBoard) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := b.xpBoard.IssueRow(ctx, key)
	if err == nil {
		row.Project, _, _ = strings.Cut(key, "-")
	}
	return row, err
}

func TestARootTakesTheAskedTodoAfterAnUnreadPlainLink(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, shown string
		knownPark   bool
	}{
		{name: "unread park and link", shown: "todo"},
		{name: "unread park and link, then in progress", shown: "in_progress"},
		{name: "known park, unread link", shown: "todo", knownPark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newXPRig(t, xpShape{})
			if _, err := rig.pool.Exec(ctx, `update issues set parent = null, handout_seq = last_dispatch_seq where key = $1`, xpRoot); err != nil {
				t.Fatal(err)
			}
			const parent = "LEGION-541"
			rig.board.put(xpRoot, "in_progress", "", true)
			rig.board.put(parent, "in_progress", "", false)
			move := func(status, parent string, actor dispatch.Actor, changed string) intake.IssueHint {
				rig.board.setStatus(xpRoot, status)
				return rig.board.store(xpRoot, "issue.updated", actor, map[string]any{"key": xpRoot, "title": xpRoot,
					"status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{changed}, "parent": record.ParentOf(parent)})
			}
			park := move("backlog", "", gcPerson, "status")
			if tc.knownPark {
				initial := unreadCloseOrdersBoard{xpBoard: rig.board}
				rig.w.dispatch, rig.queue.client = initial, initial
				rig.read(park)
				if got := rig.issue(); got.StoppedBy != xpRoot || got.LastDispatchSeq != park.Revision {
					t.Fatalf("the worker did not record the park before the link: %+v", got)
				}
			}
			rig.board.mu.Lock()
			rig.board.issues[xpRoot].parent = parent
			rig.board.mu.Unlock()
			link := move("backlog", parent, gcPerson, "parent")
			recordOwnWriteIn(t, rig.pool, record.OwnWriteAsker{Issue: xpRoot, ReadingSeq: link.Revision, Status: "todo",
				Requester: record.RequesterPerson, Person: gcPerson.ID, Operation: "asked-after-link"})
			daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}
			todo := move("todo", parent, daemon, "status")
			if tc.shown == "in_progress" {
				move(tc.shown, parent, dispatch.Actor{Kind: "session", ID: "ses_other"}, "status")
			}
			hold := &report.TaskLifecycleEvent{ID: park.Event, Seq: park.Revision, By: xpRoot, BySeq: park.Revision,
				Cause: "backlog", Status: "backlog", Labeled: true, Actor: report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID}}
			board := missedPlainLinkBoard{linkedAskedTodoBoard: &linkedAskedTodoBoard{xpBoard: rig.board,
				lifecycle: report.TaskLifecycle{Last: hold, Holding: hold, HoldSeq: hold.Seq,
					UnattributedTodo: &report.TaskLifecycleEventRef{ID: todo.Event, Seq: todo.Revision}}}, link: link.Revision}
			rig.w.dispatch, rig.queue.client = board, board
			if err := rig.queue.reconcile(ctx, intake.IssueHint{Issue: xpRoot, Reload: true}); err != nil {
				t.Fatal(err)
			}
			rig.settle()
			got := rig.issue()
			t.Logf("Dispatch %s, local %s, hold %q, generation %d, cursor %d, readmitted at %d", tc.shown, got.Status,
				got.StoppedBy, got.Generation, got.LastDispatchSeq, got.ReadmittedSeq)
			if got.StoppedBy != "" || !record.InWorkflow(got) || got.Generation != 2 || got.ReadmittedSeq != todo.Revision {
				t.Fatalf("the worker reload did not readmit the root at the requested Todo %d: %+v", todo.Revision, got)
			}
		})
	}
}
