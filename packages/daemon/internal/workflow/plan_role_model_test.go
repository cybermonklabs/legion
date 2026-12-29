package workflow

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func listingModels(models ...string) *Engine {
	engine := returnEngine()
	engine.cfg.Deployment.Models = models
	engine.cfg.Deployment.ModelsShown = (config.Config{Models: models}).ModelsShown()
	return engine
}

func planProbedOnModel(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, model string, steps ...string) {
	t.Helper()
	given := ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget, and probe it.", steps...))
	given.Plan.Roles = []plan.PlanRole{{Name: "prober", Type: plan.TypeTesting, Model: model, Prompt: "# Prober\n\nProbe the change."}}
	mustTake(t, "the plan that defines prober on "+model, applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1), given))
}

func proberAtStep2(t *testing.T, pool *pgxpool.Pool, model string) record.Issue {
	t.Helper()
	before := listingModels("m-a", "m-b")
	root := stepRoot(t, pool, phase.Admitted)
	planProbedOnModel(t, pool, before, root, model, "implementer", "prober")
	move(t, pool, before, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
	if result := complete(t, pool, before, "impl-1", pass); result.Refusal != nil {
		t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
	}
	if task := taskOf(t, pool, before, root.Key); task.State != record.TaskRunning || task.Place != (record.TaskPlace{Kind: record.PlaceStep, Position: 2}) {
		t.Fatalf("task a after the implementer's pass = %s at %+v (%q), want running at the prober's step", task.State, task.Place, task.StoppedReason)
	}
	return root
}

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
	booted := returnEngine()
	booted.cfg.Deployment = cfg.Deployment()
	applyRefusingNothing(t, pool, booted, intake.DaemonBooted{Boot: 1})
	if task := taskOf(t, pool, booted, root.Key); task.State != record.TaskRunning {
		t.Fatalf("task a after the boot on models: [m-a, m-b] = %s (%q), want running: the settings list m-a", task.State, task.StoppedReason)
	}
}

func TestABootStopsATaskWhosePlanRolesModelTheDeploymentNoLongerLists(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-b")
	after := listingModels("m-a")
	applyRefusingNothing(t, pool, after, intake.DaemonBooted{Boot: 1})

	const why = "step 2 names the role prober, whose model m-b the deployment no longer lists; it lists m-a"
	if task := taskOf(t, pool, after, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a after the boot = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
	if stops := superviseRequests(t, pool, "step_stop"); stops[root.Key+"/prober"] != 1 {
		t.Fatalf("step_stop rows %v, want one for the running prober", stops)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != "prober" || stopped[0].Reason != "task a of "+root.Key+" was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the prober's, with the reason", stopped)
	}

	kept := migratedPool(t)
	listed := proberAtStep2(t, kept, "m-b")
	applyRefusingNothing(t, kept, listingModels("m-b"), intake.DaemonBooted{Boot: 1})
	if task := taskOf(t, kept, after, listed.Key); task.State != record.TaskRunning {
		t.Fatalf("task a under settings that list m-b = %s (%q) after the boot, want running", task.State, task.StoppedReason)
	}
	if stops := superviseRequests(t, kept, "step_stop"); len(stops) != 0 {
		t.Fatalf("step_stop rows under settings that list m-b = %v, want none", stops)
	}
}

func TestTheMoveIntoAStepWhosePlanRolesModelIsUnlistedStopsTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Admitted)
	planProbedOnModel(t, pool, listingModels("m-a", "m-b"), root, "m-b", "prober", "implementer", "tester")
	after := listingModels("m-a")

	move(t, pool, after, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	if starts := roleStartsOf(t, pool, root.Key, "prober"); len(starts) != 0 {
		t.Fatalf("the gate's opening started the prober %+v, want none: the deployment no longer lists its model", starts)
	}
	const why = "step 1 names the role prober, whose model m-b the deployment no longer lists; it lists m-a"
	if task := taskOf(t, pool, after, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != "prober" || stopped[0].Reason != "task a of "+root.Key+" was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the prober's, with the reason", stopped)
	}
}

func TestATaskStopWithholdsTokenShapedConfiguredModels(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-b")
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	after := listingModels("m-a", pasted)
	applyRefusingNothing(t, pool, after, intake.DaemonBooted{Boot: 1})
	const why = "step 2 names the role prober, whose model m-b the deployment no longer lists; it lists m-a, models entry 2"
	task := taskOf(t, pool, after, root.Key)
	if task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("the stopped task = %+v, want reason %q", task, why)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	if len(stopped) != 1 || stopped[0].Reason != "task a of "+root.Key+" was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want the redacted reason", stopped)
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(task.StoppedReason+stopped[0].Reason, pasted[i:i+8]) {
			t.Fatal("the task stop printed part of the fake token-shaped configured model")
		}
	}
}
