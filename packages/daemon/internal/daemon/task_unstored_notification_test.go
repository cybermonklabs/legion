package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type laggingWorkflowClient struct {
	dispatch.TaskIssueClient
	snapshot dispatch.WorkflowSnapshot
}

func (c laggingWorkflowClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

type countedEventBoard struct {
	dispatch.Client
	reads []liveDispatchIDRead
}

func (b *countedEventBoard) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	b.reads = append(b.reads, liveDispatchIDRead{Issue: issue, ID: id})
	return nil, false, nil
}

// TestANotificationAheadOfTheWorkflowReadIsAnsweredUnconfirmed: a notification names event 7005 of
// LEGION-7 at revision 5, and Dispatch's workflow read of LEGION-7 shows revision 4. The issue worker
// reads the event by issue and ID once, finds none, and answers that the event is unconfirmed with
// the result of that read, so the intake gives the notification back and does not ask Dispatch again.
// A wake that names no event, and a notification of another project's issue, read no event and keep
// the plain answer.
func TestANotificationAheadOfTheWorkflowReadIsAnsweredUnconfirmed(t *testing.T) {
	t.Parallel()
	const project = "LEGION"
	for _, tc := range []struct {
		name        string
		hint        intake.IssueHint
		unconfirmed bool
	}{
		{name: "a notification of the project's issue", unconfirmed: true,
			hint: intake.IssueHint{Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5}},
		{name: "a wake that names no event", hint: intake.IssueHint{Issue: "LEGION-7", Revision: 5, Reload: true}},
		{name: "a notification of another project's issue", hint: intake.IssueHint{Issue: "OTHER-7", Kind: "issue.updated", Event: 7005, Revision: 5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &countedEventBoard{}
			client := laggingWorkflowClient{snapshot: dispatch.WorkflowSnapshot{Issue: tc.hint.Issue, Project: project, Revision: 4, Open: true}}
			q := &taskIssueQueue{client: client, work: &workflowRuntime{dispatch: board, dispatchProject: project}}
			err := q.reconcile(t.Context(), tc.hint)
			var behind workflowBehindError
			if !errors.As(err, &behind) {
				t.Fatalf("the reconcile of %s against a workflow at revision 4 answered %v; want the workflow kept behind the notification", tc.hint.Issue, err)
			}
			var unconfirmed *intake.DispatchEventUnconfirmedError
			if got := errors.As(err, &unconfirmed); got != tc.unconfirmed {
				t.Fatalf("the reconcile of %s answered %v; want an unconfirmed answer = %t", tc.hint.Issue, err, tc.unconfirmed)
			}
			var want []liveDispatchIDRead
			if tc.unconfirmed {
				want = []liveDispatchIDRead{{Issue: tc.hint.Issue, ID: tc.hint.Event}}
				if unconfirmed.Issue != tc.hint.Issue || unconfirmed.Event != tc.hint.Event || unconfirmed.Revision != tc.hint.Revision {
					t.Fatalf("the unconfirmed answer names event %d of %s at revision %d; want the notification's, %d of %s at %d",
						unconfirmed.Event, unconfirmed.Issue, unconfirmed.Revision, tc.hint.Event, tc.hint.Issue, tc.hint.Revision)
				}
				if !unconfirmed.Read || unconfirmed.Found {
					t.Fatalf("the unconfirmed answer reports read %t and found %t; want the worker's one read, which found no event", unconfirmed.Read, unconfirmed.Found)
				}
			}
			if !slices.Equal(board.reads, want) {
				t.Fatalf("the reconcile of a notification ahead of the workflow read read events by id %v; want %v", board.reads, want)
			}
		})
	}
}

type countedFailedIssueRead struct {
	record.Store
	err   error
	reads *atomic.Int32
}

func (r countedFailedIssueRead) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	r.reads.Add(1)
	return nil, r.err
}

func requireAbsentEventDoesNoCloseWork(t *testing.T) {
	checkAbsentEventDoesNoCloseWork(t, intake.IssueHint{
		Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, Lifecycle: true,
	})
}

// TestAnAbsentEventAtAVisibleRevisionDoesNoCloseWork: a notification names event 7005 of LEGION-7
// at revision 5, the workflow read shows LEGION-7 done at revision 5, and Dispatch stores no event
// 7005. The worker answers that the event is not stored and does no work for the notification: it
// reads no issue for the close, so a failing issue read cannot make the notification retry, and it
// records no receipt.
func TestAnAbsentEventAtAVisibleRevisionDoesNoCloseWork(t *testing.T) {
	t.Parallel()
	for name, hint := range map[string]intake.IssueHint{
		"a lifecycle notification": {Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, Lifecycle: true},
		"a parent move":            {Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, ParentChanged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkAbsentEventDoesNoCloseWork(t, hint)
		})
	}
}

func checkAbsentEventDoesNoCloseWork(t *testing.T, hint intake.IssueHint) {
	const project, issue = "LEGION", "LEGION-7"
	closeReadErr := errors.New("could not read the issue for the committed close")
	board := &countedEventBoard{}
	client := laggingWorkflowClient{snapshot: dispatch.WorkflowSnapshot{
		Issue: issue, Project: project, Revision: 5, Status: record.DoneStatus,
	}}
	issueReads := new(atomic.Int32)
	pool := isolatedOutboxPool(t)
	q := &taskIssueQueue{client: client, work: &workflowRuntime{
		pool: pool, records: countedFailedIssueRead{err: closeReadErr, reads: issueReads},
		dispatch: board, dispatchProject: project,
	}}
	err := q.reconcile(t.Context(), hint)
	if want := []liveDispatchIDRead{{Issue: issue, ID: 7005}}; !slices.Equal(board.reads, want) {
		t.Fatalf("the Dispatch reads = %v; want %v", board.reads, want)
	}
	var notStored *intake.DispatchEventNotStoredError
	if !errors.As(err, &notStored) || notStored.Issue != issue || notStored.Event != 7005 || notStored.Revision != 5 {
		t.Fatalf("the worker answered %v; want the missing event 7005 of %s at revision 5", err, issue)
	}
	if errors.Is(err, closeReadErr) || issueReads.Load() != 0 {
		t.Fatalf("the worker answered %v after %d issue reads; want no issue read for a notification whose event Dispatch does not store", err, issueReads.Load())
	}
	var receipts int
	if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where event_id = $1`, intake.DispatchEventID(7005)).Scan(&receipts); err != nil {
		t.Fatal(err)
	}
	if receipts != 0 {
		t.Fatalf("the notification of absent event 7005 left %d receipts; want none", receipts)
	}
}
