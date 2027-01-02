package daemon

import (
	"context"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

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
// before its architect's turn. A newer close that the record missed, a person's close or a verified
// close after a reopen, is still taken as an ordinary close. A read before the daemon takes the close
// event still takes only the closed status. Judged on the snapshot the issue worker applies, in
// progress and after needs_review, the automatic close of the reopened root waits for its architect
// where the root's newest close is verified, and does not wait after a person's close.
func TestAReadOfAVerifiedClosedRootKeepsItsCloseVerified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cause                                        string
		missedClose, secondClose, listingFirst, controller bool
		keepsClose, closeWaits                             bool
	}{
		{name: "a consumer gap after a comment", cause: issueReconcileOnGap, keepsClose: true, closeWaits: true},
		{name: "a give-up read after a comment", cause: issueReconcileOnGiveUp, keepsClose: true, closeWaits: true},
		{name: "a give-up read after a missed reopen and close by a person", cause: issueReconcileOnGiveUp, missedClose: true},
		{name: "a consumer gap after a missed reopen and a second verified close", cause: issueReconcileOnGap, secondClose: true,
			closeWaits: true},
		{name: "a consumer gap after a comment, before the close event", cause: issueReconcileOnGap, listingFirst: true,
			closeWaits: true},
		{name: "a consumer gap after a comment, then the controller's todo", cause: issueReconcileOnGap, controller: true,
			keepsClose: true, closeWaits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			board, client, w, before := newScratchCloseRoot(t, false)
			project, issue := before.Project, before.Issue
			holdSlot(t, w.pool, issue)
			openTree(t, w.pool, project, issue)
			var applied dispatch.WorkflowSnapshot
			queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
				applied = snapshot
				return nil
			})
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
			} else if tc.secondClose {
				movedByPerson(t, board.base, issue, "todo")
				moved := movedByPerson(t, board.base, issue, "in_progress")
				again, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: moved.LastSeq})
				if err != nil || again.Outcome != closedOutcome {
					t.Fatalf("Dispatch's second close = %+v, %v", again, err)
				}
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
			if !tc.keepsClose {
				if read.ClosedOnChecksAt != nil {
					t.Fatalf("the %s read took a verified close from a listing at revision %d: %v", tc.cause, row.LastSeq, read.ClosedOnChecksAt)
				}
			} else if !read.VerifiedClosedRoot() || !read.ClosedOnChecksAt.Equal(*took.ClosedOnChecksAt) {
				t.Fatalf("the %s read erased the verified close the record took: before %v, after %v", tc.cause, took.ClosedOnChecksAt, read.ClosedOnChecksAt)
			}
			var reopen int64
			if tc.controller {
				setDispatchStatus(t, board.base, issue, "todo")
				moved, err := client.IssueRow(ctx, issue)
				if err != nil {
					t.Fatal(err)
				}
				reopen = moved.LastSeq
				attributeTodoToController(t, board.database, issue, reopen)
			} else {
				reopen = movedByPerson(t, board.base, issue, "todo").LastSeq
			}
			deliver(reopen)
			reopened := recordOf(t, w.pool, w.records, issue)
			if reopened.Generation != 2 || reopened.ReadmittedSeq != reopen {
				t.Fatalf("the todo at revision %d did not readmit the root: %+v", reopen, reopened)
			}
			if tc.keepsClose && (!record.OnNextChange(reopened) || reopened.ClosedOnChecksAt == nil ||
				!reopened.ClosedOnChecksAt.Equal(*took.ClosedOnChecksAt)) {
				t.Fatalf("the todo at revision %d did not start the root's next change: %+v", reopen, reopened)
			}
			for _, status := range []string{"in_progress", "needs_review"} {
				stored, err := client.IssueRow(ctx, issue)
				if err != nil {
					t.Fatal(err)
				}
				if stored, err = client.SetStatusAt(ctx, stored, status); err != nil {
					t.Fatalf("move the readmitted root to %s as the daemon: %v", status, err)
				}
				deliver(stored.LastSeq)
				if applied.Revision != stored.LastSeq || applied.Status != status {
					t.Fatalf("the issue worker applied revision %d at %q, want %d at %q", applied.Revision, applied.Status, stored.LastSeq, status)
				}
				held, err := w.reopenedRootCloseWaits(ctx, applied)
				if err != nil || held != tc.closeWaits {
					t.Fatalf("at %s the automatic close of the reopened root waits %t, want %t: error %v", status, held, tc.closeWaits, err)
				}
			}
		})
	}
}

func deliverScratchEvent(t *testing.T, queue *taskIssueQueue, baseURL, issue string, revision int64) {
	t.Helper()
	for _, event := range scratchEventsOf(t, baseURL, issue) {
		if event.Seq == revision {
			if err := queue.reconcile(t.Context(), intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq,
				Kind: event.Type, Lifecycle: true}); err != nil {
				t.Fatalf("deliver %s at %d: %v", event.Type, revision, err)
			}
			return
		}
	}
	t.Fatalf("Dispatch has no event at revision %d", revision)
}

func attributeTodoToController(t *testing.T, database, issue string, revision int64) {
	t.Helper()
	db, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(context.Background())
	tag, err := db.Exec(t.Context(), `update events
		set actor = '{"kind":"session","id":"controller"}', payload = payload || '{"status_role":"controller"}'
		where issue_key = $1 and seq = $2 and type = 'issue.updated' and payload->>'status' = 'todo'`, issue, revision)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("attribute the todo at revision %d of %s to the controller: %v, %v", revision, issue, tag, err)
	}
}
