package daemon

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
		{"a parent task binds a root with no verified close", neverClosed, bound, nil, false},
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
