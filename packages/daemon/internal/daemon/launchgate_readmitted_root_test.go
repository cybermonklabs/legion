package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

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
	open := dispatch.Issue{Key: root, Project: "LEGION", Status: "todo", HandedOver: true, LastSeq: readmittedAt}
	moved := open
	moved.Status = "done"
	elsewhere := open
	elsewhere.Project = "OTHER"
	child := open
	parent := "LEGION-930"
	child.Parent = &parent
	unlabelled := open
	unlabelled.HandedOver = false
	behind := open
	behind.LastSeq = readmittedAt - 1
	unread := errors.New("Dispatch did not answer")
	for _, tc := range []struct {
		name   string
		answer dispatch.Issue
		err    error
		starts bool
	}{
		{"the root is open and handed over at its readmission", open, nil, true},
		{"the root moved on after its readmission", moved, nil, false},
		{"the root is in another project", elsewhere, nil, false},
		{"the root has a parent now", child, nil, false},
		{"the root is no longer handed over", unlabelled, nil, false},
		{"Dispatch has not read up to the readmission", behind, nil, false},
		{"Dispatch has no such root", dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}, false},
		{"Dispatch did not answer", dispatch.Issue{}, unread, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &outboxDispatch{issue: tc.answer, getErr: tc.err}
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{Store: record.NewStore(), issue: recorded},
				dispatch: board, dispatchProject: "LEGION", taskIssues: &taskIssueQueue{}}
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

type linkedRootSnapshot struct {
	dispatch.TaskIssueClient
	answer dispatch.WorkflowSnapshot
	err    error
}

func (s linkedRootSnapshot) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return s.answer, s.err
}

type linkedRootBoard struct {
	*nativeStopBoard
	row dispatch.Issue
}

func (b *linkedRootBoard) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return b.row, nil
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
		row    int64
		task   *dispatch.WorkflowTaskReference
		err    error
		starts bool
	}{
		{name: "nothing follows its todo", log: []json.RawMessage{todo}, starts: true},
		{name: "it got the parent just before its todo", log: []json.RawMessage{linked(19), todo}, starts: true},
		{name: "it got the parent after its todo", log: []json.RawMessage{todo, linked(21)}},
		{name: "a person parks it and a session sets it to todo", log: []json.RawMessage{todo,
			nativeStatusMove(root, 21, person, "backlog", nil), nativeStatusMove(root, 22, session, "todo", nil)}},
		{name: "a person parks it between the two reads", log: []json.RawMessage{todo, nativeStatusMove(root, 21, person, "backlog", nil)}, row: readmittedAt},
		{name: "its parent is parked after its todo", log: []json.RawMessage{todo,
			issueEvent(root, 21, intake.StopReachedEventType, person, map[string]any{"by": parent, "by_seq": 9, "cause": "backlog"})}},
		{name: "a task of the parent binds it", log: []json.RawMessage{todo}, task: &dispatch.WorkflowTaskReference{Issue: parent, TaskKey: "default/child"}},
		{name: "Dispatch does not answer the workflow read", log: []json.RawMessage{todo}, err: unread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			board := &linkedRootBoard{nativeStopBoard: &nativeStopBoard{events: map[int64]json.RawMessage{}},
				row: dispatch.Issue{Key: root, Project: "LEGION", Status: "todo", HandedOver: true, Parent: &parent}}
			for _, raw := range tc.log {
				var event struct{ ID, Seq int64 }
				if err := json.Unmarshal(raw, &event); err != nil {
					t.Fatal(err)
				}
				board.events[event.ID], board.row.LastSeq = raw, event.Seq
			}
			shown := board.row.LastSeq
			if tc.row != 0 {
				board.row.LastSeq = tc.row
			}
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{Store: record.NewStore(), issue: recorded},
				dispatch: board, dispatchProject: "LEGION", taskIssues: &taskIssueQueue{client: linkedRootSnapshot{err: tc.err,
					answer: dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Status: "todo", Open: true, Labeled: true, Parent: tc.task, Revision: shown}}}}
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

func TestAWarmRootArchitectUsesCurrentDispatchStopAndPlacement(t *testing.T) {
	t.Parallel()
	const root, parent = "LEGION-931", "LEGION-930"
	pool := isolatedOutboxPool(t)
	recorded := recordedOn(root, root, "in_progress")
	recorded.Parent, recorded.LastDispatchSeq = record.ParentOf(parent), 7
	for _, tc := range []struct {
		name, status, parent string
		labeled, held        bool
		revision             int64
		workflowErr          error
		starts               bool
	}{
		{name: "Backlog", status: "backlog", parent: parent, labeled: true, revision: 8},
		{name: "label removed", status: "in_progress", parent: parent, revision: 8},
		{name: "coherent held Todo", status: "todo", parent: parent, labeled: true, held: true, revision: 8},
		{name: "newer placement", status: "in_progress", parent: parent, labeled: true, revision: 7},
		{name: "Dispatch no longer holds the root", status: "todo", parent: parent, labeled: true, revision: 8, starts: true},
		{name: "older Dispatch returns no workflow route", status: "in_progress", parent: parent, labeled: true,
			workflowErr: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}, starts: true},
		{name: "older Dispatch shows Backlog", status: "backlog", parent: parent, labeled: true,
			workflowErr: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}},
		{name: "workflow issue missing", status: "in_progress", parent: parent, labeled: true,
			workflowErr: &dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound}},
		{name: "workflow permission refused", status: "in_progress", parent: parent, labeled: true,
			workflowErr: &dispatch.Error{Status: http.StatusForbidden}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := observedUnder(root, tc.status, tc.parent, 8, tc.labeled)
			snapshot := dispatch.WorkflowSnapshot{
				Issue: root, Project: recorded.Project, Open: true, Labeled: tc.labeled, Status: tc.status, Revision: tc.revision,
			}
			if tc.held {
				snapshot.Lifecycle = &report.TaskLifecycle{Holding: &report.TaskLifecycleEvent{Seq: 8, Cause: "backlog", By: root}}
			}
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{Store: record.NewStore(), issue: recorded},
				dispatch:   &linkedRootBoard{row: row},
				taskIssues: &taskIssueQueue{client: linkedRootSnapshot{answer: snapshot, err: tc.workflowErr}}}
			err := w.checkArchitectProcessStart(t.Context(), supervise.Claim{
				Token: mustClaimToken(t, root, claim.RoleArchitect), Project: "legion", Tree: root, Issue: root, Role: claim.RoleArchitect,
				Generation: 2, ServingGeneration: recorded.Generation, State: supervise.StateLaunching,
			})
			switch {
			case tc.starts && err != nil:
				t.Fatalf("the current Dispatch revision allows this warm architect to start: %v", err)
			case !tc.starts && !errors.Is(err, supervise.ErrLaunchWaits):
				t.Fatalf("the warm architect's start = %v, want it to wait for current Dispatch authority", err)
			}
		})
	}
}

func TestAWarmRootArchitectStartsAfterRecoveryWithARetainedFormerParent(t *testing.T) {
	t.Parallel()
	const root, former, current = "LEGION-931", "LEGION-930", "LEGION-939"
	recorded := recordedOn(root, root, "in_progress")
	recorded.Parent, recorded.DispatchStatus, recorded.LastDispatchSeq = record.ParentOf(former), "in_progress", 7
	line := newAncestryLine(t, former, recorded)
	line.client.issues[root] = observedUnder(root, "in_progress", current, 8, true)
	w := line.w
	w.dispatchProject = recorded.Project
	w.taskIssues = &taskIssueQueue{client: linkedRootSnapshot{answer: dispatch.WorkflowSnapshot{
		Issue: root, Project: recorded.Project, Open: true, Labeled: true, Status: "in_progress", Revision: 8,
	}}}
	ctx := t.Context()
	if err := w.applyUnseenListedStatus(ctx, intake.DispatchIssue{
		Key: root, Seq: 8, Status: "in_progress", Parent: current, ParentKnown: true, HandedOver: true,
	}); err != nil {
		t.Fatalf("recover the issue from the current Dispatch listing: %v", err)
	}
	if got := readIssue(t, line.pool, root); got == nil || got.Tree != root || intake.ParentKey(got.Parent) != former {
		t.Fatalf("the fixture did not retain an independent tree and the previous parent after listing recovery: %+v", got)
	}
	if err := w.checkArchitectProcessStart(ctx, supervise.Claim{
		Token: mustClaimToken(t, root, claim.RoleArchitect), Project: "legion", Tree: root, Issue: root, Role: claim.RoleArchitect,
		Generation: 2, ServingGeneration: recorded.Generation, State: supervise.StateLaunching,
	}); err != nil {
		t.Fatalf("the warm independent architect waited despite a current coherent Dispatch read: %v", err)
	}
}
