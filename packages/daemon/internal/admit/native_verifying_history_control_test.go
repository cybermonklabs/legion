package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
			const root = "LEGION-896"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: "verifying", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
				OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 14,
			})
			summary := provenListing(dispatch.IssueSummary{
				Key: root, ResolvedRepo: "acme/widgets", Title: "newer listing", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 19,
			}, 19)
			if tc.after != 0 {
				summary.TaskRootHistory = &intake.TaskRootHistoryRead{After: tc.after, Through: tc.through}
			}
			reconcileNative(t, pool, admission, summary)
			got := issue(t, pool, root)
			if got.Generation != tc.generation || tc.generation == 3 && got.LastDispatchSeq != 14 || tc.generation == 4 && got.LastDispatchSeq != 19 {
				t.Fatalf("proof from %d through %d left the ordinary root in generation %d at revision %d", tc.after, tc.through, got.Generation, got.LastDispatchSeq)
			}
		})
	}
}

// TestNativeVerifyingRootReadmitsAtItsProvenMoveOrNotAtAll: a native verifying root listed at todo
// at 5, whose history read covers the todo, records the move back to todo at 3 that its listing
// proves (E6 3130c451). A listing that proves no move re-admits nothing: it does not record the
// listing's own 5, and the root waits for its event.
func TestNativeVerifyingRootReadmitsAtItsProvenMoveOrNotAtAll(t *testing.T) {
	for _, tc := range []struct {
		name       string
		moved      int64
		generation uint64
		readmitted int64
		lastSeq    int64
	}{
		{name: "the listing proves the move at 3", moved: 3, generation: 4, readmitted: 3, lastSeq: 5},
		{name: "the listing proves no move", generation: 3, lastSeq: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := quiet(t, 1)
			const root = "LEGION-897"
			putIssue(t, pool, record.Issue{
				Key: root, Tree: root, Project: testProject, Title: "verifying", Rank: "A", HandedOver: true,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
				OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 2,
			})
			summary := provenListing(dispatch.IssueSummary{
				Key: root, ResolvedRepo: "acme/widgets", Title: "newer listing", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 5,
			}, tc.moved)
			summary.TaskRootHistory = &intake.TaskRootHistoryRead{After: 2, Through: 5}
			reconcileNative(t, pool, admission, summary)
			got := issue(t, pool, root)
			if got.Generation != tc.generation || got.ReadmittedSeq != tc.readmitted || got.LastDispatchSeq != tc.lastSeq {
				t.Fatalf("the listing at 5 with the move at %d left the root in generation %d, re-admitted at %d, at revision %d; want generation %d, re-admitted at %d, at revision %d",
					tc.moved, got.Generation, got.ReadmittedSeq, got.LastDispatchSeq, tc.generation, tc.readmitted, tc.lastSeq)
			}
		})
	}
}

func reconcileNative(t *testing.T, pool *pgxpool.Pool, admission *Admission, summary intake.DispatchIssue) {
	t.Helper()
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Reconcile(ctx, tx, []intake.DispatchIssue{summary}, intake.NoBarrier(), intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestAnUnknownBarrierKeepsRecoveryWorkWhoseHistoryNeedsAReread(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 1)
	const root = "LEGION-896"
	putIssue(t, pool, record.Issue{
		Key: root, Tree: root, Project: testProject, Title: "verifying", Rank: "A", HandedOver: true,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Verifying,
		OwnState: record.IssueVerifying, Generation: 3, Status: "in_progress", DispatchStatus: "in_progress", LastDispatchSeq: 14,
	})
	summary := provenListing(dispatch.IssueSummary{
		Key: root, ResolvedRepo: "acme/widgets", Title: "newer listing", Status: "todo", Rank: "B", HandedOver: true, LastSeq: 19,
	}, 19)
	summary.TaskRootHistory = &intake.TaskRootHistoryRead{After: 13, Through: 19}
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.RecoverWithCatchUp(ctx, tx, []intake.DispatchIssue{summary}, intake.RecoveryBarrier{}, intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
	if got := issue(t, pool, root); got.Generation != 3 || got.LastDispatchSeq != 14 {
		t.Fatalf("the history read crossed a newer cursor and changed %s: %+v", root, got)
	}
	if !admission.HoldsIssue(root) {
		t.Fatal("the recovery listing was lost when both the stream barrier and the history needed a new read")
	}
}
