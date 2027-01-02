package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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
// reads no event for it and answers that the event is unconfirmed, so the intake gives the
// notification back and asks Dispatch about the event only once the notification is old. A wake that
// names no event, and a notification of another project's issue, keep the plain answer.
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
			if tc.unconfirmed && (unconfirmed.Issue != tc.hint.Issue || unconfirmed.Event != tc.hint.Event || unconfirmed.Revision != tc.hint.Revision) {
				t.Fatalf("the unconfirmed answer names event %d of %s at revision %d; want the notification's, %d of %s at %d",
					unconfirmed.Event, unconfirmed.Issue, unconfirmed.Revision, tc.hint.Event, tc.hint.Issue, tc.hint.Revision)
			}
			if len(board.reads) != 0 {
				t.Fatalf("the reconcile of a notification ahead of the workflow read read events by id %v; want none", board.reads)
			}
		})
	}
}

type failedCloseIssueRead struct {
	record.Store
	err error
}

func (r failedCloseIssueRead) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	return nil, r.err
}

// failedLaterIssueRead answers the first read of an issue, the task notices' read, with no issue,
// and fails each later read, such as the read for the committed close.
type failedLaterIssueRead struct {
	record.Store
	err   error
	reads *atomic.Int32
}

func (r failedLaterIssueRead) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	if r.reads.Add(1) == 1 {
		return nil, nil
	}
	return nil, r.err
}

func failedEveryIssueRead(err error) record.Store { return failedCloseIssueRead{err: err} }

func requireMissingEventKeepsCloseReadFailure(t *testing.T) {
	checkMissingEventKeepsCloseReadFailure(t, intake.IssueHint{
		Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, Lifecycle: true,
	}, failedEveryIssueRead)
}

func TestParentMoveOfADoneIssueKeepsTheCloseReadFailure(t *testing.T) {
	t.Parallel()
	checkMissingEventKeepsCloseReadFailure(t, intake.IssueHint{
		Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, ParentChanged: true,
	}, failedEveryIssueRead)
}

// TestAMissingEventBesideALaterFailedCloseReadKeepsBoth: the task notices read the issue and find
// none, so they pass, and the read for the committed close fails later in the reconcile. The
// answer holds the missing event beside that failure, as where the task notices' own read fails.
func TestAMissingEventBesideALaterFailedCloseReadKeepsBoth(t *testing.T) {
	t.Parallel()
	for name, hint := range map[string]intake.IssueHint{
		"a lifecycle notification": {Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, Lifecycle: true},
		"a parent move":            {Issue: "LEGION-7", Kind: "issue.updated", Event: 7005, Revision: 5, ParentChanged: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkMissingEventKeepsCloseReadFailure(t, hint, func(err error) record.Store {
				return failedLaterIssueRead{err: err, reads: new(atomic.Int32)}
			})
		})
	}
}

func checkMissingEventKeepsCloseReadFailure(t *testing.T, hint intake.IssueHint, records func(error) record.Store) {
	const project, issue = "LEGION", "LEGION-7"
	closeReadErr := errors.New("could not read the issue for the committed close")
	board := &countedEventBoard{}
	client := laggingWorkflowClient{snapshot: dispatch.WorkflowSnapshot{
		Issue: issue, Project: project, Revision: 5, Status: record.DoneStatus,
	}}
	q := &taskIssueQueue{client: client, work: &workflowRuntime{
		pool: isolatedOutboxPool(t), records: records(closeReadErr),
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
	if !errors.Is(err, closeReadErr) {
		t.Fatalf("the worker answered %v; want it to retain the independent close read failure", err)
	}
}
