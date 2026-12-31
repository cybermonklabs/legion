package daemon

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// The gate a draft leaves is published to Dispatch, which the merge bot reads, from the rows a
// restarted daemon finds: a draft recorded before the restart closes no queued pull request.
func TestARestartPublishesTheGateOfADraftOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	boot := &workflowRuntime{pool: pool, records: records, dispatchProject: gatePublishProject, gatedSteps: gatePublishSteps, log: quietLogger()}
	const specDraft, bothDrafts, withdrawn = "LEGION-311", "LEGION-312", "LEGION-313"
	criteria := record.DesignGateDocument{Step: record.DesignStepCriteria, ArtifactID: "artifact-criteria", Holds: new(true)}
	spec := record.DesignGateDocument{Step: record.DesignStepSpec, ArtifactID: "artifact-spec", Holds: new(true)}
	version := func(v int) *int { return &v }
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, seed := range []struct {
			key                string
			criteriaAt, specAt int
			criteriaOK, specOK *int
		}{
			{key: specDraft, criteriaAt: 1, criteriaOK: version(1), specAt: 2, specOK: version(1)},
			{key: bothDrafts, criteriaAt: 2, criteriaOK: version(1), specAt: 2, specOK: version(1)},
			{key: withdrawn, criteriaAt: 1, criteriaOK: version(1), specAt: 2},
		} {
			if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: seed.key, Repo: "acme/widgets", DefaultBranch: "main",
				GitHubRepo: "acme/widgets", Project: gatePublishProject, Title: seed.key, Tree: seed.key,
				Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
				Rank: seed.key, HandedOver: true, LastDispatchSeq: 1}, phase.Implementing); err != nil {
				return err
			}
			for _, gate := range []record.DesignGate{
				{Issue: seed.key, Step: criteria.Step, ArtifactID: criteria.ArtifactID, LatestVersion: seed.criteriaAt, ApprovedVersion: seed.criteriaOK, EverOpened: true},
				{Issue: seed.key, Step: spec.Step, ArtifactID: spec.ArtifactID, LatestVersion: seed.specAt, ApprovedVersion: seed.specOK, EverOpened: true},
			} {
				if err := records.PutGate(ctx, tx, gate); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed the gates the drafts left: %v", err)
	}

	if err := boot.queueRecordedGatesPublish(ctx); err != nil {
		t.Fatalf("the restarted daemon's publication pass: %v", err)
	}
	client := &gatePublishDispatch{}
	runner := &outbox{pool: pool, records: records, dispatch: client, dispatchProject: gatePublishProject,
		now: func() time.Time { return time.Now().UTC() }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().UTC() }}
	if drained, _ := runner.drain(ctx, "", []record.OutboxKind{record.OutboxKindDesignGatesPublish}); !drained {
		t.Fatal("the design-gates lane did not drain")
	}
	want := []gatePublished{
		{Issue: specDraft, Gates: wire(criteria, spec), Open: new(true)},
		{Issue: bothDrafts, Gates: wire(criteria, spec), Open: new(true)},
		{Issue: withdrawn, Gates: wire(criteria, spec), Open: new(false)},
	}
	if got := client.taken(); !reflect.DeepEqual(got, want) {
		t.Fatalf("the restarted daemon published %+v, want %+v: a draft over a standing approval stays open, a withdrawn approval stays closed", got, want)
	}
}
