package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type readmittedRootSnapshot struct {
	dispatch.TaskIssueClient
	answer dispatch.WorkflowSnapshot
	err    error
}

func (s readmittedRootSnapshot) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return s.answer, s.err
}

type readmittedRootRecords struct {
	record.Store
	issue record.Issue
}

func (r readmittedRootRecords) Issue(context.Context, pgx.Tx, string) (*record.Issue, error) {
	issue := r.issue
	return &issue, nil
}

func TestAReadmittedRootsArchitectStartsOnceDispatchHoldsTheRootOpen(t *testing.T) {
	t.Parallel()
	const root = "LEGION-931"
	const readmittedAt = int64(20)
	pool := isolatedOutboxPool(t)
	closed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	recorded := record.Issue{Key: root, Tree: root, Project: "LEGION", Generation: 4,
		ReadmittedGeneration: 4, ReadmittedSeq: readmittedAt, ClosedOnChecksAt: &closed}
	plainParent := "LEGION-930"
	linked := recorded
	linked.Parent = &plainParent
	open := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Status: "todo", Open: true, Labeled: true, Revision: readmittedAt}
	moved := open
	moved.Status, moved.Open = "done", false
	forward := open
	forward.Status = "testing"
	elsewhere := open
	elsewhere.Project = "OTHER"
	joined := linked
	joined.Tree = plainParent
	neverClosed := linked
	neverClosed.ClosedOnChecksAt = nil
	bound := open
	bound.Parent = &dispatch.WorkflowTaskReference{Issue: plainParent, TaskKey: "default/child"}
	unlabelled := open
	unlabelled.Labeled = false
	behind := open
	behind.Revision = readmittedAt - 1
	unread := errors.New("Dispatch did not answer")
	for _, tc := range []struct {
		name   string
		record record.Issue
		answer dispatch.WorkflowSnapshot
		err    error
		starts bool
	}{
		{"the root is open and handed over at its readmission", recorded, open, nil, true},
		{"the root has a plain parent link", linked, open, nil, true},
		{"the root closed after its readmission", recorded, moved, nil, false},
		{"the root moved forward after its readmission", recorded, forward, nil, true},
		{"the root is in another project", recorded, elsewhere, nil, false},
		{"a parent task binds the root", linked, bound, nil, false},
		{"a parent task binds a root with no verified close", neverClosed, bound, nil, true},
		{"a root with no verified close has a plain parent link", neverClosed, open, nil, true},
		{"the root joined its parent's tree", joined, open, nil, false},
		{"the root is no longer handed over", recorded, unlabelled, nil, false},
		{"Dispatch has not read up to the readmission", recorded, behind, nil, false},
		{"Dispatch has no such root", recorded, dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}, false},
		{"Dispatch did not answer", recorded, dispatch.WorkflowSnapshot{}, unread, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{Store: record.NewStore(), issue: tc.record},
				dispatch: &outboxDispatch{}, dispatchProject: "LEGION", taskIssues: &taskIssueQueue{client: readmittedRootSnapshot{answer: tc.answer, err: tc.err}}}
			start := supervise.Claim{
				Token: mustClaimToken(t, root, claim.RoleArchitect), Project: "legion",
				Tree: root, Issue: root, Role: claim.RoleArchitect,
				Generation: 4, ServingGeneration: 3, State: supervise.StateLaunching,
			}
			err := w.checkArchitectProcessStart(t.Context(), start)
			switch {
			case tc.starts && err != nil:
				t.Fatalf("the architect of the root Dispatch holds open at its readmission waits: %v", err)
			case !tc.starts && !errors.Is(err, supervise.ErrLaunchWaits):
				t.Fatalf("the architect's start = %v, want a launch wait", err)
			case errors.Is(tc.err, unread) && !errors.Is(err, unread):
				t.Fatalf("the architect's start = %v, want the unanswered read beside the wait", err)
			}
		})
	}
}

func TestAReadmittedRootWithAParentStartsWhereItsLogShowsNothingLater(t *testing.T) {
	t.Parallel()
	const root, readmittedAt = "LEGION-931", int64(20)
	parent := "LEGION-930"
	pool := isolatedOutboxPool(t)
	closed := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	recorded := record.Issue{Key: root, Tree: root, Parent: &parent, Project: "LEGION", Generation: 4,
		ReadmittedGeneration: 4, ReadmittedSeq: readmittedAt, ClosedOnChecksAt: &closed}
	person, session := dispatch.Actor{Kind: "user", ID: "smoke"}, dispatch.Actor{Kind: "session", ID: "ses-other"}
	linked := func(seq int64) json.RawMessage {
		return nativeStatusMove(root, seq, person, "todo", map[string]any{"parent": parent, "changed": []string{"parent"}})
	}
	todo := nativeStatusMove(root, readmittedAt, person, "todo", nil)
	unread := errors.New("Dispatch did not answer")
	for _, tc := range []struct {
		name   string
		log    []json.RawMessage
		status string
		task   *dispatch.WorkflowTaskReference
		err    error
		starts bool
	}{
		{name: "nothing follows its todo", log: []json.RawMessage{todo}, starts: true},
		{name: "it got the parent just before its todo", log: []json.RawMessage{linked(19), todo}, starts: true},
		{name: "it got the parent after its todo", log: []json.RawMessage{todo, linked(21)}, starts: true},
		{name: "the daemon moves it to in_progress after its todo", status: "in_progress", starts: true, log: []json.RawMessage{todo,
			nativeStatusMove(root, 21, dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(root)}, "in_progress", nil)}},
		{name: "a person parks it and a session sets it to todo", log: []json.RawMessage{todo,
			nativeStatusMove(root, 21, person, "backlog", nil), nativeStatusMove(root, 22, session, "todo", nil)}},
		{name: "a person parks it and the workflow read still shows its todo", log: []json.RawMessage{todo, nativeStatusMove(root, 21, person, "backlog", nil)}},
		{name: "its parent is parked after its todo", log: []json.RawMessage{todo,
			issueEvent(root, 21, intake.StopReachedEventType, person, map[string]any{"by": parent, "by_seq": 9, "cause": "backlog"})}},
		{name: "a task of the parent binds it", log: []json.RawMessage{todo}, task: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child"}},
		{name: "Dispatch does not answer the workflow read", log: []json.RawMessage{todo}, err: unread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &nativeStopBoard{events: map[int64]json.RawMessage{}}
			answer := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Status: cmp.Or(tc.status, "todo"), Open: true, Labeled: true, Parent: tc.task}
			for _, raw := range tc.log {
				var event struct{ ID, Seq int64 }
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				board.events[event.ID], answer.Revision = raw, event.Seq
			}
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{Store: record.NewStore(), issue: recorded},
				dispatch: board, dispatchProject: "LEGION"}
			w.taskIssues = &taskIssueQueue{work: w, client: readmittedRootSnapshot{answer: answer, err: tc.err}}
			err := w.checkArchitectProcessStart(t.Context(), supervise.Claim{
				Token: mustClaimToken(t, root, claim.RoleArchitect), Project: "legion",
				Tree: root, Issue: root, Role: claim.RoleArchitect,
				Generation: 4, ServingGeneration: 3, State: supervise.StateLaunching,
			})
			switch {
			case tc.starts && err != nil:
				t.Fatalf("the architect of the reopened root waits: %v", err)
			case !tc.starts && !errors.Is(err, supervise.ErrLaunchWaits):
				t.Fatalf("the architect's start = %v, want a launch wait", err)
			case tc.err != nil && !errors.Is(err, tc.err):
				t.Fatalf("the architect's start = %v, want the unanswered read beside the wait", err)
			}
		})
	}
}
