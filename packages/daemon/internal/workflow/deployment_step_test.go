package workflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// deploymentRoles is Legion's own roles of a step and the roles these tests' plans name, as an
// engine is given them by a deployment that defines them (Config.Deployment). A step's type is
// read from its stored row, which each test writes; the types here are what a new plan's rows
// would take.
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
	token := wakeTokenOf(t, key, role)
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: token, Summary: summary, Commit: stepHead,
		Verdict: verdict, HandoffVersion: 1}
	if result := complete(t, pool, engine, string(role)+"-"+verdict+"-"+summary, fact); result.Refusal != nil {
		t.Fatalf("the %s's completion of %s was refused: %+v", role, key, result.Refusal)
	}
}

// seedStepsAt writes the plan of key's run whose task a has the steps words, with the type of
// each role in types stored for it (the plan's rows as a deployment that defines those roles
// stores them), and its task running at step at, and writes the copy of where those rows put key
// (standAsRows).
func seedStepsAt(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, at int, types map[string]string, words ...string) {
	t.Helper()
	seedStepsPlan(t, pool, key, generation, words...)
	for role, typ := range types {
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = $3 where issue = $1 and task = 'a' and role = $2", key, role, typ); err != nil {
			t.Fatalf("store the type of %s: %v", role, err)
		}
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, key, generation, "a"), stepPlace(at), record.TaskRunning)
	})
	standAsRows(t, pool, key)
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
// whose task carries the role's report under its own name, not the tester's; the failed step's
// record says failed, returned to 1. The role's pass, of the task's last step, moves the task to
// its merge, starts the merger, gives the implementer the retro beside the merge as a task of no
// phase, and tells the architect in a phase-finished notice that names the role. The workflow core
// counts no review round, and this path does not reach the engine's own cap, so no round count is
// asserted.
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
			if got := workerAt(t, pool, engine, root.Key, phase.Step); got != tc.role {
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
			mark := lastOutboxID(t, pool)
			stepVerdict(t, pool, engine, root.Key, tc.role, "pass", "All clear.")
			assertWalksAt(t, pool, engine, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
			assertMergerBesideTheRetro(t, pool, root.Key, root.Generation, mark)
			finished := noticesOf(t, pool, root.Key, "phase-finished")
			if last := finished[len(finished)-1]; last.Role != tc.role || last.Phase != phase.Step || last.Verdict != "pass" {
				t.Fatalf("the notice of the %s's pass = %+v, want a phase-finished of step naming the %s with its verdict pass", tc.role, last, tc.role)
			}
		})
	}
}

// In `implementer checker linter reviewer`, each later step's task names every earlier step's report.
// The linter's, before it completes, names the implementer's handoff record and the checker's verdict
// and summary. The reviewer's, at its start and at a resume, names the checker's report two steps back
// and the linter's, each once, with the implementer's record as before.
func TestEveryEarlierDeploymentStepReportReachesALaterStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing", "linter": "testing"},
		"implementer", "checker", "linter", "reviewer")

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "Built the widget.", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "Checker verified the rollback path.")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
	linterTask := lastStart(t, pool, root.Key, "linter")
	for _, report := range []string{
		" Step 2 (checker) reported: pass. Checker verified the rollback path.",
		" Step 1 (implementer) reported: implement version 1.",
	} {
		if count := strings.Count(linterTask, report); count != 1 {
			t.Fatalf("the linter's task carries report %q %d times, want once: %q", report, count, linterTask)
		}
	}
	stepVerdict(t, pool, engine, root.Key, "linter", "pass", "Linter checked every changed file.")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))

	for _, resumed := range []bool{false, true} {
		if resumed {
			forward := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			before := forward[len(forward)-1]
			applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				issue, err := engine.store.Issue(ctx, tx, root.Key)
				if err != nil {
					return err
				}
				return engine.startPromotedOn(ctx, tx, *issue, claim.RoleReviewer)
			})
			// The resume's start takes the place of the forward start the task still owes
			// (Store.EnqueueStart), so it is the newest start, a resume task at the entry it raised.
			starts := roleStartsOf(t, pool, root.Key, claim.RoleReviewer)
			if after := starts[len(starts)-1]; !after.ResumeTask || after.Entry <= before.Entry {
				t.Fatalf("the reviewer's newest start after the resume is entry %d, resume task %t; want a resume task above entry %d: the resume wrote no start of its own",
					after.Entry, after.ResumeTask, before.Entry)
			}
		}
		told := lastStart(t, pool, root.Key, claim.RoleReviewer)
		checker := " Step 2 (checker) reported: pass. Checker verified the rollback path."
		if !strings.Contains(told, checker) {
			t.Fatalf("the reviewer's task (resumed %t) lacks the non-adjacent checker's verdict and summary %q: %q", resumed, checker, told)
		}
		for _, report := range []string{checker, " Step 3 (linter) reported: pass. Linter checked every changed file."} {
			if count := strings.Count(told, report); count != 1 {
				t.Fatalf("the reviewer's task (resumed %t) carries report %q %d times, want once: %q", resumed, report, count, told)
			}
		}
		if !strings.Contains(told, " Task: a. Step 4 of 4: reviewer.") ||
			!strings.Contains(told, " Step 1 (implementer) reported: implement version 1.") {
			t.Fatalf("the reviewer's task (resumed %t) lost its task, step or builtin handoff version: %q", resumed, told)
		}
		lacks(t, "reviewer", told, testerVerdictLabel)
	}
}

// The checker's fail returns the task to the implementer, whose task names the failed report. After the
// implementer, the checker and the linter run again and pass, the reviewer's task names the new
// verdicts and summaries once each and nothing of the failed attempt. The first assertion is the fail
// that this four-step replacement needs, not a second test of the return report.
func TestADeploymentStepReportIsReplacedAfterAReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing", "linter": "testing"},
		"implementer", "checker", "linter", "reviewer")

	stepVerdict(t, pool, engine, root.Key, "checker", "fail", "The first attempt missed rollback.")
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	if told := lastStart(t, pool, root.Key, claim.RoleImplementer); !strings.Contains(told,
		" Step 2 (checker) reported: fail. The first attempt missed rollback.") {
		t.Fatalf("the returned implementer's task lost the failed checker's report: %q", told)
	}

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "Added rollback.", "impl-2")
	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "The second attempt includes rollback.")
	stepVerdict(t, pool, engine, root.Key, "linter", "pass", "The fixed files pass lint.")
	assertWalksAt(t, pool, engine, root.Key, phase.Reviewing, stepPlace(4))
	told := lastStart(t, pool, root.Key, claim.RoleReviewer)
	for _, report := range []string{
		" Step 2 (checker) reported: pass. The second attempt includes rollback.",
		" Step 3 (linter) reported: pass. The fixed files pass lint.",
	} {
		if count := strings.Count(told, report); count != 1 {
			t.Fatalf("the reviewer's task after the return carries report %q %d times, want once: %q", report, count, told)
		}
	}
	lacks(t, "reviewer after the return", told, "The first attempt missed rollback.", "reported: fail.")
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

	checker := wakeTokenOf(t, root.Key, "checker")
	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: checker, Summary: "The plan misses a case.", Commit: stepHead,
		Verdict: "fail", HandoffVersion: 1, ReturnTo: 1}
	if result := complete(t, pool, engine, "checker-fail-to-1", fact); result.Refusal != nil {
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
// checker's at step 2 of `implementer checker`, the role read on the walk of the task that stands
// there (standingScope, Walk.endingRole).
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
		s, err := engine.standingScope(ctx, tx, issue)
		if err != nil {
			return err
		}
		got, err = engine.startAgent(ctx, tx, s, phase.Step)
		return err
	})
	if got != want {
		t.Fatalf("the agent of the checker's step = %q, want %q", got, want)
	}
}

// The start of a step of a role the deployment defines names the role of its own task's step, even
// where another task stands at step too: of tasks a, `implementer checker`, and b, `implementer
// critic`, each running at its step 2, the start of b's step names the critic's claim, the role of
// b's own step (Walk.endingRole), not the checker's, whose step, a's, runs first in task id order.
//
// The fault it catches is the role read from the running steps of the copy read for b, which keeps
// every task's (its control: startAgent naming the claim of issue.RunWorkerAt(runs, "", at), the checker's).
func TestTheStartOfADeploymentStepOfOneTaskOfTwoNamesItsOwnAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "checker"}, agents: []claim.Agent{"implementer", "checker"}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer", "critic"}, agents: []claim.Agent{"implementer-2", "critic"}, state: record.TaskRunning, place: stepPlace(2)})
	want, err := claim.NewToken("legion", root.Key, "critic")
	if err != nil {
		t.Fatal(err)
	}
	var got claim.Token
	onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		got, err = engine.startAgent(ctx, tx, s, phase.Step)
		return err
	})
	if got != want {
		t.Fatalf("the agent of task b's critic step = %q, want %q, the critic's own claim", got, want)
	}
}

// Every role the deployment defines runs as the phase step, so the phase alone does not say whose
// step the issue stands at: at step 2 of `implementer checker`, a report of the linter, a role of
// the deployment that runs no step of the task, is of no step the task stands at
// (the workflow core's scopeTask). Rule 9a refuses it HANDOFF_NOT_CURRENT_STEP, unspent, and it moves
// nothing. The control is the checker's own pass, which moves the task to its retro.
func TestAReportOfADeploymentRoleThatRunsNoStepThereMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

	// The real claim of the linter: the step-worker fence takes only the claim that runs a step.
	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "linter", Claim: wakeTokenOf(t, root.Key, "linter"), Summary: "Linted.", Commit: stepHead,
		Verdict: "pass", HandoffVersion: 1}
	if result := complete(t, pool, engine, "linter-pass", fact); result.Refusal == nil ||
		result.Refusal.Code != "HANDOFF_NOT_CURRENT_STEP" || !result.Unspent {
		t.Fatalf("the linter's pass at the checker's step = %+v (unspent %t), want HANDOFF_NOT_CURRENT_STEP, unspent",
			result.Refusal, result.Unspent)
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
	// The role's real claim: the step-worker fence takes only the claim that runs the step.
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: wakeTokenOf(t, key, role), Summary: summary, Commit: stepHead,
		Verdict: "fail", HandoffVersion: 1, ReturnTo: returnTo}
	if result := complete(t, pool, engine, string(role)+"-fail-"+summary, fact); result.Refusal != nil {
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
		if got := workerAt(t, pool, engine, root.Key, phase.Step); got != "linter" {
			t.Fatalf("the running role = %q, want linter", got)
		}
		if starts := roleStartsOf(t, pool, root.Key, "linter"); len(starts) != 1 {
			t.Fatalf("the linter's starts = %+v, want one", starts)
		}

		// The checker's real claim: the step-worker fence takes only the claim that runs a step, so a
		// made-up claim would be refused before the late completion's own rule is reached.
		fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: wakeTokenOf(t, root.Key, "checker"), Summary: "Checked again.", Commit: stepHead,
			Verdict: "pass", HandoffVersion: 1}
		complete(t, pool, engine, "checker-late", fact)
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		if got := workerAt(t, pool, engine, root.Key, phase.Step); got != "linter" {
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

// Several earlier custom steps share phase.Step, so the refusal must name their places and the
// worker that can choose one with returnTo.
func TestABackwardMoveToStepNamesWhichStep(t *testing.T) {
	t.Parallel()
	const refusal = "task a of LEGION-208 has more than one earlier step that runs as step; the two nearest are %s and %s, so a move back to " +
		"step does not say which one the task returns to; this move changed nothing. A move back from accepting names the place with " +
		"request_backward_move and returnTo, sent by %s."
	const noRow = "a backward move reaches an earlier step of the task, at an earlier phase or at step, and no backward row of held serves step; " +
		"the architect's move of LEGION-208 changed nothing"
	const reason = "the check missed a case"
	twoEarlier := []string{"implementer", "checker", "linter", "acceptance:owner"}
	for _, tc := range []struct {
		name     string
		words    []string
		held     bool
		returnTo record.TaskPlace
		refused  string
	}{
		{name: "two earlier steps", words: twoEarlier, refused: fmt.Sprintf(refusal, "2 (checker)", "3 (linter)", "the architect")},
		{name: "three earlier steps, the two nearest named", words: []string{"implementer", "checker", "critic", "linter", "acceptance:owner"},
			refused: fmt.Sprintf(refusal, "3 (critic)", "4 (linter)", "the architect")},
		{name: "a held issue", words: twoEarlier, held: true, refused: noRow},
		{name: "one earlier step", words: []string{"implementer", "checker", "acceptance:owner"}, returnTo: stepPlace(2)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Accepting)
			seedStepsAt(t, pool, root.Key, root.Generation, len(tc.words), map[string]string{"checker": "testing", "critic": "review", "linter": "testing"}, tc.words...)
			if tc.held {
				holdFrom(t, pool, root.Key, phase.Accepting)
			}

			issue := issueOf(t, pool, engine, root.Key)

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

// Every entry writes the design-news record of the agent of the place the task stands at
// (Walk.placeIn), not the first place of that phase on the line (Walk.PlaceOf). In
// `implementer checker linter`, both the checker and the linter run as step: entering step 2
// writes the checker's holder record for its session, and the checker's pass into step 3 writes
// the linter's own holder record for its session and leaves the checker's record unchanged. The
// control is reading the place with Walk.PlaceOf, which reads step 2 at step 3, overwrites the
// checker's record with the linter's session, and writes none for the linter.
func TestTheSecondStepOfStepWritesItsOwnAgentsRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	types := map[string]string{"checker": "testing", "linter": "testing"}
	root := stepRoot(t, pool, phase.Implementing)
	seedStepsAt(t, pool, root.Key, root.Generation, 1, types, "implementer", "checker", "linter")
	// seedStepsAt writes no agent; a plan's own write names each keyless step's agent after its
	// role (record.NameAgents), which agentOf reads.
	if _, err := pool.Exec(t.Context(), "update plan_steps set agent = role where issue = $1 and task = 'a'", root.Key); err != nil {
		t.Fatalf("name the steps' agents: %v", err)
	}
	took3 := map[record.DesignStep]int{record.DesignStepSpec: 3}
	seedTold(t, pool, root.Key, record.AudienceHolder, took3)

	checkerClaim, err := claim.NewToken("legion", root.Key, "checker")
	if err != nil {
		t.Fatal(err)
	}
	linterClaim, err := claim.NewToken("legion", root.Key, "linter")
	if err != nil {
		t.Fatal(err)
	}
	seedClaimSession(t, pool, checkerClaim, "ses-checker")
	seedClaimSession(t, pool, linterClaim, "ses-linter")

	holderRow := func(agent claim.Agent) (record.DesignTold, bool) {
		t.Helper()
		var found record.DesignTold
		var held bool
		seedRecord(t, pool, func(tx pgx.Tx) error {
			rows, err := record.NewStore().TreeTold(t.Context(), tx, root.Key)
			for _, row := range rows {
				if row.Issue == root.Key && row.Audience == record.AudienceHolder && row.Agent == agent {
					found, held = row, true
				}
			}
			return err
		})
		return found, held
	}

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
	checkerBefore, checkerHeld := holderRow("checker")
	if !checkerHeld || checkerBefore.Session != "ses-checker" || !reflect.DeepEqual(checkerBefore.Versions, took3) {
		t.Fatalf("the checker's holder record after entering step 2 = %+v (held %t), want session ses-checker at %v",
			checkerBefore, checkerHeld, took3)
	}

	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "Checked.")
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))

	if linter, held := holderRecords(t, pool, root.Key, root.Key)["linter"]; !held || !reflect.DeepEqual(linter.Versions, took3) {
		t.Fatalf("the linter's holder record after entering step 3 = %v (held %t), want its own at %v", linter.Versions, held, took3)
	}
	if linter, held := holderRow("linter"); !held || linter.Session != "ses-linter" {
		t.Fatalf("the linter's holder record session = %q (held %t), want ses-linter", linter.Session, held)
	}
	checkerAfter, held := holderRow("checker")
	if !held || !reflect.DeepEqual(checkerAfter, checkerBefore) {
		t.Fatalf("the checker's holder record after the linter's entry = %+v (held %t), want %+v unchanged",
			checkerAfter, held, checkerBefore)
	}
}

// A move back to step from a task's retro or its merge names which of two steps that run as step
// with returnTo, as a move from a later step does: on `implementer checker linter`, for a task at
// its retro, moved back by the implementer, and at its merge, by the merger, the move with no
// returnTo is refused naming steps 2 (checker) and 3 (linter) and the role that sends returnTo,
// the one running the issue's phase, and moves nothing; the same move with returnTo 2 moves the
// task to step 2 and starts the checker. Its control is backwardReturn's refusal of a task that
// stands at its retro or its merge put back: the move with returnTo is refused, and this fails.
func TestAMoveBackFromTheRetroOrTheMergeNamesItsStepWithReturnTo(t *testing.T) {
	t.Parallel()
	const refusal = "task a of LEGION-208 has more than one earlier step that runs as step; the two nearest are 2 (checker) and 3 (linter), " +
		"so a move back to step does not say which one the task returns to; this move changed nothing. A move back from %s names the " +
		"place with request_backward_move and returnTo, sent by the %s."
	for _, tc := range []struct {
		at    phase.Phase
		place record.TaskPlace
		role  claim.Role
	}{
		{phase.Retro, record.TaskPlace{Kind: record.PlaceRetro}, claim.RoleImplementer},
		{phase.Merging, record.TaskPlace{Kind: record.PlaceMerge}, claim.RoleMerger},
	} {
		t.Run(string(tc.at), func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, tc.at)
			// The task ran its three steps and stands at the place of tc.at.
			seedStepsAt(t, pool, root.Key, root.Generation, 3, map[string]string{"checker": "testing", "linter": "testing"}, "implementer", "checker", "linter")
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), tc.place, record.TaskRunning)
			})
			standAsRows(t, pool, root.Key)
			moveBack := intake.BackwardMove{Issue: root.Key, Requester: tc.role, To: phase.Step, Reason: "the check missed a case"}

			result := applyFacts(t, pool, engine)("move-back", moveBack)
			if want := fmt.Sprintf(refusal, tc.at, tc.role); result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || result.Refusal.Message != want {
				t.Fatalf("the move back to step with no returnTo = %+v, want BACKWARD_REFUSED %q", result.Refusal, want)
			}
			assertWalksAt(t, pool, engine, root.Key, tc.at, tc.place)

			moveBack.ReturnTo = 2
			if result := applyFacts(t, pool, engine)("move-back-to-2", moveBack); result.Refusal != nil {
				t.Fatalf("the move back to step with returnTo 2 was refused: %+v", result.Refusal)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
			if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 {
				t.Fatalf("the checker's starts = %+v, want one", starts)
			}
		})
	}
}

// lostChecker is an engine whose deployment holds Legion's own roles and no checker: a deployment
// that no longer defines it.
func lostChecker() *Engine {
	engine := deploymentEngine()
	engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	return engine
}

// A step whose role or model the deployment no longer defines starts nothing where a completion
// enters it, and stops nothing either (design row 3: one dropped role must not stop a whole
// project). In `implementer checker`, under a deployment that no longer defines the checker, the
// implementer's completion moves task a to step 2 and starts no checker: the task stands there
// running with its start still owed, nothing is stopped and the issue is not held, the refusal is
// recorded against the step's owed start (core_start_errors) naming the checker and the
// deployment's `roles`, and the controller is told once, in a notice that names the refusal and
// the obligation. The owner can give the step another role (row 2).
//
// Its controls: under a deployment that defines the checker the same completion starts it and
// records no refusal; and a plan role whose model the deployment no longer lists is refused the
// same way, naming `models`.
func TestAStepWhoseRoleOrModelTheDeploymentLostStartsNothingAndTellsTheController(t *testing.T) {
	t.Parallel()
	t.Run("the role is gone", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := lostChecker()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")
		stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
		assertStartRefused(t, pool, engine, root.Key, "checker", 2, checkerRefused)
	})
	t.Run("the role is defined", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")
		stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 {
			t.Fatalf("the implementer's completion started the checker %d times, want once: the deployment defines it", len(starts))
		}
		if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
			t.Fatalf("the start of a defined role recorded the start errors %q, want none", errors)
		}
		if refusals := coreObligationControllerNotices(t, pool, root.Key); len(refusals) != 0 {
			t.Fatalf("the start of a defined role told the controller %+v, want nothing", refusals)
		}
	})
	t.Run("the plan role's model is gone", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		before := listingModels("m-a", "m-b")
		root := stepRoot(t, pool, phase.Admitted)
		planProbedOnModel(t, pool, before, root, "m-b", "implementer", "prober")
		move(t, pool, before, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		after := listingModels("m-a")
		pass := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
			Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "built", Commit: stepCommitW, HandoffRecord: "impl-1", HandoffVersion: 1}
		if result := complete(t, pool, after, "impl-1", pass); result.Refusal != nil {
			t.Fatalf("the implementer's pass was refused: %+v", result.Refusal)
		}
		assertStartRefused(t, pool, after, root.Key, "prober", 2,
			"step 2 names the role prober, whose model m-b the deployment no longer lists; it lists m-a; no agent starts for it "+
				"until the deployment's `models` setting lists the model again, or the owner gives the step another role")
	})
}

// assertStartRefused fails the test unless the start of role at step place of key's task a was
// refused for why: no start of role, task a running at that step and not stopped, key not held,
// one start error of why, and one controller notice of why naming the step's obligation.
func assertStartRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, place int, why string) {
	t.Helper()
	if starts := roleStartsOf(t, pool, key, role); len(starts) != 0 {
		t.Fatalf("the implementer's completion started the %s %+v, want none: the deployment no longer runs it", role, starts)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != stepPlace(place) || task.StoppedReason != "" {
		t.Fatalf("task a = %s at %+v stopped for %q, want it running at step %d and stopped for nothing", task.State, task.Place, task.StoppedReason, place)
	}
	if issue := issueOf(t, pool, engine, key); issue.Phase == phase.Held || issue.Hold != nil {
		t.Fatalf("%s stands in %s with hold %+v, want it not held: a lost role holds nothing", key, issue.Phase, issue.Hold)
	}
	if errors := startErrorsOf(t, pool, key); !slices.Equal(errors, []string{why}) {
		t.Fatalf("the start errors of %s = %q, want the one refusal %q", key, errors, why)
	}
	refusals := coreObligationControllerNotices(t, pool, key)
	if len(refusals) != 1 || refusals[0].Reason != why || refusals[0].Obligation == nil || refusals[0].Obligation.Kind != obligationStepKind {
		t.Fatalf("the controller notices of %s = %+v, want exactly one, of the refusal, naming the step's obligation", key, refusals)
	}
}

// startErrorsOf is the last error of each start error the record holds for key's owed starts, in
// the order of their owed effects.
func startErrorsOf(t *testing.T, pool *pgxpool.Pool, key string) []string {
	t.Helper()
	return outboxStrings(t, pool, `select last_error from core_start_errors where issue = $1 order by owed_effect`, key)
}

// coreObligationControllerNotices is each controller notice about a core obligation the outbox
// holds for key, in order.
func coreObligationControllerNotices(t *testing.T, pool *pgxpool.Pool, key string) []record.Notice {
	t.Helper()
	var notices []record.Notice
	for _, payload := range outboxStrings(t, pool, `select payload::text from outbox where kind = 'controller_notice' and issue = $1
		and payload->>'kind' = '`+string(record.CoreObligationControllerNotice)+`' order by id`, key) {
		var notice record.Notice
		if err := json.Unmarshal([]byte(payload), &notice); err != nil {
			t.Fatalf("decode a controller notice of %s: %v", key, err)
		}
		notices = append(notices, notice)
	}
	return notices
}

// checkerRefused is why the start of the checker at step 2 of `implementer checker` is refused under
// a deployment that no longer defines the checker (refuseLostStart).
const checkerRefused = "step 2 names the role checker, which the deployment no longer defines; no agent starts for it until the " +
	"deployment's `roles` setting defines the role again, or the owner gives the step another role"

// refusedCheckerAtStep2 is LEGION-208 whose implementer's completion, under a deployment that no
// longer defines the checker, moved task a of `implementer checker` to the checker's step 2 and
// refused the checker's start (assertStartRefused), in a tree that runs, as a boot reads it. It
// answers the issue and the obligation of the refused start, which the controller's notice names.
func refusedCheckerAtStep2(t *testing.T, pool *pgxpool.Pool) (record.Issue, record.ObligationRef) {
	t.Helper()
	return refusedCheckerOn(t, pool, stepRoot(t, pool, phase.Implementing), "impl-1")
}

// refusedCheckerOn is refusedCheckerAtStep2 on root, a root in implementing (stepRootAt), whose
// implementer's completion names the handoff record handoffRecord, which also keys that
// completion's fact: two roots of one test name two.
func refusedCheckerOn(t *testing.T, pool *pgxpool.Pool, root record.Issue, handoffRecord string) (record.Issue, record.ObligationRef) {
	t.Helper()
	seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"checker": "testing"}, "implementer", "checker")
	stepReports(t, pool, lostChecker(), root.Key, claim.RoleImplementer, "built", handoffRecord)
	assertStartRefused(t, pool, lostChecker(), root.Key, "checker", 2, checkerRefused)
	seedTreeLifecycle(t, pool, root.Key)
	return root, *coreObligationControllerNotices(t, pool, root.Key)[0].Obligation
}

// otherStepRoot is stepRootOf for key with its open pull request numbered number, for a test that
// stands a second root beside LEGION-208's, whose pull request is #42.
func otherStepRoot(t *testing.T, pool *pgxpool.Pool, key string, number int, at phase.Phase) record.Issue {
	t.Helper()
	root := record.Issue{Key: key, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: key,
		Project: "LEGION", Title: "root", Phase: at, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: number,
		Branch: claim.IssueBranch(root.Key), HeadSHA: "head", Failing: []string{}})
	return root
}

// assertRefusedStartHandedBack fails the test unless key's checker has started exactly once since
// its start was refused, at step 2 of task a, on the refused start's own obligation (refused, at
// generation): its owed effect, its ref and its generation, so the workflow core's owe closes at
// the start's delivery. Task a runs at step 2, the refusal's start error is cleared, and the
// controller was told of the refusal alone.
func assertRefusedStartHandedBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, refused record.ObligationRef, generation uint64) {
	t.Helper()
	starts := roleStartsOf(t, pool, key, "checker")
	if len(starts) != 1 || starts[0].Phase != phase.Step || starts[0].PlanTask != "a" || starts[0].OwedEffect != refused.Episode ||
		starts[0].Obligation == nil || *starts[0].Obligation != refused || starts[0].ObligationGeneration != generation {
		t.Fatalf("the checker's starts of %s = %+v, want one, of step 2 of task a, on the refused start's obligation %+v at generation %d",
			key, starts, refused, generation)
	}
	assertTask(t, tasksOf(t, pool, engine, key), "a", record.TaskRunning, stepPlace(2))
	if errors := startErrorsOf(t, pool, key); len(errors) != 0 {
		t.Fatalf("the start errors of %s after the checker started = %q, want none: the refusal no longer holds", key, errors)
	}
	if notices := coreObligationControllerNotices(t, pool, key); len(notices) != 1 || notices[0].Reason != checkerRefused {
		t.Fatalf("the controller notices of %s = %+v, want the refusal alone", key, notices)
	}
}

// A start the engine refused because the deployment no longer defined the step's role starts once
// a restart defines the role again (design row 3: the role defined again in the deployment's
// `roles`, and the daemon restarted). After the checker's start at step 2 was refused, the
// restart's pass over the runs no start counted opens none at step 2 (OpenUncountedRuns: no
// release started it), and its boot under a deployment that defines the checker starts it once, on
// the refused start's own obligation, in the one run of step 2. A second restart starts no second
// checker.
//
// The fault it catches is a refused start nothing hands back (its control: booted without the hand
// back of refused starts, under which the checker never starts), a pass that reads the refused
// step as a run an earlier release started and opens it, and a hand-back that starts again a start
// it already handed back (the second restart).
func TestARefusedStartOfALostRoleStartsOnceABootDefinesTheRoleAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root, refused := refusedCheckerAtStep2(t, pool)

	for boot := int64(1); boot <= 2; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
		if runs := outboxStrings(t, pool, `select run::text from step_starts where issue = $1 and task = 'a' and kind = 'step' and place = 2`,
			root.Key); len(runs) != 1 {
			t.Fatalf("the runs of step 2 after restart %d = %v, want the one the checker's start opened", boot, runs)
		}
	}
}

func TestBootLeavesARefusedStartOwedWhileThePlanHasTwoSinks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	held, refused := refusedCheckerAtStep2(t, pool)
	control, controlRefused := refusedCheckerOn(t, pool, otherStepRoot(t, pool, "LEGION-210", 43, phase.Implementing), "impl-2")
	seedSecondSink(t, pool, held.Key, held.Generation)

	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	assertRefusedStartHandedBack(t, pool, engine, control.Key, controlRefused, control.Generation)
	heldForSinks(t, pool, engine, held.Key, "after boot", "")
	if starts := roleStartsOf(t, pool, held.Key, "checker"); len(starts) != 0 {
		t.Errorf("boot queued %d checker starts for the held issue, want none", len(starts))
	}
	if runs := openRunsNow(t, pool, held.Key); len(runs) != 0 {
		t.Errorf("boot left %d open runs for the held issue, want none", len(runs))
	}
	if errors := startErrorsOf(t, pool, held.Key); !slices.Equal(errors, []string{checkerRefused}) {
		t.Errorf("the held issue's start errors after boot = %q, want the original refusal on obligation %+v", errors, refused)
	}
	if t.Failed() {
		return
	}

	// z gains its own tester with its need for a: the workflow refuses a version that changes a task
	// no step attests (plan.UnattestedSince), and z waits for a, so its tester starts no agent here.
	version := laterVersion(t, held.Key, held.Generation, 3,
		givenTask(t, "Build the widget.", "implementer", "checker"),
		keyed(t, "z", "Do z.", []string{"implementer", "tester"}, "a"))
	mustTake(t, "the version that records z's need for a", applyFacts(t, pool, engine)("version-3", version))

	if issue := issueOf(t, pool, engine, held.Key); record.HeldFor(issue, record.HoldPlanSinks) {
		t.Fatalf("the version left %s held for its plan's sinks", held.Key)
	}
	assertRefusedStartHandedBack(t, pool, engine, held.Key, refused, held.Generation)
	if runs := openRunsNow(t, pool, held.Key); len(runs) != 1 || runs[0].Ref.Place() != stepPlace(2).StepPlace("a") {
		t.Fatalf("open runs after the version = %+v, want just task a's checker run at step 2", runs)
	}
}

// One issue's hand-back that fails holds back neither another issue's hand-back nor the boot
// (handBackRefusedStarts): the boot logs that issue's failure at ERROR and goes on with the next.
// LEGION-208 and LEGION-210 each had the checker's start at step 2 refused under a deployment
// that no longer defined the checker, and LEGION-208's hand-back is made to fail in one of two
// ways: its kept owed start owes entry 5, which its open obligation does not name, so the core's
// load refuses it before anything is written; or the clearing of its start error, the hand-back's
// last write after the checker's start, fails as a statement, which aborts the transaction it runs
// in. A boot under a deployment that defines the checker again applies: LEGION-210's checker
// starts once, on its refused start's own obligation, and nothing of LEGION-208's failed
// hand-back commits, so LEGION-208 holds no start of the checker and keeps its start error.
//
// The fault it catches is a hand-back failure that fails the boot fact, which then retries without
// end while AwaitBoot holds every merge, close and check opening of the project, and a hand-back
// that fails after it wrote run outside a savepoint of its own: its start would commit, or its
// failed statement would fail every statement of the boot after it.
func TestOneIssuesFailedHandBackHoldsBackNeitherAnotherIssuesNorTheBoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, says string
		fail       func(t *testing.T, pool *pgxpool.Pool, issue string, owed record.ObligationRef)
	}{
		{name: "its kept start does not load", says: "checker/5", fail: func(t *testing.T, pool *pgxpool.Pool, issue string, owed record.ObligationRef) {
			tag, err := pool.Exec(t.Context(), `update core_effects set effect = jsonb_set(effect, '{Workflow,Owe,Entry}', '5')
				where subject = $1 and id = $2 and effect #> '{Workflow,Owe,Entry}' is not null`, issue, owed.Episode)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("make %s's kept owed start owe entry 5 = %d rows, %v; want its one row", issue, tag.RowsAffected(), err)
			}
		}},
		{name: "a statement fails after its start is written", says: "the test refuses to clear the start error", fail: func(t *testing.T, pool *pgxpool.Pool, issue string, _ record.ObligationRef) {
			if _, err := pool.Exec(t.Context(), `create function refuse_clearing() returns trigger language plpgsql as $$
				begin raise exception 'the test refuses to clear the start error of %', old.issue; end $$`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(t.Context(), `create trigger refuse_clearing before delete on core_start_errors
				for each row when (old.issue = '`+issue+`') execute function refuse_clearing()`); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			failing, owed := refusedCheckerAtStep2(t, pool)
			other, refused := refusedCheckerOn(t, pool, otherStepRoot(t, pool, "LEGION-210", 43, phase.Implementing), "impl-2")
			tc.fail(t, pool, failing.Key, owed)
			var logged bytes.Buffer
			engine := deploymentEngine()
			engine.log = slog.New(slog.NewJSONHandler(&logged, nil))

			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			assertRefusedStartHandedBack(t, pool, engine, other.Key, refused, other.Generation)
			if starts := roleStartsOf(t, pool, failing.Key, "checker"); len(starts) != 0 {
				t.Fatalf("the checker's starts of %s = %+v, want none: its failed hand-back's writes roll back with it", failing.Key, starts)
			}
			if errors := startErrorsOf(t, pool, failing.Key); !slices.Equal(errors, []string{checkerRefused}) {
				t.Fatalf("the start errors of %s = %q, want its refusal alone, still standing", failing.Key, errors)
			}
			var lines []map[string]any
			for line := range strings.Lines(logged.String()) {
				var entry map[string]any
				if err := json.Unmarshal([]byte(line), &entry); err != nil {
					t.Fatalf("decode the engine's log line %q: %v", line, err)
				}
				if entry["level"] == "ERROR" {
					lines = append(lines, entry)
				}
			}
			if len(lines) != 1 || lines[0]["issue"] != failing.Key || !strings.Contains(fmt.Sprint(lines[0]["error"]), tc.says) {
				t.Fatalf("the engine's ERROR lines = %v, want one naming %s and %q", lines, failing.Key, tc.says)
			}
		})
	}
}

// A start the engine refused because the deployment no longer defined the step's role starts once
// the owner's version of the plan defines that role (design row 2). LEGION-208 runs the owner's
// `implementer checker`, taken under a deployment that defined the checker; under one that does
// not, the implementer's completion moves task a to step 2 and refuses the checker's start. The
// owner's version that runs step 2 as the tester instead is refused, as is every change of a
// running task beyond its text: its step's role is named in the start the core owes. The owner's
// version that keeps task a as it was and defines checker as a role of the plan is taken, though
// task a runs, since no agent works the step whose start was refused; it starts the checker once,
// on the refused start's own obligation.
//
// The fault it catches is that version refused while task a runs (compareVersion's
// plan.RunningChange, which reads the new role definition as a change of the running task), or
// taken and starting nothing (afterVersion without the hand-back of refused starts).
func TestARefusedStartOfALostRoleStartsOnceAVersionDefinesTheRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Admitted)
	checked := givenTask(t, "Build the widget, then check it.", "implementer", "checker")
	mustTake(t, "version 1", applyFacts(t, pool, deploymentEngine())(planID(root.Key, root.Generation, 1),
		ownersPlan(t, root.Key, root.Generation, 1, checked)))
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	assertStartRefused(t, pool, engine, root.Key, "checker", 2, checkerRefused)
	refused := *coreObligationControllerNotices(t, pool, root.Key)[0].Obligation
	apply := applyFacts(t, pool, engine)

	renamed := apply(planID(root.Key, root.Generation, 2), ownersPlan(t, root.Key, root.Generation, 2,
		givenTask(t, "Build the widget, then check it.", "implementer", "tester")))
	if renamed.Refusal == nil || renamed.Refusal.Code != "PLAN_REFUSED" {
		t.Fatalf("the version that runs step 2 of the running task a as the tester = %+v, want PLAN_REFUSED", renamed.Refusal)
	}
	if starts := append(roleStartsOf(t, pool, root.Key, "checker"), roleStartsOf(t, pool, root.Key, claim.RoleTester)...); len(starts) != 0 {
		t.Fatalf("the refused version started %+v, want nothing", starts)
	}

	defined := ownersPlan(t, root.Key, root.Generation, 3, checked)
	defined.Plan.Roles = []plan.PlanRole{{Name: "checker", Type: plan.TypeTesting, Prompt: "# Checker\n\nCheck the change."}}
	mustTake(t, "the version that defines the checker", apply(planID(root.Key, root.Generation, 3), defined))

	assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
}

func TestEditingAStoppedStepDoesNotKeepAnOweForItsOldRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", applyFacts(t, pool, deploymentEngine())(planID(key, gen, 1),
		ownersPlan(t, key, gen, 1, givenTask(t, "Build and check.", "implementer", "checker"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReports(t, pool, engine, key, claim.RoleImplementer, "built", "impl-1")
	assertStartRefused(t, pool, engine, key, "checker", 2, checkerRefused)
	refused := *coreObligationControllerNotices(t, pool, key)[0].Obligation
	apply := applyFacts(t, pool, engine)
	mustTake(t, "stop", apply("stop", ownersStop(t, root, "a")))
	mustTake(t, "version 2", apply(planID(key, gen, 2),
		ownersPlan(t, key, gen, 2, givenTask(t, "Build and test.", "implementer", "tester+reviewer"))))
	stepReports(t, pool, engine, key, claim.RoleImplementer, "built again", "impl-2")

	s := committedCoreState(t, pool, engine, key)
	if s.Generation != int64(gen) || len(s.Tasks) != 1 || s.Tasks[0].ID != "a" ||
		s.Tasks[0].At != 2 || s.Tasks[0].Line[1].Role != "tester" || !s.Tasks[0].Line[2].Together {
		t.Fatalf("replacement did not reach a/2 in the same generation: gen = %d, tasks = %+v", s.Generation, s.Tasks)
	}
	var live bool
	if err := pool.QueryRow(t.Context(), `select exists (
		select 1 from core_live_obligations where issue = $1 and subject = $2 and episode = $3 and generation = $4
	)`, key, refused.Subject, refused.Episode, gen).Scan(&live); err != nil {
		t.Fatal(err)
	}
	if live {
		t.Fatalf("old checker start %s remains open at generation %d, after tester replaced that place; loaded owes = %+v",
			refused.Subject, gen, s.Owed)
	}
}

func TestTheFirstCoreApplyRetiresAnUnrunOweFromAnOlderPlan(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	mustTake(t, "version 1", applyFacts(t, pool, deploymentEngine())(planID(key, gen, 1),
		ownersPlan(t, key, gen, 1, givenTask(t, "Build and check.", "implementer", "checker"))))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stepReports(t, pool, engine, key, claim.RoleImplementer, "built", "impl-1")
	assertStartRefused(t, pool, engine, key, "checker", 2, checkerRefused)
	refused := *coreObligationControllerNotices(t, pool, key)[0].Obligation

	// Store the result of the old stop and replacement without letting this release's
	// stop or replan path clean the older start first.
	tag, err := pool.Exec(t.Context(), `update plan_steps set role = 'tester', agent = 'tester', agent_key = 'tester'
		where issue = $1 and generation = $2 and task = 'a' and position = 2 and role = 'checker'`, key, gen)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("replace checker step: rows = %d, err = %v", tag.RowsAffected(), err)
	}
	before := committedCoreState(t, pool, engine, key)
	if len(before.Owed) != 1 || int64(before.Owed[0].Effect) != refused.Episode || before.Tasks[0].Line[1].Role != "tester" {
		t.Fatalf("upgrade fixture did not retain the checker owe beside its replacement: tasks = %+v, owes = %+v", before.Tasks, before.Owed)
	}
	writes := stepWrites(t, pool, key)
	if len(writes) == 0 {
		t.Fatal("the upgrade fixture has no Dispatch step history")
	}
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		return engine.coreEvents.SettleStart(ctx, tx, key, "upgrade-load", "a", stepPlace(2), 99, "tester")
	})
	after := committedCoreState(t, pool, engine, key)
	if len(after.Owed) != 0 || after.Generation != int64(gen) ||
		!reflect.DeepEqual(after.Tasks, before.Tasks) || !reflect.DeepEqual(after.OpenRuns, before.OpenRuns) {
		t.Fatalf("after upgrade load, want the same task standing without the obsolete owe: tasks = %+v, owes = %+v", after.Tasks, after.Owed)
	}
	var kept, failure, delivery bool
	if err := pool.QueryRow(t.Context(), `select
		exists (select 1 from core_effects where core = 'workflow' and subject = $1 and id = $2),
		exists (select 1 from core_start_errors where issue = $1 and owed_effect = $2 and generation = $3),
		exists (select 1 from core_events where core = 'workflow' and subject = $1 and key = $4)`,
		key, refused.Episode, gen, fmt.Sprintf("delivered:%d", refused.Episode)).Scan(&kept, &failure, &delivery); err != nil {
		t.Fatal(err)
	}
	if kept || failure || delivery {
		t.Fatalf("obsolete start %d: kept effect = %t, pending error = %t, delivery event = %t", refused.Episode, kept, failure, delivery)
	}
	if got := stepWrites(t, pool, key); !reflect.DeepEqual(got, writes) {
		t.Fatalf("upgrade load changed the Dispatch step history: before = %+v, after = %+v", writes, got)
	}
	if starts := coreObligationControllerNotices(t, pool, key); len(starts) != 1 || *starts[0].Obligation != refused {
		t.Fatalf("upgrade load rewrote the historical start notice: %+v", starts)
	}
}

// A boot under a deployment that still does not define the role of a step whose start the engine
// refused stops the task, as the boot stops every task with a step of a lost role still to run
// (stopLostRoles): task a stands stopped at step 2 naming the checker, the issue is held for the
// stopped task, the owner is told once, in a task-stopped notice that names the checker, and no
// checker starts. A second such boot tells nothing more. A later boot under a deployment that
// defines the checker again starts nothing either: a stopped task starts again at a person's todo
// or at the owner's version (keepLostStop, stopsEnded), never at a boot.
//
// It holds before the hand-back of refused starts and after it. Its last boot is the control that
// the hand-back starts no task the boot stopped (its fault: a hand-back that reads no task state,
// under which that boot hands the stopped task's start to the engine, which fails the boot).
func TestABootThatStillLacksTheRoleStopsATaskWhoseStartWasRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root, _ := refusedCheckerAtStep2(t, pool)
	const why = "step 2 names the role checker, which the deployment no longer defines"

	for boot := int64(1); boot <= 2; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why || task.Place != stepPlace(2) {
			t.Fatalf("task a after boot %d = %s (%q) at %+v, want stopped at step 2 with %q", boot, task.State, task.StoppedReason, task.Place, why)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !record.HeldFor(issue, record.HoldTaskStopped) {
			t.Fatalf("%s after boot %d stands in %s with hold %+v, want held for its stopped task", root.Key, boot, issue.Phase, issue.Hold)
		}
		stopped := noticesOf(t, pool, root.Key, "task-stopped")
		if len(stopped) != 1 || stopped[0].Role != deploymentChecker || stopped[0].Reason != "task a of LEGION-208 was stopped: "+why {
			t.Fatalf("the task-stopped notices after boot %d = %+v, want exactly one, the checker's, with the reason", boot, stopped)
		}
		if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 1 || notices[0].Reason != checkerRefused {
			t.Fatalf("the controller notices after boot %d = %+v, want the refusal alone", boot, notices)
		}
	}

	rebooted(t, pool)
	applyRefusingNothing(t, pool, deploymentEngine(), intake.DaemonBooted{Boot: 3})
	if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != 0 {
		t.Fatalf("the boot that defines the checker again started it %+v, want none: task a stays stopped", starts)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped {
		t.Fatalf("task a after the boot that defines the checker again = %s, want stopped", task.State)
	}
}

// A move back out of merging onto a step whose role the deployment no longer defines stops the
// task where it stands, naming that step, and ends the open retro beside the merge of its run as
// any move back out of merging ends it (endRetroBesideMerge): stopped, with the cause return.
// LEGION-208 walks `implementer checker reviewer` under a deployment that defines the checker, on
// the line of the retro beside the merge (its run starts in this release), into merging, which
// starts the merger and opens the retro beside it. Under a deployment that no longer defines the
// checker, the merger's move back to step 2, the checker's, starts no checker: task a stops at its
// merge naming step 2 and the checker, the issue is held from merging for the stopped task, and
// the run's retro beside the merge is ended stopped by the return.
//
// The fault it catches is a lost-role stop on that move that leaves the retro beside the merge
// open, though the merger sent the work back (its control: transition's lost-role stop without
// endRetroBesideMerge, under which the run's retro is still open after the stop).
func TestAMoveBackOutOfMergingOntoALostStepEndsTheRetroBesideTheMergeAsAReturn(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	defined := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(deploymentChecker), "reviewer")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and role = $2", root.Key, string(deploymentChecker)); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	move(t, pool, defined, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, defined, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, defined, root.Key, phase.Step, stepPlace(2))
	move(t, pool, defined, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, defined, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, defined, root.Key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if row, found := runRetroOf(t, pool, root.Key, root.Generation); !found || !row.open() {
		t.Fatalf("the run_retros row of %s in merging = %+v (found %t), want the retro beside the merge open", root.Key, row, found)
	}
	checkers := len(roleStartsOf(t, pool, root.Key, deploymentChecker))

	engine := lostChecker()
	move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})

	if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != checkers {
		t.Fatalf("the merger's move back started the checker %+v, want no new start: the deployment no longer defines it", starts[checkers:])
	}
	const why = "step 2 names the role checker, which the deployment no longer defines"
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why ||
		task.Place != (record.TaskPlace{Kind: record.PlaceMerge}) {
		t.Fatalf("task a after the move back = %s (%q) at %+v, want stopped at its merge with %q", task.State, task.StoppedReason, task.Place, why)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !record.HeldFor(issue, record.HoldTaskStopped) || issue.Hold.From != phase.Merging {
		t.Fatalf("%s after the move back stands in %s with hold %+v, want held from merging for its stopped task", root.Key, issue.Phase, issue.Hold)
	}
	row, found := runRetroOf(t, pool, root.Key, root.Generation)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row of %s after the move back = %+v (found %t), want its retro beside the merge ended stopped by %q", root.Key, row, found, record.RetroEndReturn)
	}
}

// A boot under a deployment that no longer defines the role of a step its task still has to run, a
// role the plan in force does not define either, stops that task: the checker running at step 2 is
// stopped (step_stop), the task stops naming it, and the owner is told once. A task whose steps the
// deployment all defines is left alone.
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

// A boot under a deployment that no longer defines the role of a step stops a task that a failed
// claim holds at that step (record.TaskHeld), as it stops a running one: a held task still has
// its step to run (Walk.lostStep). LEGION-208 stands at step 2 of `implementer checker`, and the
// checker's claim fails under a deployment that defines it, which holds task a at step 2. After
// the boot under a deployment that does not define the checker, task a is stopped naming step 2
// and the checker, with no hold reason left, the issue is held from step for the stopped task, and
// the owner is told once. A person's todo then starts no checker, and the task stays stopped.
//
// The fault it catches is a boot that passes over a held task at a lost step, so the todo's retry
// starts the lost role (its control: lostStep answering false for a held task, under which task a
// is still held after the boot).
func TestABootStopsATaskAFailedClaimHoldsAtAStepWhoseRoleTheDeploymentLost(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root := checkerAtStep2(t, pool)
	heldByFailure(t, pool, deploymentEngine(), root.Key, deploymentChecker, "")
	assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")

	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	const why = "step 2 names the role checker, which the deployment no longer defines"
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why || task.HoldReason != "" || task.Place != stepPlace(2) {
		t.Fatalf("task a after the boot = %s (%q, hold reason %q) at %+v, want stopped at step 2 with %q and no hold reason",
			task.State, task.StoppedReason, task.HoldReason, task.Place, why)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !record.HeldFor(issue, record.HoldTaskStopped) || issue.Hold.From != phase.Step {
		t.Fatalf("%s after the boot stands in %s with hold %+v, want held from step for its stopped task", root.Key, issue.Phase, issue.Hold)
	}
	if roles := rolesOf(noticesOf(t, pool, root.Key, "task-stopped")); len(roles) != 1 || roles[0] != deploymentChecker {
		t.Fatalf("the task-stopped notices name %v, want the checker once", roles)
	}

	if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
		t.Fatalf("the todo was refused: %+v", result.Refusal)
	}
	if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != 0 {
		t.Fatalf("the todo started the checker %+v, want none: the deployment no longer defines it", starts)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a after the todo = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
}

// A boot passes over a parent that waits on its open children while its task still has a step of
// a role the deployment no longer defines to run: no hold is from awaiting_children, so the stop
// cannot stand there (stopRefusal), and the boot applies. LEGION-208 waits holding the start of
// reviewing at step 2 of `implementer reviewer checker` under a deployment that defines the
// checker, and boots under one that does not: after the boot it still waits in awaiting_children
// holding that start, its task running at step 2, and nothing is stopped or told. The move onto
// the checker's step starts no checker (TestAStepWhoseRoleOrModelTheDeploymentLostStartsNothingAndTellsTheController).
func TestABootPassesOverAParentThatWaitsOnItsChildren(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	waiting := waitsOnItsChild(t, pool, deploymentEngine(), "implementer", "reviewer", string(deploymentChecker))

	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	assertWalksAt(t, pool, engine, waiting.Key, phase.AwaitingChildren, stepPlace(2))
	if issue := issueOf(t, pool, engine, waiting.Key); issue.ChildrenWait == nil || issue.ChildrenWait.Start != phase.Reviewing {
		t.Fatalf("%s after the boot holds %+v, want the start of reviewing", waiting.Key, issue.ChildrenWait)
	}
	if stopped := noticesOf(t, pool, waiting.Key, "task-stopped"); len(stopped) != 0 {
		t.Fatalf("the boot told the task-stopped notices %+v, want none", stopped)
	}
	if stops := superviseRowsOf(t, pool, waiting.Key, "step_stop"); len(stops) != 0 {
		t.Fatalf("the boot queued the step stops %+v, want none", stops)
	}
}

// A return out of awaiting_children onto a step whose role the deployment no longer defines starts
// no role and stops the task at that step, naming it. LEGION-208 waits holding the start of
// reviewing at step 3 of `implementer checker reviewer`, and its return on an open pull request
// lands on the first step after the implementer's: step 2, the checker's, which the deployment no
// longer defines. Nobody is started, the task stops at step 2 naming the checker, the issue is held
// from step for the stopped task with its wait gone, and the owner is told once, in a task-stopped
// notice that names the checker at step.
func TestAReturnOntoAStepWhoseRoleTheDeploymentLostStopsTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
	})

	returnsFromChildren(t, pool, engine, cwParent)

	for _, role := range []claim.Role{claim.RoleImplementer, deploymentChecker, claim.RoleTester, claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, cwParent, role); len(starts) != 0 {
			t.Fatalf("the return started the %s %+v, want nobody: the deployment no longer defines the checker", role, starts)
		}
	}
	const why = "step 2 names the role checker, which the deployment no longer defines"
	if task := taskOf(t, pool, engine, cwParent); task.State != record.TaskStopped || task.StoppedReason != why || task.Place != stepPlace(2) {
		t.Fatalf("task a after the return = %s (%q) at %+v, want stopped at step 2 with %q", task.State, task.StoppedReason, task.Place, why)
	}
	want := &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	if issue := issueOf(t, pool, engine, cwParent); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, want) || issue.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s with hold %+v, holding %+v, want held %+v holding no start", cwParent, issue.Phase, issue.Hold, issue.ChildrenWait, want)
	}
	stopped := noticesOf(t, pool, cwParent, "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != deploymentChecker || stopped[0].Phase != phase.Step || stopped[0].Reason != "task a of LEGION-208 was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the checker's at step, with the reason", stopped)
	}
}

// A return out of awaiting_children onto a step whose role the deployment no longer defines writes
// the status of step before it stops the task there, as every return writes the status of the
// phase it takes the issue to, and the hold keeps that status, since held has none of its own.
// LEGION-208 waits as in TestAReturnOntoAStepWhoseRoleTheDeploymentLostStopsTheTask, but its record
// shows todo, not in_progress, the status of both awaiting_children and step, so the return has a
// status to write: in_progress over todo, once, and the issue held from step shows in_progress.
func TestAReturnOntoAStepWhoseRoleTheDeploymentLostWritesTheStatusOfStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
	})
	if _, err := pool.Exec(t.Context(), "update issues set status = 'todo', dispatch_status = 'todo' where key = $1", cwParent); err != nil {
		t.Fatalf("record %s showing todo: %v", cwParent, err)
	}

	returnsFromChildren(t, pool, engine, cwParent)

	if got, want := statusWrites(t, pool, cwParent), []record.StatusWrite{record.OrdinaryStatusWrite(PhaseStatus(phase.Step), "todo", "")}; !slices.Equal(got, want) {
		t.Fatalf("the return's status writes = %+v, want %+v: the status of step over the todo the record shows", got, want)
	}
	want := &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	if issue := issueOf(t, pool, engine, cwParent); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, want) || issue.Status != PhaseStatus(phase.Step) {
		t.Fatalf("%s after the return stands in %s with hold %+v and status %q, want held %+v with %q", cwParent, issue.Phase, issue.Hold, issue.Status, want, PhaseStatus(phase.Step))
	}
}

// The owner's stop_task of a task at a step of a role the deployment defines names that role, the
// one the plan gives the step (record.RunningStep.Role), where the phase step names none: at step 2 of
// `implementer checker`, the issue is held from step, the checker's process is stopped
// (step_stop), and the task-stopped notice names the checker.
func TestAnOwnersStopAtADeploymentStepNamesItsRole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := checkerAtStep2(t, pool)
	stop := ownersStop(t, root, "a")

	if result := applyFacts(t, pool, engine)("stop", stop); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}

	want := &record.Hold{From: phase.Step, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, want) {
		t.Fatalf("%s stands in %s with hold %+v, want held %+v", root.Key, issue.Phase, issue.Hold, want)
	}
	if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != deploymentChecker || stops[0].Reason != stopsBy {
		t.Fatalf("the step stops = %+v, want one of the checker naming why", stops)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != deploymentChecker || stopped[0].Phase != phase.Step || stopped[0].StoppedBy != stop.By ||
		stopped[0].Reason != stopsBy+", the architect "+string(stop.By) {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the checker's at step, stopped by %s", stopped, stop.By)
	}
}

// A child the waiting line starts whose first step names a role the deployment no longer defines
// starts nothing: the move into that step stops its task where it stands, at admitted, naming the
// step, and holds the child. So the architect above it is told no start (ChildStartedNotice), and
// the owner is told once, in the task-stopped notice that names the checker.
func TestAChildWhoseFirstStepsRoleTheDeploymentLostIsToldNoStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	recordedAt(t, pool, "LEGION-208", "LEGION-208")
	recordedAt(t, pool, "LEGION-209", "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-209", 1, string(deploymentChecker), "implementer")

	firstStep(t, pool, engine, "LEGION-209")

	if started := noticesOf(t, pool, "LEGION-209", "child-status"); len(started) != 0 {
		t.Fatalf("the child-status notices of LEGION-209 = %+v, want none: its task stopped before its first step", started)
	}
	want := &record.Hold{From: phase.Admitted, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	if child := issueOf(t, pool, engine, "LEGION-209"); child.Phase != phase.Held || !reflect.DeepEqual(child.Hold, want) {
		t.Fatalf("LEGION-209 stands in %s with hold %+v, want held %+v", child.Phase, child.Hold, want)
	}
	const why = "step 1 names the role checker, which the deployment no longer defines"
	stopped := noticesOf(t, pool, "LEGION-209", "task-stopped")
	if len(stopped) != 1 || stopped[0].Role != deploymentChecker || stopped[0].Reason != "task a of LEGION-209 was stopped: "+why {
		t.Fatalf("the task-stopped notices = %+v, want exactly one, the checker's, with the reason", stopped)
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
			if issue.Phase != phase.Held || issue.Hold == nil || !reflect.DeepEqual(issue.Hold, held.Hold) {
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

// An engine whose configuration sets no deployment holds Legion's own roles (New), and both
// readers of the deployment that write a step's type read them there: the project's default steps
// (defaultRows, through planSteps) and an owner's plan `implementer tester` (writeVersion, through
// givenRows) each store every step with the type of its role, and each run walks to the tester,
// which starts at the implementer's completion, with no task stopped. The walk never reads one of
// Legion's own roles as lost, whatever the deployment holds (lostRole), so the stored types are
// what show the deployment the engine holds.
func TestAConfigWithoutADeploymentStartsLegionsRoles(t *testing.T) {
	t.Parallel()
	// noDeployment is an engine built as the daemon builds one whose configuration names no
	// deployment: New, with no Config.Deployment.
	noDeployment := func() *Engine {
		return New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour,
			ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return stepClock }}, nil, testCore)
	}
	// testerRuns fails unless the implementer's completion of key started the tester once, the
	// issue's one task runs, and no task stopped.
	testerRuns := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		if starts := roleStartsOf(t, pool, key, claim.RoleTester); len(starts) != 1 {
			t.Fatalf("the tester's starts = %+v, want one", starts)
		}
		if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
			t.Fatalf("task %s is %s (%q), want running", task.Task, task.State, task.StoppedReason)
		}
		if stopped := noticesOf(t, pool, key, "task-stopped"); len(stopped) != 0 {
			t.Fatalf("task-stopped notices %+v, want none", stopped)
		}
	}

	t.Run("the project's default steps", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noDeployment()
		root := stepRoot(t, pool, phase.Admitted)

		firstStep(t, pool, engine, root.Key)

		if got := stepsOfTask(planStandingOf(t, pool, engine, root.Key, root.Generation).plan, plan.DefaultTask); !reflect.DeepEqual(got, todaysStoredSteps) {
			t.Fatalf("the stored default steps = %v, want Legion's own roles with theirs, %v", got, todaysStoredSteps)
		}
		stepReports(t, pool, engine, root.Key, claim.RolePlanner, "planned", "plan-1")
		stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
		testerRuns(t, pool, engine, root.Key)
	})

	t.Run("a given plan", func(t *testing.T) {
		pool := migratedPool(t)
		engine := noDeployment()
		root := stepRoot(t, pool, phase.Admitted)
		mustTake(t, "version 1", applyFacts(t, pool, engine)(planID(root.Key, root.Generation, 1),
			ownersPlan(t, root.Key, root.Generation, 1, givenTask(t, "Build the widget.", "implementer", "tester"))))

		firstStep(t, pool, engine, root.Key)

		want := []string{"implementer/implementation", "tester/testing"}
		if got := stepsOfTask(planStandingOf(t, pool, engine, root.Key, root.Generation).plan, "a"); !reflect.DeepEqual(got, want) {
			t.Fatalf("the stored steps of the owner's task = %v, want Legion's own roles with theirs, %v", got, want)
		}
		stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
		testerRuns(t, pool, engine, root.Key)
	})
}

// A completion that arrives after an event moved the issue on to a step of a role the deployment
// defines is the first report of a run that event ended, as before any other step: in `implementer
// reviewer checker`, the approving review moves the task from the reviewer's step 2 to the checker's
// step 3 before the reviewer completes, and the reviewer's completion is taken onto its row and
// moves nothing: the task stays at step 3, the checker running.
func TestALateCompletionBeforeADeploymentStepIsTakenAndMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "checker")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and role = 'checker'", root.Key); err != nil {
		t.Fatalf("store the type of checker: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	reviewer := seedPhaseWorker(t, pool, root.Key, claim.RoleReviewer, "")
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))

	result := complete(t, pool, engine, "reviewer-late", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleReviewer,
		Claim: reviewer, Summary: "Approved.", Commit: stepHead, HandoffRecord: "review-1", HandoffVersion: 1})

	if result.Refusal != nil {
		t.Fatalf("the reviewer's late completion = %+v, want it taken", result.Refusal)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.HandoffRecord != "review-1" {
		t.Fatalf("the reviewer's row = %+v, want the taken report recorded on it", row)
	}
	if got := stepRoleOf(t, pool, engine, root.Key); got != "checker" {
		t.Fatalf("after the reviewer's late completion the running role = %q, want checker", got)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
}

// An architect's retry of a stored checker hold (heldByFailure) restarts the checker and puts
// the issue back at step. The operator's retry of a running checker resends its entry 1. A retry
// of a role that works no step of the issue is refused. A person's todo on a root whose stopped
// task starts with the critic restarts the critic at step 1.
func TestARetryOfADeploymentStepRestartsItsRole(t *testing.T) {
	t.Parallel()
	t.Run("the retry of a hold from step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := checkerAtStep2(t, pool)
		heldByFailure(t, pool, engine, root.Key, "checker", "")

		applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "try again"})

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 || starts[0].Phase != phase.Step {
			t.Fatalf("the checker's starts after the retry = %+v, want one, of step", starts)
		}
	})

	t.Run("the operator's retry", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := checkerAtStep2(t, pool)
		seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, wakeTokenOf(t, root.Key, "checker"),
			record.RunEntry{Entry: 1}, stepClock, true)

		applyRefusingNothing(t, pool, engine, intake.RestartPhase{Issue: root.Key, Role: "checker"})
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 || starts[0].Entry != 1 || !starts[0].ResendEntry {
			t.Fatalf("the checker's starts after its retry = %+v, want entry 1 re-sent", starts)
		}
		result := applyFacts(t, pool, engine)("restart-linter", intake.RestartPhase{Issue: root.Key, Role: "linter"})
		if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
			t.Fatalf("the restart of the linter = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
		}
	})

	t.Run("a todo on a task stopped at its critic's first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"critic": "review"}, "critic", "implementer")
		if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
			t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
		}

		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(1))
		if starts := roleStartsOf(t, pool, root.Key, "critic"); len(starts) != 1 {
			t.Fatalf("the critic's starts after the todo = %+v, want one", starts)
		}
	})
}

// Each notice of a step of a role the deployment defines names that role: the failed claim of the
// checker that runs the issue's step holds nothing (worker_lost), and its worker-died notice
// names the checker. The held notice for an issue held from step (HeldNotice) names its running
// role, and the checker's pass writes one phase-finished notice naming the checker.
func TestAHeldStepOfTheDeploymentNamesItsRole(t *testing.T) {
	t.Parallel()
	t.Run("the checker's failed claim", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

		applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: root.Key, Role: "checker", Reason: "the pane died"})

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Step || issue.Hold != nil {
			t.Fatalf("%s stands in %s with hold %+v, want step with no hold: a failed claim holds nothing", root.Key, issue.Phase, issue.Hold)
		}
		if roles := rolesOf(noticesOf(t, pool, root.Key, "worker-died")); len(roles) != 1 || roles[0] != "checker" {
			t.Fatalf("the worker-died notices name %v, want the checker once", roles)
		}
	})

	t.Run("HeldNotice", func(t *testing.T) {
		pool := migratedPool(t)
		issue := standAtStep(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
			Tree: "LEGION-208", Project: "LEGION", Title: "root", Generation: 1, Status: "in_progress", Rank: "U"}, true)
		var got record.Notice
		seedRecord(t, pool, func(tx pgx.Tx) error {
			var err error
			got, err = HeldNotice(t.Context(), record.NewStore(), tx, issue)
			return err
		})
		if got.Role != "checker" || got.Phase != phase.Step {
			t.Fatalf("HeldNotice of an issue held from step = %+v, want the checker's, of step", got)
		}
	})

	t.Run("the checker's pass", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

		stepVerdict(t, pool, engine, root.Key, "checker", "pass", "Checked.")

		if roles := rolesOf(noticesOf(t, pool, root.Key, "phase-finished")); len(roles) != 1 || roles[0] != "checker" {
			t.Fatalf("the phase-finished notices name %v, want the checker once", roles)
		}
	})
}

// A move back that names returnTo goes to the place it names, judged by the one judge
// of a named place the fail path uses (returnStep): in `implementer checker linter
// acceptance:owner` at accepting, the owner's move to step with returnTo 2 starts the checker, and
// with returnTo 3 the linter; a to that is not the phase the named step runs as is refused, and so
// is returnTo 4, the step that moves back, with the judge's own sentence; a refused move moves
// nothing.
func TestABackwardMoveNamesItsPlaceWithReturnTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		to       phase.Phase
		returnTo int
		starts   claim.Role
		refusal  string
	}{
		{"to step, returnTo 2", phase.Step, 2, "checker", ""},
		{"to step, returnTo 3", phase.Step, 3, "linter", ""},
		{"to implementing, returnTo 2", phase.Implementing, 2, "",
			"returnTo 2 names step 2 (checker) of task a, which runs as step, and to names implementing; this move changed nothing."},
		{"to step, returnTo 4", phase.Step, 4, "",
			"returnTo is 4, and step 4 (acceptance) of task a of LEGION-208 is not before step 4 (acceptance), the step that moves back; " +
				"send the move again naming an earlier step, or without returnTo; nothing was recorded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, phase.Accepting)
			seedStepsAt(t, pool, root.Key, root.Generation, 4, map[string]string{"checker": "testing", "linter": "testing"},
				"implementer", "checker", "linter", "acceptance:owner")

			moveBack := rootsMoveBack(t, pool, engine, root.Key, tc.to, "the check missed a case")
			moveBack.ReturnTo = tc.returnTo
			result := applyFacts(t, pool, engine)("move-back", moveBack)

			if tc.refusal != "" {
				if result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || result.Refusal.Message != tc.refusal {
					t.Fatalf("the move = %+v, want BACKWARD_REFUSED %q", result.Refusal, tc.refusal)
				}
				assertWalksAt(t, pool, engine, root.Key, phase.Accepting, stepPlace(4))
				return
			}
			if result.Refusal != nil {
				t.Fatalf("the move to step %d was refused: %+v", tc.returnTo, result.Refusal)
			}
			assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(tc.returnTo))
			if starts := roleStartsOf(t, pool, root.Key, tc.starts); len(starts) != 1 {
				t.Fatalf("the %s's starts = %+v, want one", tc.starts, starts)
			}
		})
	}
}

// A role the deployment defines moves its own task back: the checker at step 2 of `implementer
// checker` asks to go back to implementing, and the task goes to step 1 and starts the implementer.
func TestADeploymentRoleMovesItsTaskBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := checkerAtStep2(t, pool)

	if result := applyFacts(t, pool, engine)("checker-back", intake.BackwardMove{Issue: root.Key, Requester: "checker", To: phase.Implementing,
		Reason: "the build is broken"}); result.Refusal != nil {
		t.Fatalf("the checker's move back was refused: %+v", result.Refusal)
	}

	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 1 {
		t.Fatalf("the implementer's starts = %+v, want one", starts)
	}
}

// A move back of one task of several reads the role of that task's own step. Tasks a and b run at
// steps of roles the deployment defines, and c, which needs both, waits: a at its critic's step 2,
// and b, `implementer checker linter audit`, at its audit's step 4, so the copy of the issue read
// for b stands at step, where a's critic runs too. The audit's move of b back to step, which two
// earlier steps of b run as, is refused naming the audit alone as the role that names one with
// returnTo, and the critic's move of b back to implementing is refused, b's step being the
// audit's. The copy read for b stands in b's own phase and not in the one the issue derives: with a
// at its implementer's step, so that the issue stands in implementing, the checker's move of b
// back from its step 2 is taken, and b stands at its implementer's step 1.
//
// The fault it catches is a refusal that reads the role of each running step in the phase of b's
// copy, a's among them (its control: backwardRefusal reading issue.RolesAt(issue.Phase)), under
// which the refusal names the critic and the audit, and the critic's move of b is taken.
func TestABackwardMoveOfOneTaskReadsTheRoleOfItsOwnStep(t *testing.T) {
	t.Parallel()
	running := func(id string, steps []string, agents []claim.Agent, at int) planTask {
		return planTask{id: id, steps: steps, agents: agents, state: record.TaskRunning, place: stepPlace(at)}
	}
	aCritic := running("a", []string{"implementer", "critic"}, []claim.Agent{"implementer", "critic"}, 2)
	aImplementing := running("a", []string{"implementer", "critic"}, []claim.Agent{"implementer", "critic"}, 1)
	bAudit := running("b", []string{"implementer", "checker", "linter", "audit"}, []claim.Agent{"implementer-2", "checker", "linter", "audit"}, 4)
	bChecker := running("b", []string{"implementer", "checker"}, []claim.Agent{"implementer-2", "checker"}, 2)
	for _, tc := range []struct {
		name    string
		at      phase.Phase
		a, b    planTask
		by      claim.Role
		to      phase.Phase
		refused string
		place   record.TaskPlace
	}{
		{name: "the two-step refusal names b's role", at: phase.Step, a: aCritic, b: bAudit, by: "audit", to: phase.Step, place: stepPlace(4),
			refused: "task b of LEGION-208 has more than one earlier step that runs as step; the two nearest are 2 (checker) and 3 (linter), " +
				"so a move back to step does not say which one the task returns to; this move changed nothing. A move back from step names " +
				"the place with request_backward_move and returnTo, sent by the audit."},
		{name: "a's role does not move b", at: phase.Step, a: aCritic, b: bAudit, by: "critic", to: phase.Implementing, place: stepPlace(4),
			refused: "a backward move is the role running the issue's phase: step of LEGION-208 is the audit's, so the critic's move to implementing changed nothing"},
		{name: "b's checker moves b while a stands in implementing", at: phase.Implementing, a: aImplementing, b: bChecker, by: "checker",
			to: phase.Implementing, place: stepPlace(1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := deploymentEngine()
			root := stepRoot(t, pool, tc.at)
			seedTasks(t, pool, root.Key, root.Generation, tc.a, tc.b,
				planTask{id: "c", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-3"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			for _, task := range []struct {
				id, head string
				number   int
			}{{"a", "head-a", 44}, {"b", "head-b", 45}} {
				own := "legion/LEGION-208." + task.id
				seedTaskBranch(t, pool, root.Key, task.id, own)
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: task.number,
					Branch: own, HeadSHA: task.head, Failing: []string{}})
			}

			result := applyFacts(t, pool, engine)("move-back-of-b", intake.BackwardMove{Issue: root.Key, Requester: tc.by, To: tc.to,
				Reason: "the check missed a case", Task: "b"})
			switch {
			case tc.refused == "" && result.Refusal != nil:
				t.Fatalf("the %s's move of b to %s was refused: %+v", tc.by, tc.to, result.Refusal)
			case tc.refused != "" && (result.Refusal == nil || result.Refusal.Code != "BACKWARD_REFUSED" || result.Refusal.Message != tc.refused):
				t.Fatalf("the %s's move of b to %s = %+v, want BACKWARD_REFUSED %q", tc.by, tc.to, result.Refusal, tc.refused)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskRunning, tc.a.place)
			assertTask(t, tasks, "b", record.TaskRunning, tc.place)
		})
	}
}

// A close reaches every claim its issue may hold, the claim of a role the deployment defines
// among them, read from the roles the issue's phases rows name. A merge stands the issue in
// verifying and retires nobody (TestAMergedChildWaitsInVerifyingAndRetiresNobody), so each close
// below comes after the merge: a merged child's close on its checks retires the checker's claim
// with the six; a person's done of a merged child whose production check is still to open retires
// it with the six but the tester, whose claim that check spares; a child moved to backlog suspends
// it; and a root's close, a person's done after its merge, suspends it as its tree lingers.
func TestAClosedIssueReachesItsDeploymentRolesClaim(t *testing.T) {
	t.Parallel()
	merged := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"}
	t.Run("a merged child", func(t *testing.T) {
		pool := migratedPool(t)
		engine := closingTree(t, pool, "")
		applyRefusingNothing(t, pool, engine, merged)
		readPassing(t, applyFacts(t, pool, engine), "LEGION-209")
		wantEachRole(t, superviseRequests(t, pool, "issue_close"), "LEGION-209", "")
	})
	t.Run("a merged child with a production check", func(t *testing.T) {
		pool := migratedPool(t)
		applyRefusingNothing(t, pool, closingTree(t, pool, claim.RoleTester), merged, intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion",
			Seq: 2, Type: "issue.closed", Status: "done", Title: "child", Parent: "LEGION-208", Rank: "V"})
		wantEachRole(t, superviseRequests(t, pool, "issue_close"), "LEGION-209", claim.RoleTester)
	})
	t.Run("a child moved to backlog", func(t *testing.T) {
		pool := migratedPool(t)
		applyRefusingNothing(t, pool, closingTree(t, pool, ""), intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2,
			Type: "issue.updated", Status: "backlog", Title: "child", Parent: "LEGION-208", Rank: "V"})
		wantEachRole(t, superviseRequests(t, pool, "suspend"), "LEGION-209", "")
		if closed := superviseRequests(t, pool, "issue_close"); len(closed) != 0 {
			t.Fatalf("issue_close rows %v, want none for a move to backlog", closed)
		}
	})
	t.Run("a root", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Merging)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "root-checker", Verdict: "pass"})
		applyRefusingNothing(t, pool, deploymentEngine(), intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"},
			intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
		wantEachRole(t, superviseRequests(t, pool, "suspend"), root.Key, "")
		if closed := superviseRequests(t, pool, "issue_close"); len(closed) != 0 {
			t.Fatalf("issue_close rows %v, want none for a root, whose tree lingers", closed)
		}
	})
}

// The claim of a role of a task a later version of the plan removed is reached too, at the close
// on the checks after the merge: its phases row stays when the plan in force names the role no
// more.
func TestAClosedIssueReachesTheClaimOfARoleOfARemovedTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := closingTreeOn(t, pool, "", func(child record.Issue) {
		seedIssue(t, pool, child)
		seedStepsPlan(t, pool, child.Key, child.Generation, "implementer")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, child.Key, child.Generation, "a"), record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
		})
		standAsRows(t, pool, child.Key)
	})

	applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 43, MergeSHA: "merge-43"})
	readPassing(t, applyFacts(t, pool, engine), "LEGION-209")

	if closed := superviseRequests(t, pool, "issue_close"); closed["LEGION-209/checker"] != 1 {
		t.Fatalf("issue_close rows %v, want one for the checker, whose task the plan in force no longer holds", closed)
	}
}

// A linger's end closes the claim of a role the deployment defines of each member, beside the six.
// The root's close on its checks after its merge begins the linger.
func TestALingersEndClosesADeploymentRolesClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	seedAt(t, pool, root, phase.Merging)
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "root-checker", Verdict: "pass"})
	// No production check, which would hold the tree's close open past the linger.
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour, Repositories: testRepositories,
		Clock: func() time.Time { return stepClock }}, nil, testCore)
	applyRefusingNothing(t, pool, engine, intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"},
		passingRead(root.Key, root.Generation))

	applyRefusingNothing(t, pool, engine, intake.LingerExpired{Issue: root.Key, Generation: root.Generation})

	wantEachRole(t, superviseRequests(t, pool, "tree_close"), root.Key, "")
}

// passingRead is the outbox's read of key's checks at generation a second after stepClock, and so
// after the entry into verifying of an engine on that clock: as for readPassing, its Verification
// document holds no check and Dispatch lists no child, so the close waits for nothing the read
// decides.
func passingRead(key string, generation uint64) intake.CloseChecksRead {
	return intake.CloseChecksRead{Issue: key, Generation: generation, ReadAt: stepClock.Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: key}}}
}

// closingTree seeds the root LEGION-208 implementing at generation 7 and its child LEGION-209
// awaiting its merge on sjawhar/legion#43, the child's checker having run (its phases row), and
// answers an engine whose production check is checkRole ("" for none).
func closingTree(t *testing.T, pool *pgxpool.Pool, checkRole claim.Role) *Engine {
	t.Helper()
	return closingTreeOn(t, pool, checkRole, func(child record.Issue) { seedAt(t, pool, child, phase.Merging) })
}

func closingTreeOn(t *testing.T, pool *pgxpool.Pool, checkRole claim.Role, seedChild func(record.Issue)) *Engine {
	t.Helper()
	seedMergingChildOn(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}, seedChild)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: "checker", Claim: "child-checker", Verdict: "pass"})
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	return New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: checkRole,
		Repositories: testRepositories, Clock: func() time.Time { return now }}, nil, testCore)
}

// stepRoleOf reads the worker of the stored run rather than inferring a role from phase.Step.
func stepRoleOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) claim.Role {
	t.Helper()
	issue := issueOf(t, pool, engine, key)
	var runs []record.Run
	seedRecord(t, pool, func(tx pgx.Tx) error {
		var err error
		runs, err = engine.store.OpenRuns(t.Context(), tx, []string{key})
		return err
	})
	return issue.RunWorkerAt(runs, "", phase.Step)
}

// wantEachRole fails unless rows, the supervise requests of one op by issue/role, hold one for key's
// checker and one for each of Legion's six but skip.
func wantEachRole(t *testing.T, rows map[string]int, key string, skip claim.Role) {
	t.Helper()
	for _, role := range append(claim.Roles, "checker") {
		want := 1
		if role == skip {
			want = 0
		}
		if rows[key+"/"+string(role)] != want {
			t.Fatalf("requests %v, want one for each claim of %s, the checker's among them, and none for %q", rows, key, skip)
		}
	}
}
