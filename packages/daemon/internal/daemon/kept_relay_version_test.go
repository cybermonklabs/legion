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

// A person's changes request on a tree nobody in it hears is kept for the root's next start or
// catch-up and relayed to the controller (record.RelayParkedDecision), and the two must get one
// answer to whether the request is still the person's word (dispatch://INFRA-3136/spec R2: one
// rule, asked by every sender). The request is on version 1 of the spec, at Dispatch's mark 12.
// The gate then learns, by a registration, that the person approved version 2 at Dispatch's mark
// 10: an approval of a later version than the one the request reviewed, which the one rule reads
// as the person's word in the request's place (classify.ReviewSuperseded: approved > version),
// though Dispatch marked it before the request. Clearing the tree or the issue must forget
// the retained decision, which names its own reviewed version, not the gate's latest one.
// The issue keeps the historical message; the controller never gets a relay.
func TestAKeptChangesRequestIsSupersededByALaterVersionMarkedBeforeIt(t *testing.T) {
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
			outputs := captureNoticeOutputs(t, runner)
			runNoticeRuntime(t, runner)
			requireDesignFallbacks(t, outputs, []record.NoticeKind{"design-changes-requested"})
			keptRequest := func() bool {
				for _, d := range keptDecisions(t, pool, records, "LEGION-1") {
					if d.Decision == record.DecisionDesignChangesRequested {
						return true
					}
				}
				return false
			}
			if !keptRequest() {
				t.Fatal("the issue accepted the changes request but the tree no longer has it available for its architect")
			}

			clock = clock.Add(time.Minute)
			applyFacts(t, pool, engine, []intake.Fact{laterApproval})
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				return tc.clear(ctx, tx, engine, clock)
			}); err != nil {
				t.Fatalf("clear the generation: %v", err)
			}
			if keptRequest() {
				t.Fatalf("after %s the older request is still kept; the approval of version 2 superseded it", tc.name)
			}
			requireDesignFallbacks(t, outputs, []record.NoticeKind{"design-changes-requested"})
			if attempts, deliveries := publisher.snapshot(); attempts != 0 || len(deliveries) != 0 {
				t.Fatalf("the decision had %d attempts and %d Envoy publications; want only its issue post and alert", attempts, len(deliveries))
			}
		})
	}
}
