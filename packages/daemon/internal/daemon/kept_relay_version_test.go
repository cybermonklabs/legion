package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A person's approval of a higher version answers the review of the lower version even if
// Dispatch assigned the approval an earlier sequence. If a kept request loses its version, the
// earlier sequence alone cannot supersede it.
func TestALaterVersionApprovalSupersedesKeptAndHistoricalChangesRequests(t *testing.T) {
	t.Parallel()
	reviewed := time.Date(2026, 11, 21, 9, 0, 0, 0, time.UTC)
	changes := intake.DispatchArtifact{Key: "LEGION-1", ArtifactID: "artifact-1",
		Kind: intake.DispatchArtifactChangesRequested, Version: 1, Reason: "name the rollback path",
		Actor: alice, Mark: record.EventMark{Seq: 12, At: reviewed}}
	laterApproval := intake.GateRegistered{Issue: "LEGION-1", ArtifactID: "artifact-1", Version: 2,
		DispatchVersion: 2, ApprovedVersion: 2,
		ApprovedMark: record.EventMark{Seq: 10, At: reviewed.Add(-time.Minute)}, ReviewedBy: alice}
	for _, tc := range []struct {
		name  string
		clear func(context.Context, pgx.Tx, *workflow.Engine, time.Time) error
	}{
		{name: "the tree's clear", clear: func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
			return engine.ClearTreeGeneration(ctx, tx, "LEGION-1", 1, at)
		}},
		{name: "the issue's clear", clear: func(ctx context.Context, tx pgx.Tx, engine *workflow.Engine, at time.Time) error {
			issue, err := record.NewStore().Issue(ctx, tx, "LEGION-1")
			if err != nil {
				return err
			}
			return engine.ClearGeneration(ctx, tx, *issue, at)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1",
					Step: record.DesignStepSpec, ArtifactID: "artifact-1", LatestVersion: 1})
			}); err != nil {
				t.Fatalf("register the spec gate at version 1: %v", err)
			}
			clock := reviewed.Add(time.Hour)
			now := func() time.Time { return clock }
			steps := config.DesignGateRootIssues.Steps()
			engine := workflow.New(records, workflow.Config{Project: "LEGION",
				Repositories: testRepositories, Steps: steps, Clock: now}, quietLogger(), workflowtest.Core)
			applyFacts(t, pool, engine, []intake.Fact{changes})

			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaim(t, sup, "LEGION-1", supervise.StateFailed)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			publisher := &holderPublisher{}
			publisher.setAbsent(architectTopic(t, "LEGION-1"))
			publisher.holds(legionController, "ses_controller")
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION",
				records: records, notices: publisher, supervisor: sup, project: "legion",
				gatedSteps: steps, now: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatalf("keep the changes request: %v", err)
			}
			assertNoControllerDecisionCopies(t, pool)
			kept := keptDecisions(t, pool, records, "LEGION-1")
			if len(kept) != 1 || kept[0].Decision != record.DecisionDesignChangesRequested ||
				kept[0].Artifact != "artifact-1" || kept[0].Version != 1 || kept[0].Seq != 12 {
				t.Fatalf("kept %+v, want the review of artifact-1 version 1 at sequence 12", kept)
			}
			historical := enqueueHistoricalChangesRequest(t, pool, records, changes, clock)

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{laterApproval})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			if got := keptDecisions(t, pool, records, "LEGION-1"); len(got) != 0 {
				t.Fatalf("after the clear kept %+v, want no request for version 1 after version 2 was approved", got)
			}
			assertRequestRowAfterClear(t, pool, historical.ID, false)
			assertNoControllerDecisionCopies(t, pool)

			publisher.setAbsent()
			drainDesignNotices(t, runner, &clock)
			assertNoControllerDelivery(t, publisher)
			assertArchitectApproval(t, publisher, "artifact-1", 2)
		})
	}
}
