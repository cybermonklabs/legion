package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestBootListingsApplyStatusToAChildOnItsNextChange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		listed string
		status string
		phase  phase.Phase
	}{
		{listed: "todo", status: "in_progress", phase: phase.Planning},
		{listed: "backlog", status: "backlog", phase: phase.Done},
		{listed: "in_progress", status: "in_progress", phase: phase.Planning},
	} {
		t.Run(tc.listed, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool, admission := migratedPool(t), quiet(t, 2)
			const root, child = "LEGION-1", "LEGION-2"
			seedSlottedInPhase(t, pool, testProject, root, "A", phase.Implementing, nil)
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				approved := 1
				if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26",
					LatestVersion: 1, ApprovedVersion: &approved}); err != nil {
					t.Fatal(err)
				}
				if err := seedPut(ctx, tx, records, record.Issue{Key: child, Tree: root, Parent: &parent, Project: testProject,
					Title: child, Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Rank: "B1",
					Phase: phase.Planning, Generation: 2, NextChange: 2, NextChanges: 1,
					Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 2}); err != nil {
					t.Fatal(err)
				}
			})

			reconcileWithPosition(t, pool, admission, []dispatch.IssueSummary{{Key: child, Parent: &parent, Title: child,
				Status: tc.listed, Rank: "B0", LastSeq: 4, ResolvedRepo: "acme/widgets"}}, 1, 1, false)
			assertListing := func() {
				t.Helper()
				got := issue(t, pool, child)
				if got.Tree != root || got.Generation != 2 || got.NextChange != 2 || got.NextChanges != 1 ||
					got.Status != tc.status || got.Phase != tc.phase || got.DispatchStatus != tc.listed || got.LastDispatchSeq != 4 || got.Rank != "B0" {
					t.Fatalf("child = %+v, want change 2 in tree %s at %s with status %s and the listing's %s and rank B0 at sequence 4",
						got, root, tc.phase, tc.status, tc.listed)
				}
			}
			assertListing()

			apply(t, pool, admission, "older-todo", intake.DispatchIssue{Key: child, Parent: root, Title: child,
				Type: "issue.updated", Status: "todo", Rank: "B1", Seq: 3, StatusMoveSeq: 3, ResolvedRepo: "acme/widgets"}, admission.engine)
			assertListing()
		})
	}
}
