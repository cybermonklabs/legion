package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

type laggingWorkflowClient struct {
	dispatch.TaskIssueClient
	snapshot dispatch.WorkflowSnapshot
}

func (c laggingWorkflowClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

type answeredEventBoard struct {
	dispatch.Client
	raw   json.RawMessage
	found bool
	err   error
	reads []liveDispatchIDRead
}

func (b *answeredEventBoard) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	b.reads = append(b.reads, liveDispatchIDRead{Issue: issue, ID: id})
	return b.raw, b.found, b.err
}

func storedEventOf(t *testing.T, event dispatch.Event) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode the event Dispatch stores: %v", err)
	}
	return raw
}

// TestANotificationWhoseEventDispatchDoesNotStoreIsAnsweredNotStored: a notification names event
// 7005 of LEGION-7 at revision 5, and Dispatch's workflow read of LEGION-7 shows revision 4. The
// issue worker reads the event by its id once. Where Dispatch stores no such event, or stores it
// for another issue, the worker answers that Dispatch does not store it, and the intake drops the
// notification once. Where the read fails, or Dispatch stores the event as named, the worker keeps
// the failure, and the intake returns the notification to be read again.
func TestANotificationWhoseEventDispatchDoesNotStoreIsAnsweredNotStored(t *testing.T) {
	t.Parallel()
	const key, project = "LEGION-7", "LEGION"
	hint := intake.IssueHint{Issue: key, Kind: "issue.updated", Event: 7005, Revision: 5}
	errUnavailable := errors.New("Dispatch answered 503 to the read of the event")
	for _, tc := range []struct {
		name      string
		hint      intake.IssueHint
		board     *answeredEventBoard
		notStored bool
		reads     int
	}{
		{name: "Dispatch stores no event of the id", hint: hint, board: &answeredEventBoard{}, notStored: true, reads: 1},
		{name: "Dispatch stores the id for another issue", hint: hint, board: &answeredEventBoard{found: true,
			raw: storedEventOf(t, dispatch.Event{ID: hint.Event, Seq: 2, Type: hint.Kind, IssueKey: "LEGION-8"})}, notStored: true, reads: 1},
		{name: "the read of the event fails", hint: hint, board: &answeredEventBoard{err: errUnavailable}, reads: 1},
		{name: "Dispatch stores the event as named", hint: hint, board: &answeredEventBoard{found: true,
			raw: storedEventOf(t, dispatch.Event{ID: hint.Event, Seq: hint.Revision, Type: hint.Kind, IssueKey: key})}, reads: 1},
		{name: "a wake that names no event", hint: intake.IssueHint{Issue: key, Revision: 5, Reload: true}, board: &answeredEventBoard{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := laggingWorkflowClient{snapshot: dispatch.WorkflowSnapshot{Issue: key, Project: project, Revision: 4, Open: true}}
			q := &taskIssueQueue{client: client, work: &workflowRuntime{dispatch: tc.board, dispatchProject: project}}
			err := q.reconcile(t.Context(), tc.hint)
			var unstored *intake.DispatchEventNotStoredError
			answeredNotStored := errors.As(err, &unstored)
			if answeredNotStored != tc.notStored {
				t.Fatalf("the reconcile of %s against a workflow at revision 4 answered %v; want a not-stored answer = %t", key, err, tc.notStored)
			}
			if tc.notStored && (unstored.Issue != key || unstored.Event != hint.Event || unstored.Revision != hint.Revision) {
				t.Fatalf("the not-stored answer names event %d of %s at revision %d; want the notification's, %d of %s at %d",
					unstored.Event, unstored.Issue, unstored.Revision, hint.Event, key, hint.Revision)
			}
			if !tc.notStored {
				var behind workflowBehindError
				if !errors.As(err, &behind) {
					t.Fatalf("the reconcile of %s answered %v; want the workflow kept behind the notification, so the intake reads it again", key, err)
				}
				if tc.board.err != nil && !errors.Is(err, tc.board.err) {
					t.Fatalf("the reconcile of %s answered %v; want the failed read of the event in it", key, err)
				}
			}
			if len(tc.board.reads) != tc.reads {
				t.Fatalf("the reads of events by id = %v; want %d", tc.board.reads, tc.reads)
			}
		})
	}
}
