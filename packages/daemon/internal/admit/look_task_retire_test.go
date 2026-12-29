package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestARootsTodoQueuesTheRetirementOfItsLooksTask(t *testing.T) {
	t.Parallel()
	opened := fixedNow.Add(-time.Hour).UTC().Truncate(time.Microsecond)
	for _, tc := range []struct {
		name       string
		number     int
		merged     bool
		nextChange uint64
	}{
		{name: "merged", number: 42, merged: true, nextChange: 2},
		{name: "never merged", number: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{
				Project:              testProject,
				Repositories:         testRepositories,
				Steps:                config.DesignGateRootIssues.Steps(),
				Linger:               time.Hour,
				ProductionCheckRole:  claim.RoleTester,
				ProductionCheckBound: 48 * time.Hour,
				Clock:                func() time.Time { return fixedNow },
			}, nil, workflowtest.Core)

			until := fixedNow.Add(time.Hour)
			root := record.Issue{
				Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Project: testProject, Title: "root", Tree: "LEGION-208", Phase: phase.Done, Generation: 1,
				Status: "done", Rank: "A", LingerUntil: &until, HandedOver: handed, LastDispatchSeq: 1,
			}
			putIssue(t, pool, root)
			inTx(t, pool, func(tx pgx.Tx) {
				if err := record.NewStore().PutProductionCheck(context.Background(), tx, record.ProductionCheck{
					Issue: root.Key, Project: testProject, Tree: root.Tree, Repo: "acme/widgets",
					Number: tc.number, MergeSHA: "merge-42", Role: claim.RoleTester,
					OpenedAt: opened, BoundAt: opened.Add(48 * time.Hour),
					Looks: 1, LookOpen: true, LookWakeAt: &opened,
					LastWakeKind: "merge", LastWakeDetail: "merge-42", LastWakeAt: &opened,
					LookID: "LOOKIDROOTREADMIT000000001", LookIDLook: 1, LookIDOpenedAt: opened,
					OpenedGeneration: 1,
				}); err != nil {
					t.Fatalf("seed production check: %v", err)
				}
				if !tc.merged {
					return
				}
				if _, err := record.NewStore().PutMergeSnapshot(context.Background(), tx, root.Key, record.Merge{Number: 42, Head: "head-42", SHA: "merge-42",
					Base: "main", Repo: "acme/widgets", MergedAt: opened.Add(-time.Hour)}); err != nil {
					t.Fatalf("record the merge of %s: %v", root.Key, err)
				}
			})
			if !tc.merged {
				confirmNeverMerged(t, pool, root.Key)
			}

			apply(t, pool, admission, "root-todo", intake.DispatchIssue{
				Key: root.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "todo", Title: root.Title, Rank: root.Rank, HandedOver: handed,
			}, engine)

			got := issue(t, pool, root.Key)
			if got.Generation != 2 || got.Phase != phase.Admitted || got.NextChange != tc.nextChange {
				t.Fatalf("root after its todo = gen %d phase %s change %d, want gen 2 at admitted with change %d", got.Generation, got.Phase, got.NextChange, tc.nextChange)
			}
			var check *record.ProductionCheck
			inTx(t, pool, func(tx pgx.Tx) {
				var err error
				if check, err = record.NewStore().NewestProductionCheck(context.Background(), tx, root.Key); err != nil {
					t.Fatalf("read the check of %s: %v", root.Key, err)
				}
			})
			if check == nil || check.Open() == tc.merged || (tc.merged && check.Outcome != record.CheckNotRun) {
				t.Fatalf("the check of %s after its todo = %+v, want it closed not_run for the next change and open for the re-admission", root.Key, check)
			}

			var retires []record.SuperviseRequest
			for _, req := range superviseRequests(t, pool, root.Key) {
				if req.Op == "retire_look" {
					retires = append(retires, req)
				}
			}
			if len(retires) != 1 {
				t.Fatalf("the root's todo queued %d retire_look row(s) (%+v), want 1 (Reported false)", len(retires), retires)
			}
			req := retires[0]
			if req.Role != claim.RoleTester || req.CheckLook != 1 || !req.CheckOpenedAt.Equal(opened) || req.Reported {
				t.Fatalf("the root's todo retire_look = %+v, want role=%s checkLook=1 checkOpenedAt=%s reported=false",
					req, claim.RoleTester, opened.UTC().Format(time.RFC3339Nano))
			}
		})
	}
}
