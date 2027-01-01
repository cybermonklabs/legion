package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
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
