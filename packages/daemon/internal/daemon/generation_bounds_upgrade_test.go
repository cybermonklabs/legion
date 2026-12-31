package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/testdb"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

func TestTheGenerationBoundsUpgradeLetsTheSettleEndAStaleRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_generation_bounds_upgrade"))
	if err != nil {
		t.Fatalf("open the database of the release before: %v", err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	applyMigrationsByHand(t, st, slices.DeleteFunc(slices.Clone(all), func(migration migrations.Migration) bool {
		return migration.Version == generationBoundsMigration
	}))
	pool, records := st.Pool(), record.NewStore()
	const key = "LEGION-208"
	issue := recordtest.Seed(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Tree: key, Project: "LEGION", Title: key, Generation: 2, Status: "in_progress"}, phase.Retro)
	if issue.Generation != 2 {
		t.Fatalf("the seed of %s stands at generation %d, want 2: a run of generation 0 is over only below its issue's", key, issue.Generation)
	}
	before, err := migrations.WayBack(migrations.RetainedTaskHistory)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, before); err != nil {
		t.Fatal(err)
	}
	implementer := mustClaimToken(t, key, claim.RoleImplementer)
	if _, err := pool.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
		values ($1, 0, 'default', 'step', 2, 1, $2, $3, 'open', 0, 'legion/' || $1, 'implementer')`,
		key, string(implementer), time.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatalf("seed the open run of generation 0 the upgrade backfilled: %v", err)
	}

	if applied, err := st.Migrate(ctx); err != nil || applied != 2 {
		t.Fatalf("the boot on this release applied %d migrations, %v; want the generation bounds and retained task history", applied, err)
	}
	// The seed writes a run of the issue's own generation 2 at that step too: the backfilled run is the one below it.
	const stale = `select concat_ws(' ', generation, run) from retained_runs
		where issue = $1 and task = 'default' and kind = 'step' and place = 2 and generation < 2`
	var moved string
	if err := pool.QueryRow(ctx, stale, key).Scan(&moved); err != nil || moved != "1 open" {
		t.Fatalf("the backfilled run after the boot = %q (%v), want %q: the upgrade moves it to generation 1 and leaves it open", moved, err, "1 open")
	}

	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	result, err := intake.ApplyFact(ctx, pool, "api", "move-back", intake.BackwardMove{Issue: key, Requester: claim.RoleImplementer,
		To: phase.Implementing, Reason: "the retro found a missing case"}, engine)
	if err != nil {
		t.Fatalf("the fact whose settle ends the run that is over: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("the move back of %s = %+v, want it taken", key, result.Refusal)
	}
	if err := pool.QueryRow(ctx, stale, key).Scan(&moved); err != nil || moved != "1 ended" {
		t.Fatalf("the backfilled run after the settle = %q (%v), want %q: the settle ends each run that is over", moved, err, "1 ended")
	}
}
