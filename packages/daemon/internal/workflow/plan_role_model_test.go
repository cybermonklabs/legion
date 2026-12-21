package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// listingModels is returnEngine under a deployment that lists models, and defines no prober: the
// settings the daemon runs with, which a restart can change.
func listingModels(models ...string) *Engine {
	engine := returnEngine()
	engine.cfg.Deployment.Models = models
	engine.cfg.Deployment.ModelsShown = (config.Config{Models: models}).ModelsShown()
	return engine
}

// planProbedOnModel is the owner's plan of root, taken by engine: task a of steps, whose role
// prober the plan defines on model.
func planProbedOnModel(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, model string, steps ...string) {
	t.Helper()
	given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget, and probe it.", steps...))
	given.Plan.Roles = []plan.PlanRole{{Name: "prober", Type: plan.TypeTesting, Model: model, Prompt: "# Prober\n\nProbe the change."}}
	mustTake(t, "the plan that defines prober on "+model, applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
}

// proberAtStep2 is an issue whose plan, taken while the deployment listed m-a and m-b, defines
// prober on model, at step 2 of `implementer prober`, the implementer's step passed and the
// prober's running.
func proberAtStep2(t *testing.T, pool *pgxpool.Pool, model string) record.Issue {
	t.Helper()
	before := listingModels("m-a", "m-b")
	root := stepRoot(t, pool, phase.Admitted)
	planProbedOnModel(t, pool, before, root, model, "implementer", "prober")
	move(t, pool, before, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
	if result := applyFacts(t, pool, before)("impl-1", pass); result.Refusal != nil {
		t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
	}
	if task := taskOf(t, pool, before, root.Key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
		t.Fatalf("task a after the implementer's pass = %s at %+v, want running at the prober's step", task.State, task.Place)
	}
	return root
}

// modelsFile is a legion.yaml whose `models` is models as written: `[m-a m-b]` misses a comma and
// is one entry, which holds white space, where `[m-a, m-b]` was meant.
func modelsFile(models string) string {
	return `project: DEMO
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  DEMO: {}
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key: implement-test-key
  review:
    app_id: "2"
    private_key: review-test-key
nats_urls: [nats://127.0.0.1:4222]
models: ` + models + `
`
}

// A typo in `models` refuses the whole file at load, naming the entry, so no daemon boots on it
// and the store keeps every task as it stood. A loader that took the file, leaving the entry out,
// would list no model, and each step of a plan role on m-a or m-b would fail to start. The release
// before refuses the key `models` itself, so no file an earlier release took holds one, and no
// warning release is owed. The control is the file with its comma: it loads, and the daemon booted
// on it leaves the running prober's task running.
func TestATypoInModelsRefusesTheLoadAndStopsNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-a")
	load := func(models string) (config.Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "legion.yaml")
		if err := os.WriteFile(path, []byte(modelsFile(models)), 0o600); err != nil {
			t.Fatal(err)
		}
		return config.Load(path, func(string) string { return "" })
	}

	const refusal = `models[0] is "m-a m-b", which holds white space: a model's name is one word`
	if cfg, err := load("[m-a m-b]"); err == nil || !strings.Contains(err.Error(), refusal) {
		t.Fatalf("Load of models: [m-a m-b] = %v (listed %v, warnings %q), want a refusal naming %q", err, cfg.ListedModels(), cfg.Warnings, refusal)
	}

	cfg, err := load("[m-a, m-b]")
	if err != nil {
		t.Fatalf("Load of models: [m-a, m-b] = %v, want it taken", err)
	}
	// The daemon boots on the settings it loaded.
	booted := returnEngine()
	booted.cfg.Deployment = cfg.Deployment()
	applyRefusingNothing(t, pool, booted, intake.DaemonBooted{Boot: 1})
	if task := taskOf(t, pool, booted, root.Key); task.State != record.TaskRunning {
		t.Fatalf("task a after the boot on models: [m-a, m-b] = %s, want running: the settings list m-a", task.State)
	}
}

// A daemon that restarts with settings whose `models` no longer lists the model of a role the
// plan in force defines, while a step of that role is still to run, stops nothing at its boot
// (design row 3): the prober running at step 2 on m-b keeps its task running, and no row that
// ends, closes or retires a worker is queued. Its next start fails for the model at its launch
// (daemon's TestALaunchOfAPlanRoleOnAModelTheDeploymentNoLongerListsIsRefusedAsUnavailable).
func TestABootUnderSettingsThatNoLongerListAPlanRolesModelStopsNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-b")
	after := listingModels("m-a")
	applyRefusingNothing(t, pool, after, intake.DaemonBooted{Boot: 1})

	if task := taskOf(t, pool, after, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
		t.Fatalf("task a after the boot = %s at %+v, want running at step 2", task.State, task.Place)
	}
	assertNoWorkerEndQueued(t, pool, root.Key, "the boot")
}

// The move into a step of a role the plan in force defines on a model the deployment no longer
// lists starts that role, as every move starts its step (design row 3): the model is checked at
// the launch (daemon's TestALaunchOfAPlanRoleOnAModelTheDeploymentNoLongerListsIsRefusedAsUnavailable),
// whose refusal holds no task and tells the controller
// (TestALostModelsNoticeWithholdsTokenShapedConfiguredModels). The plan, taken while the settings
// listed m-a and m-b, defines prober on m-b; under settings that list m-a alone, the implementer's
// pass moves task a to step 2 and queues the prober's start there.
func TestTheMoveIntoAStepWhosePlanRolesModelIsUnlistedStartsIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	before := listingModels("m-a", "m-b")
	root := stepRoot(t, pool, phase.Admitted)
	planProbedOnModel(t, pool, before, root, "m-b", "implementer", "prober")
	move(t, pool, before, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	after := listingModels("m-a")
	pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
	if result := applyFacts(t, pool, after)("impl-1", pass); result.Refusal != nil {
		t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
	}

	if task := taskOf(t, pool, after, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
		t.Fatalf("task a after the implementer's pass = %s at %+v, want running at step 2, the prober's", task.State, task.Place)
	}
	if starts := roleStartsOf(t, pool, root.Key, "prober"); len(starts) != 1 {
		t.Fatalf("the prober's starts = %+v, want one: its model is checked at its launch, not at the move", starts)
	}
	assertNoWorkerEndQueued(t, pool, root.Key, "the move")
}

// An unavailable-role notice uses the failure reported by the launch. It reads no configured
// model names into that notice, including token-shaped names.
func TestALostModelsNoticeWithholdsTokenShapedConfiguredModels(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-b")
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	after := listingModels("m-a", pasted)
	const refusal = "the deployment no longer lists model m-b for role prober"
	applyRefusingNothing(t, pool, after, intake.ClaimFailed{Issue: root.Key, Role: "prober",
		Cause: supervise.CauseRoleUnavailable, Reason: refusal})
	reasons := outboxStrings(t, pool, `select payload->>'reason' from outbox where kind = 'controller_notice' and issue = $1`, root.Key)
	if len(reasons) != 1 || !strings.Contains(reasons[0], refusal) {
		t.Fatalf("the controller reasons = %v, want one failed-start notice", reasons)
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(strings.Join(reasons, " "), pasted[i:i+8]) {
			t.Fatal("the controller's notice printed part of the fake token-shaped configured model")
		}
	}
}
