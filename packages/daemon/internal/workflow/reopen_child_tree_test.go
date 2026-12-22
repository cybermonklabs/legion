package workflow

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

func TestAChildRequestReopensItsClosedTreeOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, rootStatus, verifyStatus string
		confirmed, merged              bool
	}{
		{"merged request after cleanup confirms", "in_progress", "", true, true},
		{"merged request while cleanup is reserved", "in_progress", "", false, true},
		{"never-merged rerun while cleanup is reserved", "in_progress", "", false, false},
		{"merged request while the root is parked", "backlog", "", false, true},
		{"verifying child showing testing after its request", "in_progress", "testing", false, true},
		{"verifying child parked after its request", "in_progress", "backlog", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, child = "LEGION-208", "LEGION-209"
			ctx := t.Context()
			pool := migratedPool(t)
			facts := testpg.ForProject(pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			records := record.NewStore()
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Status: tc.rootStatus, HandedOver: true, Generation: 4, TreeGeneration: 2, LastDispatchSeq: 8}, phase.Done)
			childPhase, childStatus := phase.Done, "done"
			if tc.verifyStatus != "" {
				childPhase, childStatus = phase.Verifying, "testing"
			}
			seedAt(t, pool, record.Issue{Key: child, Tree: root, Parent: new(root), Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Status: childStatus, Generation: 5, LastDispatchSeq: 8}, childPhase)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := testpg.Held(t, ctx)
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
				if _, err := intake.ApplyFact(ctx, facts, "dispatch", id, fact, engine); err != nil {
					t.Fatalf("apply %s: %v", id, err)
				}
			}
			check := func(generation, epoch uint64, at phase.Phase, status string, open bool) {
				t.Helper()
				if got := storedIssue(t, pool, child); got.Tree != root || got.Generation != generation || got.Phase != at || got.Status != status {
					t.Fatalf("child = %s in %s at %s generation %d, want %s in %s at %s generation %d",
						got.Status, got.Tree, got.Phase, got.Generation, status, root, at, generation)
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
				check(5, 1, childPhase, "todo", false)
				if err := store.TransactScoped(ctx, facts, "confirm cleanup and resume", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
					requests, err := records.OpenDefects(ctx, tx, child)
					if err != nil || len(requests) != 1 || !keptRequest(requests[0]) {
						return fmt.Errorf("waiting child requests = %+v, %v; want one uncarried request", requests, err)
					}
					if tc.verifyStatus != "" {
						// A verification result can republish testing without canceling the request.
						current, err := records.Issue(ctx, tx, child)
						if err != nil || current == nil {
							return fmt.Errorf("read verifying child before cleanup: found %t, %v", current != nil, err)
						}
						current.Status = tc.verifyStatus
						if err := engine.WriteIssue(ctx, tx, *current); err != nil {
							return err
						}
					}
					if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", root, 1); err != nil {
						return err
					}
					return intake.ResumeAfterCleanup(ctx, tx, root, engine)
				}); err != nil {
					t.Fatalf("confirm cleanup and resume: %v", err)
				}
			}
			if tc.verifyStatus == "backlog" {
				check(5, 1, phase.Verifying, "backlog", false)
				return
			}
			check(6, 2, phase.Admitted, "todo", true)
			apply("child-request-replayed")
			check(6, 2, phase.Admitted, "todo", true)
		})
	}
}

func TestTheLastMemberClosesAReopenedTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status string
		at           phase.Phase
		epoch        uint64
	}{
		{"closed", "in_progress", phase.Done, 2},
		{"parked", "backlog", phase.Done, 2},
		{"paused verification", "backlog", phase.Verifying, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root, first, last = "LEGION-208", "LEGION-209", "LEGION-210"
			ctx := t.Context()
			pool := migratedPool(t)
			facts := testpg.ForProject(pool)
			engine := testEngine(config.DesignGateRootIssues, nil)
			records := record.NewStore()
			seedAt(t, pool, record.Issue{Key: root, Tree: root, Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
				DefaultBranch: "main", Status: tc.status, HandedOver: true, Generation: 4}, tc.at)
			for _, key := range []string{first, last} {
				seedAt(t, pool, record.Issue{Key: key, Tree: root, Parent: new(root), Project: "LEGION", Repo: "acme/widgets", GitHubRepo: "acme/widgets",
					DefaultBranch: "main", Status: "done", Generation: 5, LastDispatchSeq: 8}, phase.Done)
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx := testpg.Held(t, ctx)
				if _, err := records.OpenTreeLifecycle(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
					return err
				}
				if tc.at == phase.Done {
					if _, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", root, treelifecycle.AuthorityWorkflow); err != nil {
						return err
					}
					if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", root, 1); err != nil {
						return err
					}
				}
				for _, key := range []string{first, last} {
					if err := records.ConfirmNeverMerged(ctx, tx, key); err != nil {
						return err
					}
				}
				return nil
			})
			move := func(key, to string, seq int64) {
				t.Helper()
				fact := intake.DispatchIssue{Key: key, Parent: root, Status: to, Seq: seq, Type: "issue.updated",
					ResolvedRepo: "acme/widgets", PersonActor: "person", StatusChanged: true}
				if _, err := intake.ApplyFact(ctx, facts, "dispatch", key+"-"+to, fact, engine); err != nil {
					t.Fatalf("move %s to %s: %v", key, to, err)
				}
			}
			check := func(epoch uint64, closes bool) {
				t.Helper()
				got := storedIssue(t, pool, root)
				if got.TreeReopenedEpoch != epoch || got.Phase != tc.at || got.Status != tc.status || got.Generation != 4 || got.TreeRun() != 4 {
					t.Fatalf("root after the member's move = %+v, want its original status and generation, reopen mark %d", got, epoch)
				}
				var queued, started bool
				if err := pool.QueryRow(ctx, `select
					exists (select 1 from outbox where issue = $1 and payload->>'op' = 'tree_close' and payload->>'linger' = '4'),
					exists (select 1 from outbox where issue = $1 and payload->>'op' = 'start')`, root).Scan(&queued, &started); err != nil {
					t.Fatal(err)
				}
				if queued != closes || started {
					t.Fatalf("root's work queued a tree close: %t, queued a start: %t; want close %t and no start", queued, started, closes)
				}
			}
			move(first, "todo", 9)
			move(last, "todo", 9)
			check(tc.epoch, false)
			move(first, "done", 10)
			check(tc.epoch, false)
			move(last, "done", 10)
			check(0, true)
		})
	}
}
