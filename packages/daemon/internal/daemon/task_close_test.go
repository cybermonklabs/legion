package daemon

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func deliveredSnapshot(issue string, edit func(*dispatch.WorkflowSnapshot)) dispatch.WorkflowSnapshot {
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue, Project: "LEGION", Revision: 9, Open: true, Status: "in_progress", Labeled: true,
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "implement", Key: "implement", Attempt: "a1"}, {ID: "review", Key: "review", Attempt: "a2"}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "a1", Task: "implement", TaskKey: "implement", Current: true, Delivered: true},
			{ID: "a2", Task: "review", TaskKey: "review", Current: true, PassStands: true},
		},
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 42, Head: strings.Repeat("a", 40),
			Merge: strings.Repeat("b", 40), State: "merged", Base: "main", Protected: true}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: "acme/widgets", Head: strings.Repeat("b", 40), Serial: 3, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "unit", State: "yes", Cursor: 7}}}},
	}
	if edit != nil {
		edit(&snapshot)
	}
	return snapshot
}

func TestASnapshotOfADeliveredIssueAsksOneClose(t *testing.T) {
	t.Parallel()
	pending := func(s *dispatch.WorkflowSnapshot) { s.Checks[0].Checks[0].State, s.Checks[0].Checks[0].Cursor = "unknown", 0 }
	for _, tc := range []struct {
		name      string
		snapshots []func(*dispatch.WorkflowSnapshot)
		refuse    []bool
		rows      []int
	}{
		{name: "a protected delivery whose checks passed, read twice", snapshots: []func(*dispatch.WorkflowSnapshot){nil, nil}, rows: []int{1, 1}},
		{name: "an unprotected delivery", snapshots: []func(*dispatch.WorkflowSnapshot){func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].Protected = false }}, rows: []int{0}},
		{name: "a failed check", snapshots: []func(*dispatch.WorkflowSnapshot){func(s *dispatch.WorkflowSnapshot) { s.Checks[0].Checks[0].State = "no" }}, rows: []int{0}},
		{name: "a pending check, then its pass", snapshots: []func(*dispatch.WorkflowSnapshot){pending, nil}, rows: []int{0, 1}},
		{name: "a refused close, then the next passing read", snapshots: []func(*dispatch.WorkflowSnapshot){nil, nil}, refuse: []bool{true, false}, rows: []int{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatchProject: "LEGION", log: quietLogger(), now: time.Now}
			issue := "LEGION-7"
			for at, edit := range tc.snapshots {
				if err := w.closeDelivered(context.Background(), deliveredSnapshot(issue, edit)); err != nil {
					t.Fatalf("read %d: %v", at, err)
				}
				if rows := statusRowsOf(t, pool, issue); rows != tc.rows[at] {
					t.Fatalf("status rows after read %d = %d, want %d", at, rows, tc.rows[at])
				}
				if tc.rows[at] == 1 {
					wantsOneCloseRow(t, pool, issue, "in_progress")
				}
				if at < len(tc.refuse) && tc.refuse[at] {
					finishRowsOf(t, pool, issue)
				}
			}
		})
	}
}
