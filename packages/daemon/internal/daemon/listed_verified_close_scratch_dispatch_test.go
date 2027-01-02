package daemon

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A read of Dispatch that finds a verified-closed root behind its record takes the close as verified.
// Comments and task events move a closed root's revision past its close, and a listing carries no
// close disposition. So a consumer gap (a stale NATS connection) or a worker's give-up read used to
// take the listed close as an ordinary close: it erased the verified close the record took, or took
// the close without it when the read came before the close event. The person's later todo then
// readmitted the root as a new issue instead of starting its next change, and the daemon could ask
// Dispatch to close the reopened root before its architect's turn. A newer close that is not
// verified, such as a person's close after a reopen, is still taken as the ordinary close it is.
func TestAReadOfAVerifiedClosedRootKeepsItsCloseVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause string
		// lateClose delivers the verified close event only after the read.
		lateClose bool
		// missedClose has a person reopen the root and close it by hand before the read, with no
		// event delivered.
		missedClose bool
	}{
		{name: "a consumer gap after a comment", cause: issueReconcileOnGap},
		{name: "a give-up read after a comment", cause: issueReconcileOnGiveUp},
		{name: "a give-up read after a comment, before the close event", cause: issueReconcileOnGiveUp, lateClose: true},
		{name: "a give-up read after a missed reopen and close by a person", cause: issueReconcileOnGiveUp, missedClose: true},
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
			var verifiedAt *time.Time
			if !tc.lateClose {
				deliver(closed.Revision)
				took := recordOf(t, w.pool, w.records, issue)
				if !took.VerifiedClosedRoot() || took.LastDispatchSeq != closed.Revision {
					t.Fatalf("the daemon did not take the verified close at revision %d: %+v", closed.Revision, took)
				}
				verifiedAt = took.ClosedOnChecksAt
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
			if tc.missedClose {
				if read.ClosedOnChecksAt != nil {
					t.Fatalf("the %s read kept a verified close over the person's later close at revision %d: %v", tc.cause, row.LastSeq, read.ClosedOnChecksAt)
				}
				return
			}
			if tc.lateClose {
				verifiedAt = read.ClosedOnChecksAt
			}
			if !read.VerifiedClosedRoot() || verifiedAt == nil || !read.ClosedOnChecksAt.Equal(*verifiedAt) {
				t.Fatalf("the %s read did not keep the root's verified close: at the close %v, after the read %v", tc.cause, verifiedAt, read.ClosedOnChecksAt)
			}
			if tc.lateClose {
				deliver(closed.Revision)
				if late := recordOf(t, w.pool, w.records, issue); !late.VerifiedClosedRoot() || !late.ClosedOnChecksAt.Equal(*verifiedAt) ||
					late.LastDispatchSeq != row.LastSeq {
					t.Fatalf("the late close event changed the record the read left: %+v", late)
				}
			}
			todo := movedByPerson(t, board.base, issue, "todo")
			deliver(todo.LastSeq)
			reopened := recordOf(t, w.pool, w.records, issue)
			if reopened.Generation != 2 || reopened.ReadmittedSeq != todo.LastSeq || !record.OnNextChange(reopened) ||
				reopened.ClosedOnChecksAt == nil || !reopened.ClosedOnChecksAt.Equal(*verifiedAt) {
				t.Fatalf("the person's todo at revision %d did not start the root's next change: %+v", todo.LastSeq, reopened)
			}
			stored, err := client.IssueRow(ctx, issue)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := client.SetStatusAt(ctx, stored, "in_progress"); err != nil {
				t.Fatalf("promote the readmitted root as the daemon: %v", err)
			}
			promoted, err := client.WorkflowSnapshot(ctx, issue)
			if err != nil || promoted.Status != "in_progress" {
				t.Fatalf("Dispatch after the promotion = %+v, %v", promoted, err)
			}
			if held, err := w.reopenedRootCloseWaits(ctx, promoted); err != nil || !held {
				t.Fatalf("the automatic close of the reopened root must wait for its architect: hold %t, error %v", held, err)
			}
		})
	}
}
