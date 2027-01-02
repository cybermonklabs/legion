package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type linkedAskedTodoBoard struct {
	*xpBoard
	lifecycle report.TaskLifecycle
}

func (b *linkedAskedTodoBoard) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.xpBoard.WorkflowSnapshot(ctx, key)
	if err == nil && key == xpRoot {
		snapshot.Lifecycle = &b.lifecycle
	}
	return snapshot, err
}

func (b *linkedAskedTodoBoard) DeliveryRank(ctx context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	rows, err := b.ListIssues(ctx, project, nil)
	return rankFromListing(project, returned, starting, holding, waiting, rows), err
}

func TestALinkedRootNeedsThePersonsOwnTodoOnReload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		actor    dispatch.Actor
		ancestor bool
	}{
		{name: "person's park", actor: gcPerson},
		{name: "session's park", actor: dispatch.Actor{Kind: "session", ID: "ses_other"}},
		{name: "stop from above", actor: gcPerson, ancestor: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			r := newXPRig(t, xpShape{})
			const parent = "LEGION-541"
			if _, err := r.pool.Exec(ctx, `update issues set parent = $2, handout_seq = last_dispatch_seq where key = $1`, xpRoot, parent); err != nil {
				t.Fatal(err)
			}
			putOutboxIssue(t, r.pool, r.w.records, record.Issue{Key: parent, Tree: parent, Project: "LEGION", Title: parent, Repo: gcRepo,
				DefaultBranch: "main", GitHubRepo: gcRepo, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: "A", LastDispatchSeq: 1, HandedOver: true})
			if _, err := r.pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 1, now())`, parent); err != nil {
				t.Fatal(err)
			}
			for _, tree := range []string{parent, xpRoot} {
				if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), r.pool, func(ctx context.Context, tx pgx.Tx) error {
					return openTreeTx(ctx, tx, "LEGION", tree)
				}); err != nil {
					t.Fatal(err)
				}
			}
			r.board.put(parent, "in_progress", "", true)
			r.board.put(xpRoot, "in_progress", parent, true)
			move := func(actor dispatch.Actor, status string) intake.IssueHint {
				r.board.setStatus(xpRoot, status)
				return r.board.store(xpRoot, "issue.updated", actor, map[string]any{"key": xpRoot, "title": xpRoot,
					"status": status, "rank": "Y", "labels": []string{dispatch.LegionLabel}, "resolved_repo": gcRepo, "changed": []string{"status"}, "parent": parent})
			}
			var stopped intake.IssueHint
			hold := &report.TaskLifecycleEvent{Cause: "backlog", Actor: report.TaskLifecycleActor{Kind: tc.actor.Kind, ID: tc.actor.ID}, CutBindings: new([]string{})}
			if tc.ancestor {
				const parentSeq = 1
				stopped = r.board.store(xpRoot, intake.StopReachedEventType, tc.actor, map[string]any{"by": parent, "by_seq": parentSeq, "cause": hold.Cause})
				hold.By, hold.BySeq = parent, parentSeq
			} else {
				stopped = move(tc.actor, "backlog")
				hold.By, hold.BySeq, hold.Status, hold.Parent, hold.Labeled = xpRoot, stopped.Revision, "backlog", parent, true
			}
			hold.ID, hold.Seq = stopped.Event, stopped.Revision
			recordOwnWriteIn(t, r.pool, record.OwnWriteAsker{Issue: xpRoot, ReadingSeq: stopped.Revision, Status: "todo",
				Requester: record.RequesterPerson, Person: gcPerson.ID, Operation: "asked-after-stop"})
			move(dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(xpRoot)}, "todo")
			board := &linkedAskedTodoBoard{xpBoard: r.board, lifecycle: report.TaskLifecycle{Last: hold, Holding: hold, HoldSeq: hold.Seq}}
			r.w.dispatch, r.queue.client = board, board
			initial := r.issue()
			if err := r.queue.reconcile(ctx, intake.IssueHint{Issue: xpRoot, Reload: true}); err != nil {
				t.Fatal(err)
			}
			r.settle()
			r.pass()
			drainFixtureRank(t, r.pool, r.w.admission, board, r.w.handlers...)
			r.settle()
			held := r.issue()
			if held.StoppedBy != hold.By || record.InWorkflow(held) || held.Generation != initial.Generation || held.ReadmittedSeq != initial.ReadmittedSeq {
				t.Fatalf("the daemon's Todo must leave the linked root stopped at its original generation: %+v", held)
			}
			todo := move(gcPerson, "todo")
			board.lifecycle.Holding, board.lifecycle.HoldSeq = nil, 0
			board.lifecycle.Resumed = &report.TaskLifecycleEvent{
				ID: todo.Event, Seq: todo.Revision, By: hold.By, BySeq: hold.BySeq, ClearsSeq: hold.Seq,
				Status: "todo", Parent: parent, Labeled: true, Actor: report.TaskLifecycleActor{Kind: gcPerson.Kind, ID: gcPerson.ID},
			}
			if err := r.queue.reconcile(ctx, intake.IssueHint{Issue: xpRoot, Reload: true}); err != nil {
				t.Fatal(err)
			}
			r.settle()
			r.pass()
			drainFixtureRank(t, r.pool, r.w.admission, board, r.w.handlers...)
			r.settle()
			got := r.issue()
			t.Logf("status %s, hold %q, generation %d, cursor %d, readmitted at %d", got.Status, got.StoppedBy, got.Generation, got.LastDispatchSeq, got.ReadmittedSeq)
			if got.StoppedBy != "" || !record.InWorkflow(got) || got.Generation != initial.Generation+1 ||
				got.ReadmittedSeq != todo.Revision || got.LastDispatchSeq != todo.Revision {
				t.Fatalf("the worker reload did not readmit the root on the person's Todo at %d: %+v", todo.Revision, got)
			}
		})
	}
}
