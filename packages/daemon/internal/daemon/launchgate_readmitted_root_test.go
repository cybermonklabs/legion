package daemon

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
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
