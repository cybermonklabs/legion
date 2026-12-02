package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deploymentRoles is Legion's own roles of a step and the roles these tests' plans name, as the
// settings of a deployment that defines them give the engine (config.Config.Deployment). A step's
// type is read from its stored row, which each test writes; the types here are what a new plan's
// rows would take.
func deploymentRoles() plan.Deployment {
	roles := plan.BuiltinRoles()
	for name, typ := range map[string]plan.Type{"checker": plan.TypeTesting, "linter": plan.TypeTesting, "critic": plan.TypeReview, "audit": "security"} {
		roles[name] = plan.RoleDef{Name: name, Type: typ}
	}
	return plan.Deployment{Roles: roles}
}

// withDeployment is engine with deploymentRoles as its deployment.
func withDeployment(engine *Engine) *Engine {
	engine.cfg.Deployment = deploymentRoles()
	return engine
}

// deploymentEngine is returnEngine under a deployment that defines the roles these tests name.
func deploymentEngine() *Engine { return withDeployment(returnEngine()) }

// checkerAtStep2 is LEGION-208 at step 2 of `implementer checker`, the checker's step.
func checkerAtStep2(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
	return root
}

// stepVerdict applies the completion of role, a role the deployment defines, of key at its
// generation 1 with verdict and summary, at stepHead and with no handoff record, as the route
// hands it to the engine, and fails the test on a refusal.
func stepVerdict(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, verdict, summary string) {
	t.Helper()
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: claim.Token(string(role) + "-claim"), Summary: summary, Commit: stepHead,
		Verdict: verdict, HandoffVersion: 1}
	if result := applyFacts(t, pool, engine)(string(role)+"-"+verdict+"-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s was refused: %+v", role, key, result.Refusal)
	}
}

// seedStepsAt writes the plan of key's run whose task a has the steps words, with the type of
// each role in types stored for it (the plan's rows as a deployment that defines those roles
// stores them), and its task running at step at.
func seedStepsAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, at int, types map[string]string, words ...string) {
	t.Helper()
	seedStepsPlan(t, pool, key, generation, words...)
	for role, typ := range types {
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = $3 where issue = $1 and task = 'a' and role = $2", key, role, typ); err != nil {
			t.Fatalf("store the type of %s: %v", role, err)
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MoveTask(t.Context(), tx, key, generation, "a", stepPlace(at), record.TaskRunning)
	})
}

// lastEndOfStep is the newest end of the step at place step in key's step records.
func lastEndOfStep(t *testing.T, pool *pgxpool.Pool, key string, step int) record.StepRecord {
	t.Helper()
	var last *record.StepRecord
	for _, write := range stepWrites(t, pool, key) {
		if isEnd(write) && write.Step == step {
			last = &write
		}
	}
	if last == nil {
		t.Fatalf("%s holds no end of step %d", key, step)
	}
	return *last
}

// A step of a role the deployment defines runs as step whatever its type: checker of the type
// testing, critic of the type review and audit of a type of the deployment's own. After the
// implementer's completion the issue stands at step with the role running and the role started
// once. The role's fail returns the task to the first step of the type implementation before it,
// whose task carries the role's report under its own name, not the tester's, and the failed
// step's record says failed, returned to 1. The role's pass moves the task to its retro, starts
// the implementer's retro, and tells the architect in a phase-finished notice that names the role.
func TestADeploymentRoleOfAnyTypeStartsAndReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role claim.Role
		typ  string
	}{
		{"checker", "testing"},
		{"critic", "review"},
		{"audit", "security"},
	} {
		t.Run(string(tc.role), func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(tc.role))
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, tc.typ); err != nil {
				t.Fatalf("store the type of %s: %v", tc.role, err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			if got := issueOf(t, pool, engine, root.Key).StepRole; got != tc.role {
				t.Fatalf("the running role = %q, want %s", got, tc.role)
			}
			if starts := roleStartsOf(t, pool, root.Key, tc.role); len(starts) != 1 || starts[0].Phase != phase.Step {
				t.Fatalf("the starts of the %s = %+v, want one, of step", tc.role, starts)
			}

			implementerStarts := len(roleStartsOf(t, pool, root.Key, claim.RoleImplementer))
			stepVerdict(t, pool, engine, root.Key, tc.role, "fail", "The check found a gap.")
			assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
			starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
			if len(starts) != implementerStarts+1 {
				t.Fatalf("the implementer's starts after the fail = %d, want one more than %d", len(starts), implementerStarts)
			}
			told := starts[len(starts)-1].Task
			if says := " Step 2 (" + string(tc.role) + ") reported: fail. The check found a gap."; !strings.Contains(told, says) {
				t.Fatalf("the implementer's task = %q, want it to say %q", told, says)
			}
			if strings.Contains(told, testerVerdictLabel) {
				t.Fatalf("the implementer's task = %q, want no %s: the report is the %s's", told, testerVerdictLabel, tc.role)
			}
			if end := lastEndOfStep(t, pool, root.Key, 2); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
				t.Fatalf("the end of step 2 = %+v, want failed, returned to 1", end)
			}

			stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "fixed", "impl-2")
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			stepVerdict(t, pool, engine, root.Key, tc.role, "pass", "All clear.")
			assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
			if retros := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Retro); len(retros) != 1 {
				t.Fatalf("the implementer's retro starts = %+v, want one", retros)
			}
			finished := noticesOf(t, pool, root.Key, "phase-finished")
			if last := finished[len(finished)-1]; last.Role != tc.role || last.Phase != phase.Step || last.Verdict != "pass" {
				t.Fatalf("the notice of the %s's pass = %+v, want a phase-finished of step naming the %s with its verdict pass", tc.role, last, tc.role)
			}
		})
	}
}

// The fail of a step of a role the deployment defines that names an earlier step (returnTo)
// returns the work there, as a tester's fail does: in `planner implementer checker`, the
// checker's fail naming step 1 returns the task to the planner's step, which no row of the table
// moves a fail to, and starts the planner.
func TestADeploymentRolesFailNamingAnEarlierStepReturnsThere(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 3, map[string]string{"checker": "testing"}, "planner", "implementer", "checker")

	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: "checker-claim", Summary: "The plan misses a case.", Commit: stepHead,
		Verdict: "fail", HandoffVersion: 1, ReturnTo: 1}
	if result := applyFacts(t, pool, engine)("checker-fail-to-1", fact); result.Refusal != nil {
		t.Fatalf("the checker's fail naming step 1 was refused: %+v", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Planning, stepPlace(1))
	if starts := roleStartsOf(t, pool, root.Key, claim.RolePlanner); len(starts) != 1 {
		t.Fatalf("the planner's starts = %+v, want one", starts)
	}
}

// A role the deployment defines reports pass or fail and opens no pull request, so in `critic
// implementer` the critic's pass, with no pull request recorded, starts the implementer.
func TestADeploymentRoleBeforeTheImplementerNeedsNoPullRequest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Step, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"critic": "review"}, "critic", "implementer")

	stepVerdict(t, pool, engine, root.Key, "critic", "pass", "The design holds.")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(2))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts = %+v, want one", starts)
	}
}

// The start of a step of a role the deployment defines names that role's claim as its agent: the
// checker's at step 2 of `implementer checker`, the role read with the issue (record.Issue.RoleAt).
func TestTheStartOfADeploymentStepNamesItsAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
	issue := issueOf(t, pool, engine, root.Key)
	want, err := claim.NewToken("legion", root.Key, "checker")
	if err != nil {
		t.Fatal(err)
	}
	var got claim.Token
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		got, err = engine.startAgent(ctx, tx, issue, phase.Step)
		return err
	})
	if got != want {
		t.Fatalf("the agent of the checker's step = %q, want %q", got, want)
	}
}

// Every role the deployment defines runs as the phase step, so the phase alone does not say whose
// step the issue stands at: at step 2 of `implementer checker`, a report of the linter, a role of
// the deployment that runs no step of the task, is of no step the task stands at
// (record.Issue.StepIsOf). It is refused HANDOFF_NOT_CURRENT_PHASE and moves nothing. The control
// is the checker's own pass, which moves the task to its retro.
func TestAReportOfADeploymentRoleThatRunsNoStepThereMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "linter", Claim: "linter-claim", Summary: "Linted.", Commit: stepHead,
		Verdict: "pass", HandoffVersion: 1}
	if result := applyFacts(t, pool, engine)("linter-pass", fact); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("the linter's pass at the checker's step = %+v, want HANDOFF_NOT_CURRENT_PHASE", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))

	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "All clear.")
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
}

// stepFailsTo applies the fail of role, a role the deployment defines, of key at its generation 1
// with summary, naming step returnTo as the one its task returns to, as the route hands it to the
// engine, and fails the test on a refusal.
func stepFailsTo(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, summary string, returnTo int) {
	t.Helper()
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: claim.Token(string(role) + "-claim"), Summary: summary, Commit: stepHead,
		Verdict: "fail", HandoffVersion: 1, ReturnTo: returnTo}
	if result := applyFacts(t, pool, engine)(string(role)+"-fail-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's fail of %s naming step %d was refused: %+v", role, key, returnTo, result.Refusal)
	}
}

// Two steps of roles the deployment defines are two places of one phase, and a task walks both:
// in `implementer checker linter` the checker's pass starts the linter, the issue stays at step
// with the linter running, a late completion of the checker moves nothing, and the linter's fail
// naming step 2 starts the checker again. In `implementer checker linter critic`, the critic's
// fail naming step 3 starts the linter again, and the critic's step ends failed, returned to 3.
func TestTwoDeploymentStepsAreTwoPlaces(t *testing.T) {
	t.Parallel()
	types := map[string]string{"checker": "testing", "linter": "testing", "critic": "review"}

	t.Run("implementer checker linter", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, types, "implementer", "checker", "linter")

		stepVerdict(t, pool, engine, root.Key, "checker", "pass", "Checked.")
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		if got := issueOf(t, pool, engine, root.Key).StepRole; got != "linter" {
			t.Fatalf("the running role = %q, want linter", got)
		}
		if starts := roleStartsOf(t, pool, root.Key, "linter"); len(starts) != 1 {
			t.Fatalf("the linter's starts = %+v, want one", starts)
		}

		fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: "checker-claim", Summary: "Checked again.", Commit: stepHead,
			Verdict: "pass", HandoffVersion: 1}
		applyFacts(t, pool, engine)("checker-late", fact)
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		if got := issueOf(t, pool, engine, root.Key).StepRole; got != "linter" {
			t.Fatalf("after the checker's late completion the running role = %q, want linter", got)
		}

		checkers := len(roleStartsOf(t, pool, root.Key, "checker"))
		stepFailsTo(t, pool, engine, root.Key, "linter", "Lint failed.", 2)
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		if got := len(roleStartsOf(t, pool, root.Key, "checker")); got != checkers+1 {
			t.Fatalf("the checker's starts after the linter's fail = %d, want %d", got, checkers+1)
		}
	})

	t.Run("implementer checker linter critic", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 4, types, "implementer", "checker", "linter", "critic")

		stepFailsTo(t, pool, engine, root.Key, "critic", "Lint again.", 3)
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		if starts := roleStartsOf(t, pool, root.Key, "linter"); len(starts) != 1 {
			t.Fatalf("the linter's starts = %+v, want one", starts)
		}
		if end := lastEndOfStep(t, pool, root.Key, 4); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 3 {
			t.Fatalf("the end of step 4 = %+v, want failed, returned to 3", end)
		}
	})
}

// A move back to step does not say which step where more than one earlier step runs as step, so
// it is refused naming the two nearest and the report that names one, and nothing moves; with one
// earlier step that runs as step, the move goes there and starts its role. The earlier steps are
// counted before where the task stands in the issue's phase (Walk.placeIn): a task at no act whose
// issue already stands in accepting stands at the place of the acceptance, and is refused the same
// way, while the task of a held issue stands at no place of held, so no backward row of held
// serves the move, which is the refusal it gets.
func TestABackwardMoveToStepNamesWhichStep(t *testing.T) {
	t.Parallel()
	const refusal = "task a of LEGION-208 has more than one earlier step that runs as step; the two nearest are %s and %s, so a move back to " +
		"step does not say which one the task returns to; this move changed nothing. The agent of a step names the place with handoff_complete, " +
		"the verdict fail and returnTo."
	const noRow = "a backward move reaches an earlier phase, and no backward row of held serves step; the architect's move of LEGION-208 changed nothing"
	const reason = "the check missed a case"
	twoEarlier := []string{"implementer", "checker", "linter", "acceptance:owner"}
	for _, tc := range []struct {
		name     string
		words    []string
		noAct    bool
		held     bool
		two      []record.TaskPlace
		returnTo record.TaskPlace
		refused  string
	}{
		{name: "two earlier steps", words: twoEarlier, two: []record.TaskPlace{stepPlace(2), stepPlace(3)},
			refused: fmt.Sprintf(refusal, "2 (checker)", "3 (linter)")},
		{name: "three earlier steps, the two nearest named", words: []string{"implementer", "checker", "critic", "linter", "acceptance:owner"},
			two: []record.TaskPlace{stepPlace(3), stepPlace(4)}, refused: fmt.Sprintf(refusal, "3 (critic)", "4 (linter)")},
		{name: "a task at no place in accepting", words: twoEarlier, noAct: true, two: []record.TaskPlace{stepPlace(2), stepPlace(3)},
			refused: fmt.Sprintf(refusal, "2 (checker)", "3 (linter)")},
		{name: "a held issue", words: twoEarlier, held: true, refused: noRow},
		{name: "one earlier step", words: []string{"implementer", "checker", "acceptance:owner"}, returnTo: stepPlace(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Accepting)
			if tc.noAct {
				seedStepsPlan(t, pool, root.Key, root.Generation, tc.words...)
			} else {
				seedStepsAt(t, pool, root.Key, root.Generation, len(tc.words), map[string]string{"checker": "testing", "critic": "review", "linter": "testing"}, tc.words...)
			}
			if tc.held {
				holdFrom(t, pool, root.Key, phase.Accepting)
			}

			issue, w := issueAndWalkOf(t, pool, engine, root.Key)
			place, found, two := w.backwardPlace(issue.Phase, phase.Step)
			if want := tc.returnTo != (record.TaskPlace{}); place != tc.returnTo || found != want || !slices.Equal(two, tc.two) {
				t.Fatalf("backwardPlace(%s, step) = %+v, %t, %+v; want %+v, %t, %+v", issue.Phase, place, found, two, tc.returnTo, want, tc.two)
			}

			result := applyFacts(t, pool, engine)("move-back", rootsMoveBack(t, pool, engine, root.Key, phase.Step, reason))
			if tc.refused == "" {
				if result.Refusal != nil {
					t.Fatalf("the move back to the one earlier step was refused: %+v", result.Refusal)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Step, tc.returnTo)
				if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 {
					t.Fatalf("the checker's starts = %+v, want one", starts)
				}
				return
			}
			if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || result.Refusal.Message != tc.refused {
				t.Fatalf("the move back to step = %+v, want BACKWARD_REFUSED %q", result.Refusal, tc.refused)
			}
			if after := issueOf(t, pool, engine, root.Key); after.Phase != issue.Phase {
				t.Fatalf("after the refused move %s stands in %s, want %s", root.Key, after.Phase, issue.Phase)
			}
		})
	}
}

// lostChecker is an engine whose deployment holds Legion's own roles and no checker: the settings
// the daemon restarted with no longer define it.
func lostChecker() *Engine {
	engine := deploymentEngine()
	engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	return engine
}

// A step whose role the deployment no longer defines stops its task where the task would start it:
// in `implementer checker`, the implementer's completion starts no checker, the task stops naming
// step 2 and the checker, the issue is held from implementing for the stopped task, and the owner is
// told once, in a task-stopped notice that names the checker.
func TestAStepWhoseRoleTheDeploymentLostStopsTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")

	if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
		t.Fatalf("the implementer's completion started the checker %+v, want none: the deployment no longer defines it", starts)
	}
	const why = "step 2 names the role checker, which the deployment no longer defines"
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
	want := record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != want {
		t.Fatalf("%s stands in %s with hold %+v, want held %+v", root.Key, issue.Phase, issue.Hold, want)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != "checker" || stopped[0].Reason != "task a of LEGION-208 was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the checker's, with the reason", stopped)
	}
}

// A daemon that restarts with settings that no longer define the role of a step its task still has
// to run stops that task at its boot: the checker running at step 2 is stopped (step_stop), the
// task stops naming it, and the owner is told once. A task whose steps the deployment all defines
// is left alone.
func TestABootStopsATaskWhoseRoleTheDeploymentLost(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := checkerAtStep2(t, pool)
	seedTreeLifecycle(t, pool, root.Key)

	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	const why = "step 2 names the role checker, which the deployment no longer defines"
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a after the boot = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
	if stops := superviseRequests(t, pool, "step_stop"); stops[root.Key+"/checker"] != 1 {
		t.Fatalf("step_stop rows %v, want one for the running checker", stops)
	}
	if roles := rolesOf(noticesOf(t, pool, root.Key, "task-stopped")); len(roles) != 1 || roles[0] != "checker" {
		t.Fatalf("the task-stopped notices name %v, want the checker once", roles)
	}

	kept := migratedPool(t)
	defined := checkerAtStep2(t, kept)
	seedTreeLifecycle(t, kept, defined.Key)
	applyRefusingNothing(t, kept, deploymentEngine(), intake.DaemonBooted{Boot: 1})
	if task := taskOf(t, kept, deploymentEngine(), defined.Key); task.State != record.TaskRunning {
		t.Fatalf("task a under a deployment that defines the checker = %s (%q) after the boot, want running", task.State, task.StoppedReason)
	}
}

// A person's todo on a root held for its stopped task starts nothing while a step of the task names
// a role the deployment no longer defines: the task stays stopped, its reason now the lost step's,
// the issue stays held as it was, the status the record keeps is written back over the todo with
// that reason, and the owner is told again in a task-stopped notice that names the role. It holds
// for a task the boot stopped for the lost role, for one its owner stopped before the role was lost
// (which the boot leaves as it stands), and for one stopped before its first step went out.
func TestATodoStartsNoRoleTheDeploymentLost(t *testing.T) {
	t.Parallel()
	const why = "step 1 names the role checker, which the deployment no longer defines"
	for _, tc := range []struct {
		name string
		stop func(t *testing.T, pool *pgxpool.Pool) record.Issue
	}{
		{"a task the boot stopped", func(t *testing.T, pool *pgxpool.Pool) record.Issue {
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "checker", "implementer")
			seedTreeLifecycle(t, pool, root.Key)
			applyRefusingNothing(t, pool, lostChecker(), intake.DaemonBooted{Boot: 1})
			return root
		}},
		{"a task its owner stopped before the role was lost", func(t *testing.T, pool *pgxpool.Pool) record.Issue {
			root := stepRoot(t, pool, phase.Step)
			seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "checker", "implementer")
			if result := applyFacts(t, pool, deploymentEngine())("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			seedTreeLifecycle(t, pool, root.Key)
			applyRefusingNothing(t, pool, lostChecker(), intake.DaemonBooted{Boot: 1})
			return root
		}},
		{"a task stopped before its first step", func(t *testing.T, pool *pgxpool.Pool) record.Issue {
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "checker", "implementer")
			if result := applyFacts(t, pool, deploymentEngine())("stop", ownersStop(t, root, "a")); result.Refusal != nil {
				t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
			}
			return root
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := lostChecker()
			root := tc.stop(t, pool)
			held := issueOf(t, pool, engine, root.Key)
			if held.Phase != phase.Held || !record.HeldFor(held, record.HoldTaskStopped) {
				t.Fatalf("%s before the todo stands in %s with hold %+v, want held for its stopped task", root.Key, held.Phase, held.Hold)
			}
			told := len(noticesOf(t, pool, root.Key, "task-stopped"))

			if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
				t.Fatalf("the todo was refused: %+v", result.Refusal)
			}

			if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 0 {
				t.Fatalf("the todo started the checker %+v, want none: the deployment no longer defines it", starts)
			}
			issue := issueOf(t, pool, engine, root.Key)
			if issue.Phase != phase.Held || issue.Hold == nil || *issue.Hold != *held.Hold {
				t.Fatalf("%s after the todo stands in %s with hold %+v, want held %+v as it stood", root.Key, issue.Phase, issue.Hold, *held.Hold)
			}
			if issue.Status != held.Status || issue.DispatchStatus != "todo" || issue.LastDispatchSeq != 2 {
				t.Fatalf("%s after the todo has status %q, Dispatch at %q and sequence %d, want %q kept, todo and 2 recorded",
					root.Key, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq, held.Status)
			}
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
				t.Fatalf("task a after the todo = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
			}
			said := "task a of LEGION-208 was stopped: " + why
			stopped := noticesOf(t, pool, root.Key, "task-stopped")
			if len(stopped) != told+1 || stopped[told].Role != "checker" || stopped[told].Reason != said {
				t.Fatalf("the task-stopped notices = %+v, want one more after the todo, the checker's, with %q", stopped, said)
			}
			if writes := statusWrites(t, pool, root.Key); len(writes) == 0 || writes[len(writes)-1] != record.OrdinaryStatusWrite(held.Status, "todo", said) {
				t.Fatalf("the status writes are %+v, want the last to write %q back over the todo with the stop's reason", writes, held.Status)
			}
		})
	}
}

// An engine whose configuration sets no deployment holds Legion's own roles, so none of them is
// lost: `implementer tester` starts the implementer at the gate's opening and the tester at the
// implementer's completion, and no task stops.
func TestAConfigWithoutADeploymentStartsLegionsRoles(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), ReviewRoundCap: 3, Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return stepClock }}, nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester")

	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")

	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 {
		t.Fatalf("the tester's starts = %+v, want one", starts)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning {
		t.Fatalf("task a is %s (%q), want running", task.State, task.StoppedReason)
	}
	if stopped := noticesOf(t, pool, root.Key, "task-stopped"); len(stopped) != 0 {
		t.Fatalf("task-stopped notices %+v, want none", stopped)
	}
}
