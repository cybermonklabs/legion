package store

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// A suspension decided at the close of a lingering root reaches a child that the root handed over to its own tree
// after the decision: while that hand-over stands (a row in handovers that is not cancelled), the suspension does
// not act, so the child's Sandbox stays. A child with no hand-over, or whose hand-over was cancelled, is still
// suspended. INFRA-10020's reviewer proved this test red at 5663cf7b and the condition green.
func TestALateIssueSuspensionLeavesTheSandboxOfAChildWhoseHandOverStands(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		handedOver, cancelled, wantAct bool
	}{
		"no hand-over":                {wantAct: true},
		"its hand-over was cancelled": {handedOver: true, cancelled: true, wantAct: true},
		"its hand-over stands":        {handedOver: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := migratedStore(t)
			ctx := context.Background()
			openLingeringTree(t, st)
			putRunIssue(t, st, record.Issue{Key: childIssue, Tree: rootIssue, Project: "LEGION", Title: "child",
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1})
			if tc.handedOver {
				if _, err := st.Pool().Exec(ctx, `insert into handovers (issue, tree, linger_generation, cancelled) values ($1, $2, 1, $3)`,
					childIssue, rootIssue, tc.cancelled); err != nil {
					t.Fatal(err)
				}
			}
			act, err := st.IssueSuspension(ctx, "legion", IssueClose{Issue: childIssue, Tree: rootIssue,
				IssueGeneration: 1, TreeGeneration: 1, Row: 10}, record.OutOfWorkflow)
			if err != nil && (tc.wantAct || !errors.Is(err, wait.ErrWaiting)) {
				t.Fatal(err)
			}
			if act != tc.wantAct {
				t.Fatalf("the suspension from the old root's close acts = %t, want %t", act, tc.wantAct)
			}
		})
	}
}
