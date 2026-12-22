package workflow

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAChildRequestReopensItsClosedTreeOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, rootStatus  string
		confirmed, merged bool
	}{
		{"merged request after cleanup confirms", "in_progress", true, true},
		{"merged request while cleanup is reserved", "in_progress", false, true},
		{"never-merged rerun while cleanup is reserved", "in_progress", false, false},
		{"merged request while the root is parked", "backlog", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-208", "LEGION-209"
			ctx := t.Context()
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			records := record.NewStore()
			seedIssue(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Done, Status: tc.rootStatus, HandedOver: true, Generation: 4, TreeGeneration: 2, LastDispatchSeq: 8})
			seedIssue(t, pool, record.Issue{Key: child, Tree: root, Parent: new(root), Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Phase: phase.Done, Status: "done", Generation: 5, LastDispatchSeq: 8})
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if _, err := records.OpenTreeLifecycle(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if _, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if tc.confirmed {
					if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", root, 1); err != nil {
						return err
					}
				}
				if tc.merged {
					_, err := records.PutMergeSnapshot(ctx, tx, child, record.Merge{
						Repo: "acme/widgets", Number: 11, Head: "head-11", SHA: "merge-11", Base: "main", MergedAt: engine.now(),
					})
					return err
				}
				return records.ConfirmNeverMerged(ctx, tx, child)
			})
			apply := func(id string) {
				t.Helper()
				fact := intake.DispatchIssue{Key: child, Parent: root, Status: "todo", ResolvedRepo: "acme/widgets", Type: "issue.updated", Seq: 9, PersonActor: "person"}
				if _, err := intake.ApplyFact(ctx, pool, "dispatch", id, fact, engine); err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
			}
			check := func(generation, epoch uint64, at phase.Phase, open bool) {
				t.Helper()
				if got := storedIssue(t, pool, child); got.Tree != root || got.Generation != generation || got.Phase != at || got.Status != "todo" {
					t.Fatalf("child = %+v, want todo in %s at %s generation %d", got, root, at, generation)
				}
				var wantChange uint64
				if tc.merged && generation > 5 {
					wantChange = generation
				}
				if got := storedIssue(t, pool, child); got.NextChange != wantChange {
					t.Fatalf("child's next change = %d, want %d", got.NextChange, wantChange)
				}
				if got := storedIssue(t, pool, root); got.Generation != 4 || got.TreeRun() != 2 || got.Phase != phase.Done || got.Status != tc.rootStatus {
					t.Fatalf("child request changed the root: %+v", got)
				}
				seedRecord(t, pool, func(tx pgx.Tx) error {
					lifecycle, found, err := treelifecycle.Read(ctx, tx, "legion", root)
					if err != nil || !found || lifecycle.Epoch != epoch || lifecycle.OpenUnderWorkflow() != open {
						return fmt.Errorf("lifecycle = %+v, found %t, %v; want epoch %d, open %t", lifecycle, found, err, epoch, open)
					}
					return nil
				})
			}
			apply("child-request")
			if !tc.confirmed {
				check(5, 1, phase.Done, false)
				seedRecord(t, pool, func(tx pgx.Tx) error {
					requests, err := records.OpenDefects(ctx, tx, child)
					if err != nil || len(requests) != 1 || !keptRequest(requests[0]) {
						return fmt.Errorf("waiting child requests = %+v, %v; want one uncarried request", requests, err)
					}
					if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", root, 1); err != nil {
						return err
					}
					return intake.ResumeAfterCleanup(ctx, tx, root, engine)
				})
			}
			apply("child-request-replayed")
			if tc.rootStatus == "backlog" {
				check(5, 1, phase.Done, false)
			} else {
				check(6, 2, phase.Admitted, true)
			}
		})
	}
}
