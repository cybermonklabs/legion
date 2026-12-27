package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestNativeVerifyingRootKeepsOrdinaryAdmissionAfterItsHistoryIsRead(t *testing.T) {
	for _, tc := range []struct {
		name       string
		after      int64
		through    int64
		generation uint64
	}{
		{name: "covers the ordinary todo", after: 14, through: 19, generation: 4},
		{name: "local root moved after the read", after: 13, through: 19, generation: 3},
		{name: "read stopped before the todo", after: 14, through: 18, generation: 3},
		{name: "no verified history", generation: 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			admission.engine.UseTaskSynchronize()
			const root = "LEGION-896"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: "verifying", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
				OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 14,
			})
			summary := intake.ListedIssue(dispatch.IssueSummary{
				Key: root, ResolvedRepo: "acme/widgets", Title: "newer listing", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 19,
			})
			if tc.after != 0 {
				summary.TaskRootHistory = &intake.TaskRootHistoryRead{After: tc.after, Through: tc.through}
			}
			if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
				if err := testpg.TakeExclusive(ctx, tx); err != nil {
					return err
				}
				ctx, settle := intake.OpenSettlers(ctx, admission)
				if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{summary}, 0, intake.DispatchConsumerPosition{}); err != nil {
					return err
				}
				return settle(ctx, tx)
			}); err != nil {
				t.Fatal(err)
			}
			got := issue(t, pool, root)
			if got.Generation != tc.generation || tc.generation == 3 && got.LastDispatchSeq != 14 || tc.generation == 4 && got.LastDispatchSeq != 19 {
				t.Fatalf("proof from %d through %d left the ordinary root in generation %d at revision %d", tc.after, tc.through, got.Generation, got.LastDispatchSeq)
			}
		})
	}
}
