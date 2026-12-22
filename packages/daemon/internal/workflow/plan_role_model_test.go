package workflow

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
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
	if result := complete(t, pool, before, "impl-1", pass); result.Refusal != nil {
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
// would list no model, and the start of each step of a plan role on m-a or m-b would be refused.
// The release before refuses the key `models` itself, so no file an earlier release took holds one,
// and no warning release is owed. The control is the file with its comma: it loads, and the daemon
// booted on it leaves the running prober's task running.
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
// (design row 3): the prober running at step 2 on m-b keeps its task running, no row that ends,
// closes or retires a worker is queued, no start of the prober is queued, no start error is
// recorded and the controller is told nothing, since no start of the prober is due. Its next start
// is refused at the workflow core's door (refuseLostStart,
// TestTheGatesOpeningIntoAStepWhosePlanRolesModelIsUnlistedRefusesItsStart).
func TestABootUnderSettingsThatNoLongerListAPlanRolesModelStopsNoTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := proberAtStep2(t, pool, "m-b")
	starts := len(roleStartsOf(t, pool, root.Key, "prober"))
	after := listingModels("m-a")
	applyRefusingNothing(t, pool, after, intake.DaemonBooted{Boot: 1})

	if task := taskOf(t, pool, after, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
		t.Fatalf("task a after the boot = %s at %+v, want running at step 2", task.State, task.Place)
	}
	assertNoWorkerEndQueued(t, pool, root.Key, "the boot")
	if got := roleStartsOf(t, pool, root.Key, "prober"); len(got) != starts {
		t.Fatalf("the boot queued %d starts of the running prober, want none", len(got)-starts)
	}
	if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
		t.Fatalf("the boot recorded the start errors %q, want none: no start of the prober is due", errors)
	}
	if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 0 {
		t.Fatalf("the boot told the controller %+v, want nothing: no start of the prober is due", notices)
	}
}

// The boot's relaunch of a claim whose step's plan role names a model the deployment no longer
// lists hands that step's start to the workflow core first (HandLostLaunch, which the daemon's
// skipLostLaunches asks before it launches), and launches nothing where it answers true. The start
// is refused once whichever comes first, that ask or the boot's own start of the queued owner the
// relaunch takes up (startQueuedOwners under Config.BootRelaunches): the prober running at step 2
// on m-b, its claim queued for the boot's relaunch, restarts under settings that list m-a alone.
// In either order no prober start is queued, task a runs at step 2, nothing is held, the refusal
// is recorded once and the controller is told once. The control is the same relaunch under
// settings that still list m-b, which hands nothing.
//
// The fault it catches is a relaunch that reads no deployment (HandLostLaunch answering false,
// agents-b-red-tip-lost-launch-workflow.patch), under which the claim is relaunched on a model the
// deployment no longer lists.
func TestABootRelaunchOfALostModelIsRefusedOnceWhicheverComesFirst(t *testing.T) {
	t.Parallel()
	const refused = "step 2 names the role prober, whose model m-b the deployment no longer lists; it lists m-a; no agent starts for it " +
		"until the deployment's `models` setting lists the model again, or the owner gives the step another role"
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name          string
		listed        []string
		relaunchFirst bool
	}{
		{name: "the relaunch first", listed: []string{"m-a"}, relaunchFirst: true},
		{name: "the boot first", listed: []string{"m-a"}},
		{name: "control: the model still listed", listed: []string{"m-a", "m-b"}, relaunchFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			root := proberAtStep2(t, pool, "m-b")
			seedTreeLifecycle(t, pool, root.Key)
			seedRuleSuspendedOwner(t, pool, project, root.Key, "prober")
			owner, err := claim.NewToken(project, root.Key, "prober")
			if err != nil {
				t.Fatal(err)
			}
			starts := len(roleStartsOf(t, pool, root.Key, "prober"))
			after := listingModels(tc.listed...)
			after.cfg.BootRelaunches = func(token claim.Token) bool { return token == owner }
			lost := !slices.Contains(tc.listed, "m-b")
			relaunch := func() {
				t.Helper()
				var handed bool
				factTx(t, pool, after, func(ctx context.Context, tx pgx.Tx) error {
					var err error
					handed, err = after.HandLostLaunch(ctx, tx, root.Key, "prober", owner)
					return err
				})
				if handed != lost {
					t.Fatalf("the relaunch of %s's prober read its step as lost = %t, want %t", root.Key, handed, lost)
				}
			}
			boot := func() {
				t.Helper()
				applyRefusingNothing(t, pool, after, intake.DaemonBooted{Boot: 1})
			}
			if tc.relaunchFirst {
				relaunch()
				boot()
			} else {
				boot()
				relaunch()
			}

			if !lost {
				if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
					t.Fatalf("the relaunch of a listed model recorded the start errors %q, want none", errors)
				}
				return
			}
			if got := roleStartsOf(t, pool, root.Key, "prober"); len(got) != starts {
				t.Fatalf("the relaunch and the boot queued the prober starts %+v, want none: the deployment no longer lists m-b", got[starts:])
			}
			if task := taskOf(t, pool, after, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
				t.Fatalf("task a = %s at %+v, want it running at step 2", task.State, task.Place)
			}
			if issue := issueOf(t, pool, after, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
				t.Fatalf("%s stands in %s with hold %+v, want it not held: a lost model holds nothing", root.Key, issue.Phase, issue.Hold)
			}
			if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{refused}) {
				t.Fatalf("the start errors of %s = %q, want the one refusal %q", root.Key, errors, refused)
			}
			if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 1 || notices[0].Reason != refused {
				t.Fatalf("the controller notices of %s = %+v, want exactly one, of the refusal", root.Key, notices)
			}
		})
	}
}

// The gate's opening into a first step of a role the plan in force defines on a model the
// deployment no longer lists moves the task there, as every first step moves (design row 3), and
// launches no agent of it: the start the engine hands the workflow core (handOff) is refused at the
// core's door (StartHandedStep, refuseLostStart), so task a stands running at step 1 with its start
// owed, nothing is held, the refusal is recorded against the step's owed start naming the model and
// the deployment's `models`, and the controller is told once. The plan, taken while the settings
// listed m-a and m-b, is `prober implementer tester` with prober on m-b: the tester attests the
// implementation, since the workflow refuses a first plan whose implementation no step attests
// (plan.Unattested).
//
// Its control: under settings that still list m-b the same opening starts the prober once and
// records and tells no refusal.
func TestTheGatesOpeningIntoAStepWhosePlanRolesModelIsUnlistedRefusesItsStart(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, pool *pgxpool.Pool, models ...string) (record.Issue, *Engine) {
		t.Helper()
		root := stepRoot(t, pool, phase.Admitted)
		planProbedOnModel(t, pool, listingModels("m-a", "m-b"), root, "m-b", "prober", "implementer", "tester")
		engine := listingModels(models...)
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		return root, engine
	}
	t.Run("the model is unlisted", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root, engine := open(t, pool, "m-a")
		assertStartRefused(t, pool, engine, root.Key, "prober", 1,
			"step 1 names the role prober, whose model m-b the deployment no longer lists; it lists m-a; no agent starts for it "+
				"until the deployment's `models` setting lists the model again, or the owner gives the step another role")
	})
	t.Run("the model is listed", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root, _ := open(t, pool, "m-a", "m-b")
		if starts := roleStartsOf(t, pool, root.Key, "prober"); len(starts) != 1 {
			t.Fatalf("the gate's opening started the prober %d times, want once: the settings list m-b", len(starts))
		}
		if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
			t.Fatalf("the start of a listed model recorded the start errors %q, want none", errors)
		}
		if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 0 {
			t.Fatalf("the start of a listed model told the controller %+v, want nothing", notices)
		}
	})
}

// The refusal of a step whose plan role's model the deployment no longer lists names the models it
// lists as the plan's refusals do (plan.Deployment.Listed): a token-shaped entry by its position,
// never its text, in the start error and in the controller's notice alike. Under settings that list
// m-a and a pasted token, the implementer's pass moves task a of `implementer prober` to step 2, and
// the prober's start is refused naming `models entry 2`.
func TestALostModelsRefusalWithholdsTokenShapedConfiguredModels(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	before := listingModels("m-a", "m-b")
	root := stepRoot(t, pool, phase.Admitted)
	planProbedOnModel(t, pool, before, root, "m-b", "implementer", "prober")
	move(t, pool, before, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	after := listingModels("m-a", pasted)
	pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
		Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
	if result := complete(t, pool, after, "impl-1", pass); result.Refusal != nil {
		t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
	}

	assertStartRefused(t, pool, after, root.Key, "prober", 2,
		"step 2 names the role prober, whose model m-b the deployment no longer lists; it lists m-a, models entry 2; no agent starts "+
			"for it until the deployment's `models` setting lists the model again, or the owner gives the step another role")
	told := strings.Join(startErrorsOf(t, pool, root.Key), " ")
	for _, notice := range coreObligationControllerNotices(t, pool, root.Key) {
		told += " " + notice.Reason
	}
	for i := 0; i+8 <= len(pasted); i++ {
		if strings.Contains(told, pasted[i:i+8]) {
			t.Fatal("the refusal printed part of the fake token-shaped configured model")
		}
	}
}
