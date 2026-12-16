package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The daemon gives the workflow core's runner the source time it holds of each event it applies,
// which the runner stores beside its runner time (core_events.source_at): the boot's restart the
// moment the boot started (recordBoot's bootStarted), and an owed task's delivery the moment the
// outbox saw it delivered (owedTaskDelivered's at).
func TestTheDaemonGivesTheWorkflowCoreEachEventsSourceTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const issue = "LEGION-208"
	putOutboxIssue(t, pool, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: issue, Title: "own", Phase: phase.Planning, Generation: 1, Status: "in_progress"})
	if _, err := pool.Exec(ctx, `insert into core_subjects (core, subject, now, minted) values ($1, $2, 0, 0)`, workflowcore.Name, issue); err != nil {
		t.Fatalf("keep a workflow core state of %s: %v", issue, err)
	}
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger())
	w := coreRuntime(t, pool, engine)

	started := time.UnixMilli(1811840400123).UTC()
	w.bootStarted = started
	const boot = 42
	if err := w.booted(ctx, boot); err != nil {
		t.Fatalf("boot: %v", err)
	}
	_, restart := w.bootFact(boot)
	if got, want := coreSourceTime(t, pool, issue, restart), core.Time(started.UnixMilli()); got != want {
		t.Fatalf("the restart of %s under %s stored the source time %d; want the boot's start %d", issue, restart, got, want)
	}

	delivered := time.UnixMilli(1811840460456).UTC()
	const owed = core.EffectID(9)
	if err := w.owedTaskDelivered(ctx, issue, owed, delivered); err != nil {
		t.Fatalf("tell the core of the delivery of %d: %v", owed, err)
	}
	if got, want := coreSourceTime(t, pool, issue, workflowcore.DeliveredKey(owed)), core.Time(delivered.UnixMilli()); got != want {
		t.Fatalf("the delivery of %d to %s stored the source time %d; want the moment the outbox saw it delivered %d", owed, issue, got, want)
	}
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
