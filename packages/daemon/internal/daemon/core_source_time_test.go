package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The daemon gives the workflow core's runner the source time it holds of the event it applies,
// which the runner stores beside its runner time (core_events.source_at): an owed task's delivery
// the moment the outbox saw it delivered (owedTaskDelivered's at).
func TestTheDaemonGivesTheWorkflowCoreEachEventsSourceTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "own", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := coreRuntime(t, pool, engine)

	delivered := time.UnixMilli(1811840460456).UTC()
	const owed = core.EffectID(9)
	if err := w.owedTaskDelivered(ctx, issue, owed, delivered); err != nil {
		t.Fatalf("tell the core of the delivery of %d: %v", owed, err)
	}
	if got, want := coreSourceTime(t, pool, issue, workflowcore.DeliveredKey(owed)), core.Time(delivered.UnixMilli()); got != want {
		t.Fatalf("the delivery of %d to %s stored the source time %d; want the moment the outbox saw it delivered %d", owed, issue, got, want)
	}
}

func TestOwedDeliveryReplaysADeferredCoreRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue,
		Title: "own", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	probe := &owedDeliveryRead{Store: records}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: pool, records: probe}
	w.workflowCore(nil, engine)

	delivered := time.UnixMilli(1811840460456).UTC()
	const owed = core.EffectID(9)
	if err := w.owedTaskDelivered(ctx, issue, owed, delivered); err != nil {
		t.Fatalf("delivering an owed task with a deferred read: %v", err)
	}
	if probe.reads != 1 {
		t.Fatalf("delivery performed %d external reads, want 1", probe.reads)
	}
	if at := coreSourceTime(t, pool, issue, workflowcore.DeliveredKey(owed)); at != core.Time(delivered.UnixMilli()) {
		t.Fatalf("delivery source time = %d, want %d", at, delivered.UnixMilli())
	}
}

// The current delivered event only closes an obligation. Request one deferred
// read from its real state loader to exercise the boundary, then use the store.
type owedDeliveryRead struct {
	record.Store
	reads int
}

func (p *owedDeliveryRead) Issue(ctx context.Context, tx pgx.Tx, issue string) (*record.Issue, error) {
	site := intake.AttesterReadSite{Issue: issue, Task: "c", Generation: 1, Place: 1}
	if _, err := intake.CompareBeforeFact(ctx, site, "acme/widgets", "main", "head", "session", "implementer", func(context.Context) (bool, error) {
		p.reads++
		return false, nil
	}); err != nil {
		return nil, err
	}
	return p.Store.Issue(ctx, tx, issue)
}

// coreSourceTime is the source time the workflow core's runner stored with key on issue
// (core_events.source_at).
func coreSourceTime(t *testing.T, pool *store.Pool, issue, key string) core.Time {
	t.Helper()
	var at core.Time
	if err := pool.QueryRow(context.Background(), `select source_at from core_events where core = $1 and subject = $2 and key = $3`,
		workflowcore.Name, issue, key).Scan(&at); err != nil {
		t.Fatalf("read the source time the workflow core stored with %s on %s: %v", key, issue, err)
	}
	return at
}
