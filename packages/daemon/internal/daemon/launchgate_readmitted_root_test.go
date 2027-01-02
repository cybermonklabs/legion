package daemon

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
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
	t.Run("a later person Todo releases an ordinary stop after a verified close", func(t *testing.T) {
		board := &outboxDispatch{issue: open}
		snapshot := dispatch.WorkflowSnapshot{Issue: root, Project: "LEGION", Revision: readmittedAt,
			Open: true, Labeled: true, Status: "todo", Lifecycle: &report.TaskLifecycle{
				CloseSeq: 11, Last: &report.TaskLifecycleEvent{Seq: 18, Cause: "backlog"},
				Resumed: &report.TaskLifecycleEvent{Seq: readmittedAt, Status: "todo", ClearsSeq: 18,
					Actor: report.TaskLifecycleActor{Kind: "user", ID: "person"}},
			}}
		w := &workflowRuntime{pool: pool, records: readmittedRootRecords{issue: recorded}, dispatch: board, dispatchProject: "LEGION",
			taskIssues: &taskIssueQueue{client: nativeRecoverySnapshots{snapshot: &snapshot}}}
		start := supervise.Claim{Issue: root, Tree: root, Role: claim.RoleArchitect, ServingGeneration: 3, Generation: 4}
		if err := w.checkArchitectProcessStart(t.Context(), start); err != nil {
			t.Fatalf("the matching person Todo did not authorize the new generation: %v", err)
		}
	})
}

func TestAnExistingArchitectWaitsForTheDispatchHold(t *testing.T) {
	t.Parallel()
	const issue, parent = "LEGION-933", "LEGION-932"
	pool := isolatedOutboxPool(t)
	local := record.Issue{Key: issue, Tree: parent, Project: "LEGION", Parent: new(parent), Generation: 3}
	start := supervise.Claim{Role: claim.RoleArchitect, Issue: issue, Tree: parent, ServingGeneration: 3}
	for _, tc := range []struct {
		name   string
		status string
		life   *report.TaskLifecycle
		wait   bool
	}{
		{name: "the parent's stop is still held", life: &report.TaskLifecycle{
			Holding: &report.TaskLifecycleEvent{Seq: 8, By: parent, Cause: "backlog"}, HoldSeq: 8,
		}, wait: true},
		{name: "Dispatch shows no hold", life: &report.TaskLifecycle{}},
		{name: "the older server does not expose the lifecycle"},
		{name: "the managing parent parked the child without putting it on hold", status: "backlog", life: &report.TaskLifecycle{}, wait: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			status := tc.status
			if status == "" {
				status = "in_progress"
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Status: status,
				Open: true, Labeled: true, Parent: &dispatch.WorkflowTaskReference{Issue: parent}, Revision: 8, Lifecycle: tc.life}
			w := &workflowRuntime{pool: pool, records: readmittedRootRecords{issue: local},
				taskIssues: &taskIssueQueue{client: nativeRecoverySnapshots{snapshot: &snapshot}}}
			err := w.checkArchitectProcessStart(t.Context(), start)
			if tc.wait && !errors.Is(err, supervise.ErrLaunchWaits) || !tc.wait && err != nil {
				t.Fatalf("restart with a Dispatch hold = %t: %v", tc.wait, err)
			}
		})
	}
}
