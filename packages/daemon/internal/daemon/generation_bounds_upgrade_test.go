package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A database this release upgrades holds an open run of generation 0, as 20261207052831's upgrade
// backfills one for a kept run whose record named no generation and whose issue the record no
// longer held. The boot applies 20261215102522, which moves that run to generation 1 and leaves it
// open, since its issue stands above that generation, and the first fact of the issue settles it:
// the daemon's settle ends each run that is over, a run of another generation than its issue's
// among them (workflow's runOver), and the ended run is written with no refusal.
//
// The fault it catches is a generation bound added over the row as the release before wrote it: a
// check of `generation >= 1` added NOT VALID leaves the run at generation 0, under which this test
// fails at its read after the boot, which wants the run at generation 1. Were that read not there,
// PostgreSQL would refuse the settle's write of the run, and the fact would be refused, retried and
// refused again while the issue stood still.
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
	implementer := mustClaimToken(t, key, claim.RoleImplementer)
	if _, err := pool.Exec(ctx, `insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, branch, role)
		values ($1, 0, 'default', 'step', 2, 1, $2, $3, 'open', 0, 'legion/' || $1, 'implementer')`,
		key, string(implementer), time.Now().UTC().Add(-2*time.Hour)); err != nil {
		t.Fatalf("seed the open run of generation 0 the upgrade backfilled: %v", err)
	}

	if applied, err := st.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the boot on this release applied %d migrations, %v; want the generation bounds", applied, err)
	}
	const stale = `select concat_ws(' ', generation, run) from step_starts where issue = $1 and task = 'default' and kind = 'step' and place = 2`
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
