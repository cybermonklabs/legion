package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A read of Dispatch that finds a verified-closed root behind its record keeps the verified close the
// record took. Comments and task events move a closed root's revision past its close, and a listing
// carries no close disposition. So a consumer gap (a stale NATS connection) or a worker's give-up read
// used to erase the verified close: the person's later todo then readmitted the root as a new issue
// instead of starting its next change, and the daemon could ask Dispatch to close the reopened root
// before its architect's turn. A newer close that the record missed, such as a person's close after a
// reopen, is still taken as the ordinary close it is. A read before the daemon takes the close event
// still takes only the closed status; the automatic close of the reopened root then waits on
// Dispatch's own record of the verified close and the person's todo.
func TestAReadOfAVerifiedClosedRootKeepsItsCloseVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause               string
		missedClose, listingFirst bool
	}{
		{name: "a consumer gap after a comment", cause: issueReconcileOnGap},
		{name: "a give-up read after a comment", cause: issueReconcileOnGiveUp},
		{name: "a give-up read after a missed reopen and close by a person", cause: issueReconcileOnGiveUp, missedClose: true},
		{name: "a consumer gap after a comment, before the close event", cause: issueReconcileOnGap, listingFirst: true},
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
				for _, event := range scratchEventsOf(t, board.base, issue) {
					if event.Seq == revision {
						if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq,
							Kind: event.Type, Lifecycle: true}); err != nil {
							t.Fatalf("deliver %s at %d: %v", event.Type, revision, err)
						}
						return
					}
				}
				t.Fatalf("Dispatch has no event at revision %d", revision)
			}
			closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
			if err != nil || closed.Outcome != closedOutcome {
				t.Fatalf("Dispatch close = %+v, %v", closed, err)
			}
			var took record.Issue
			if !tc.listingFirst {
				deliver(closed.Revision)
				took = recordOf(t, w.pool, w.records, issue)
				if !took.VerifiedClosedRoot() || took.LastDispatchSeq != closed.Revision {
					t.Fatalf("the daemon did not take the verified close at revision %d: %+v", closed.Revision, took)
				}
			}
			if tc.missedClose {
				movedByPerson(t, board.base, issue, "todo")
				movedByPerson(t, board.base, issue, record.DoneStatus)
			} else {
				dispatchCall(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
					map[string]string{"body": "The end of a task, posted on its issue."}, nil)
			}
			row, err := client.IssueRow(ctx, issue)
			if err != nil || row.Status != record.DoneStatus || row.LastSeq <= closed.Revision {
				t.Fatalf("Dispatch did not move the closed root past its close at revision %d: %+v, %v", closed.Revision, row, err)
			}
			var keys []string
			if tc.cause == issueReconcileOnGiveUp {
				keys = []string{issue}
			}
			if left := w.reconcileIssues(ctx, tc.cause, keys); left.all || len(left.issues) != 0 {
				t.Fatalf("the %s read owes a read again: %+v", tc.cause, left)
			}
			read := recordOf(t, w.pool, w.records, issue)
			if read.LastDispatchSeq != row.LastSeq || read.Status != record.DoneStatus {
				t.Fatalf("the %s read did not take the closed root at revision %d: %+v", tc.cause, row.LastSeq, read)
			}
			if tc.missedClose || tc.listingFirst {
				if read.ClosedOnChecksAt != nil {
					t.Fatalf("the %s read took a verified close from a listing at revision %d: %v", tc.cause, row.LastSeq, read.ClosedOnChecksAt)
				}
			} else if !read.VerifiedClosedRoot() || !read.ClosedOnChecksAt.Equal(*took.ClosedOnChecksAt) {
				t.Fatalf("the %s read erased the verified close the record took: before %v, after %v", tc.cause, took.ClosedOnChecksAt, read.ClosedOnChecksAt)
			}
			todo := movedByPerson(t, board.base, issue, "todo")
			deliver(todo.LastSeq)
			reopened := recordOf(t, w.pool, w.records, issue)
			if reopened.Generation != 2 || reopened.ReadmittedSeq != todo.LastSeq {
				t.Fatalf("the person's todo at revision %d did not readmit the root: %+v", todo.LastSeq, reopened)
			}
			if !tc.listingFirst && !tc.missedClose && (!record.OnNextChange(reopened) || reopened.ClosedOnChecksAt == nil ||
				!reopened.ClosedOnChecksAt.Equal(*took.ClosedOnChecksAt)) {
				t.Fatalf("the person's todo at revision %d did not start the root's next change: %+v", todo.LastSeq, reopened)
			}
			stored, err := client.IssueRow(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			if stored, err = client.SetStatusAt(ctx, stored, "in_progress"); err != nil {
				t.Fatalf("promote the readmitted root as the daemon: %v", err)
			}
			promoted, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil || promoted.Status != "in_progress" {
				t.Fatalf("Dispatch after the promotion = %+v, %v", promoted, err)
			}
			held, err := w.reopenedRootCloseWaits(ctx, promoted)
			if err != nil || held == tc.missedClose {
				t.Fatalf("the automatic close of the reopened root waits %t, want %t (the newest close verified): error %v", held, !tc.missedClose, err)
			}
			if tc.missedClose {
				return
			}
			// A status after in_progress, such as the architect's needs_review, drops the readmission from the
			// admission proof; the close still waits while the architect has not finished its turn.
			if _, err := client.SetStatusAt(ctx, stored, "needs_review"); err != nil {
				t.Fatalf("move the readmitted root to needs_review as the daemon: %v", err)
			}
			review, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil || review.Status != "needs_review" {
				t.Fatalf("Dispatch after needs_review = %+v, %v", review, err)
			}
			if held, err := w.reopenedRootCloseWaits(ctx, review); err != nil || !held {
				t.Fatalf("the automatic close of the reopened root must wait for its architect after needs_review: hold %t, error %v", held, err)
			}
		})
	}
}
