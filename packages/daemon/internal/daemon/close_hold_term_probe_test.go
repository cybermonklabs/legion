package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestCloseHoldProbeNewerVerifiedClose(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                     string
		listingFirst, controller bool
	}{
		{name: "next change, controller todo", controller: true},
		{name: "next change, person todo"},
		{name: "listing first, controller todo", listingFirst: true, controller: true},
		{name: "listing first, person todo", listingFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			board, client, w, before := newScratchCloseRoot(t, false)
			project, issue := before.Project, before.Issue
			holdSlot(t, w.pool, issue)
			openTree(t, w.pool, project, issue)
			queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
			if err != nil {
				t.Fatal(err)
			}
			w.taskIssues = queue
			w.admission = admit.New(w.records, w.engine, 1, project, w.log)
			queue.lifecycleHandlers = admit.Handlers(w.records, project, w.engine, w.admission)
			deliver := func(revision int64) {
				t.Helper()
				deliverScratchEvent(t, queue, board.base, issue, revision)
			}
			closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
			if err != nil || closed.Outcome != closedOutcome {
				t.Fatalf("Dispatch close = %+v, %v", closed, err)
			}
			if tc.listingFirst {
				dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]string{"body": "The end of a task, posted on its issue."}, nil)
				if left := w.reconcileIssues(ctx, issueReconcileOnGap, nil); left.all || len(left.issues) != 0 {
					t.Fatalf("the gap read owes a read again: %+v", left)
				}
			} else {
				deliver(closed.Revision)
			}
			first := movedByPerson(t, board.base, issue, "todo").LastSeq
			deliver(first)
			stored, err := client.IssueRow(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			if stored, err = client.SetStatusAt(ctx, stored, "in_progress"); err != nil {
				t.Fatal(err)
			}
			deliver(stored.LastSeq)
			again, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: stored.LastSeq})
			if err != nil || again.Outcome != closedOutcome {
				t.Fatalf("Dispatch's second close = %+v, %v", again, err)
			}
			deliver(again.Revision)
			var second int64
			if tc.controller {
				setDispatchStatus(t, board.base, issue, "todo")
				moved, err := client.IssueRow(ctx, issue)
				if err != nil {
					t.Fatal(err)
				}
				second = moved.LastSeq
				db, err := pgx.Connect(ctx, board.database)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = db.Close(context.Background()) })
				if tag, err := db.Exec(ctx, `update events
					set actor = '{"kind":"session","id":"controller"}', payload = payload || '{"status_role":"controller"}'
					where issue_key = $1 and seq = $2 and type = 'issue.updated'`, issue, second); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("attribute the todo at revision %d to the controller: %v, %v", second, tag, err)
				}
			} else {
				second = movedByPerson(t, board.base, issue, "todo").LastSeq
			}
			root := recordOf(t, w.pool, w.records, issue)
			snapshot, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			verified := snapshotVerifiedRootClose(snapshot)
			held, err := w.reopenedRootCloseWaits(ctx, snapshot)
			t.Errorf("probe %s: first close %d, first todo %d, second close %d, second todo %d; record gen %d next %d readmitted %+v closedOnChecks %v status %s lastSeq %d onNext %t; snapshot rev %d status %s verifiedClose %+v; waits %t err %v",
				tc.name, closed.Revision, first, again.Revision, second,
				root.Generation, root.NextChange, root.Readmitted(), root.ClosedOnChecksAt != nil, root.Status, root.LastDispatchSeq, record.OnNextChange(root),
				snapshot.Revision, snapshot.Status, verified, held, err)
		})
	}
}
