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
		two      []record.TaskPlace
		returnTo record.TaskPlace
		refused  string
	}{
		{name: "two earlier steps", words: twoEarlier, two: []record.TaskPlace{stepPlace(2), stepPlace(3)},
			refused: fmt.Sprintf(refusal, "2 (checker)", "3 (linter)", "the architect")},
		{name: "three earlier steps, the two nearest named", words: []string{"implementer", "checker", "critic", "linter", "acceptance:owner"},
			two: []record.TaskPlace{stepPlace(3), stepPlace(4)}, refused: fmt.Sprintf(refusal, "3 (critic)", "4 (linter)", "the architect")},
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
// refused for why: no start of role, task a running at that step, key not held, one start error of
// why, and one controller notice of why naming the step's obligation.
func assertStartRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, place int, why string) {
	t.Helper()
	if starts := roleStartsOf(t, pool, key, role); len(starts) != 0 {
		t.Fatalf("the implementer's completion started the %s %+v, want none: the deployment no longer runs it", role, starts)
	}
	if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning || task.Place != stepPlace(place) {
		t.Fatalf("task a = %s at %+v, want it running at step %d", task.State, task.Place, place)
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

// A boot under a deployment that still does not define the role of a step whose start the engine
// refused stops nothing (design row 3: one dropped role must not stop a whole project) and hands
// back nothing (handBackRefusedStarts starts only what the deployment defines): task a still runs
// at step 2 with its start owed, the issue is not held, no checker starts, the refusal's start
// error stands, and the controller has been told of the refusal alone. A second such boot changes
// nothing either. A later boot under a deployment that defines the checker again starts it once,
// on the refused start's own obligation: the boots that still lacked the role left it to hand back.
//
// The fault it catches is a boot that stops or holds a task for its lost role, a hand-back that
// starts a step whose role the deployment still does not define, and a boot that tells the
// controller of the refusal again.
func TestABootThatStillLacksTheRoleKeepsARefusedStartOwedAndStopsNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	root, refused := refusedCheckerAtStep2(t, pool)

	for boot := int64(1); boot <= 2; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		assertStartRefused(t, pool, engine, root.Key, "checker", 2, checkerRefused)
	}

	rebooted(t, pool)
	applyRefusingNothing(t, pool, deploymentEngine(), intake.DaemonBooted{Boot: 3})
	assertRefusedStartHandedBack(t, pool, engine, root.Key, refused, root.Generation)
}

// A start that a door which sends a step's work again refused for a role the deployment lost
// starts once a boot defines the role again, as a refused start of a move does
// (TestARefusedStartOfALostRoleStartsOnceABootDefinesTheRoleAgain). The start such a door makes is
// handed to the workflow core (handLostStart, handOff), which owes it at once from the hand-off, or
// from its wait once the step's agent is free (an owe_task the core made from its wait for the
// agent, Owe.FromAgentWait), and its door refuses it (StartHandedStep, StartWaitedStep). The core
// reads those refusals as it reads a move's (refusedStarts), so the boot hands each back
// (HandBack), on the refused start's own obligation, as the start the door began:
//
//   - the failure of the checker's claim at step 2 of `implementer checker`, under a deployment
//     that no longer defines the checker (claimFailed): the start it handed the core kept nothing on
//     the task's row, and starts with no report, naming the phase of its own place, step, as the
//     phase it left, as the door named it (handLostStart's s.workPhase()). A second boot starts
//     nothing again;
//   - the start of y's step once x freed the agent k both steps run as (agent_available,
//     StartWaitedStep): the start y's row kept for after its wait (record.PlanTask.WaitedStart),
//     whole, so its run names the phase that kept start left, not the phase of its place.
//
// The fault it catches is a read of refused starts that passes over a start the core owed from its
// wait for the agent or from a hand-off (refusedStarts skipping Owe.FromAgentWait,
// agents-b-red-handback-waited-skipped.patch), under which neither starts and each step stands
// running with its start owed and no run, held by nothing; a hand-back that composes such a start
// as a move's, from a report of the step before that it does not carry
// (agents-b-red-handback-handed-report.patch), under which the hand-back fails and starts nothing;
// one that composes it from nothing (agents-b-red-handback-shipped-composition.patch), under which
// each run names no phase it left; and one that composes the kept start again
// (agents-b-red-handback-kept-recomposed.patch), under which y's run names step.
func TestAStartADoorRefusedForALostRoleStartsOnceABootDefinesTheRoleAgain(t *testing.T) {
	t.Parallel()
	t.Run("the failure of the checker's claim", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		root := checkerAtStep2(t, pool)
		seedTreeLifecycle(t, pool, root.Key)
		mustTake(t, "the failure of the checker's claim", applyFacts(t, pool, lostChecker())("checker-failed", failedClaim(root.Key, deploymentChecker)))
		assertStartRefused(t, pool, lostChecker(), root.Key, deploymentChecker, 2, checkerRefused)
		refused := *coreObligationControllerNotices(t, pool, root.Key)[0].Obligation

		engine := deploymentEngine()
		for boot := int64(1); boot <= 2; boot++ {
			rebooted(t, pool)
			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
			assertStartHandedBack(t, pool, engine, root.Key, "a", 2, checkerRefused, phase.Step, refused, root.Generation)
		}
	})
	t.Run("the start a wait for its agent kept", func(t *testing.T) {
		t.Parallel()
		const refusedAtStep1 = "step 1 names the role checker, which the deployment no longer defines; no agent starts for it until the " +
			"deployment's `roles` setting defines the role again, or the owner gives the step another role"
		pool := migratedPool(t)
		engine, _ := waitEngine()
		withDeployment(engine)
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "x", steps: []string{"checker:k"}, state: record.TaskWaiting},
			keyedTask{id: "y", steps: []string{"checker:k"}, state: record.TaskWaiting},
			keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
		if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and role = $2", root.Key, deploymentChecker); err != nil {
			t.Fatalf("store the type of the checker: %v", err)
		}
		standAsRows(t, pool, root.Key)
		firstStep(t, pool, engine, root.Key)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitAgent)
		// The daemon now runs under a deployment that no longer defines the checker, and x's pass
		// frees k: the start the core owes y is refused at its door (StartWaitedStep).
		engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
		taskMoves(t, pool, engine, root.Key, "x", TriggerStepPassed, "")
		notices := coreObligationControllerNotices(t, pool, root.Key)
		if len(notices) != 1 || notices[0].Reason != refusedAtStep1 || notices[0].Obligation == nil {
			t.Fatalf("the controller notices of %s once x freed k = %+v, want one, of the refusal of y's start", root.Key, notices)
		}
		kept := tasksOf(t, pool, engine, root.Key)["y"].WaitedStart
		if kept == (record.WaitedStart{}) || kept.StepWaitFrom == phase.Step {
			t.Fatalf("y's row keeps the start %+v, want the start its wait kept, which left another phase than step: this case proves nothing", kept)
		}

		rebooted(t, pool)
		booted := deploymentEngine()
		applyRefusingNothing(t, pool, booted, intake.DaemonBooted{Boot: 1})
		assertStartHandedBack(t, pool, booted, root.Key, "y", 1, refusedAtStep1, kept.StepWaitFrom, *notices[0].Obligation, root.Generation)
	})
}

// assertStartHandedBack fails the test unless the checker of task's step at place of key has
// started exactly once since its start was refused for why, on the refused start's own obligation
// (refused, at generation), so the workflow core's owe closes at the start's delivery, and the run
// that start opened names from as the phase its step left. Task runs at place, the refusal's start
// error is cleared, and the controller was told of the refusal alone.
func assertStartHandedBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, place int, why string, from phase.Phase,
	refused record.ObligationRef, generation uint64,
) {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, start := range roleStartsOf(t, pool, key, deploymentChecker) {
		if start.PlanTask == task {
			starts = append(starts, start)
		}
	}
	if len(starts) != 1 || starts[0].Phase != phase.Step || starts[0].OwedEffect != refused.Episode || starts[0].Obligation == nil ||
		*starts[0].Obligation != refused || starts[0].ObligationGeneration != generation {
		t.Fatalf("the checker's starts of task %s of %s = %+v, want one, of step %d, on the refused start's obligation %+v at generation %d",
			task, key, starts, place, refused, generation)
	}
	assertTask(t, tasksOf(t, pool, engine, key), task, record.TaskRunning, stepPlace(place))
	var left string
	if err := pool.QueryRow(t.Context(), `select coalesce(entry_from, '') from step_starts where issue = $1 and task = $2 and kind = 'step'
		and place = $3 order by starts desc limit 1`, key, task, place).Scan(&left); err != nil {
		t.Fatalf("read the run the checker's start of task %s of %s opened: %v", task, key, err)
	}
	if phase.Phase(left) != from {
		t.Fatalf("the run of step %d of task %s of %s names %q as the phase its step left, want %q: the start the door began", place, task, key, left, from)
	}
	if errors := startErrorsOf(t, pool, key); len(errors) != 0 {
		t.Fatalf("the start errors of %s after the checker started = %q, want none: the refusal no longer holds", key, errors)
	}
	if notices := coreObligationControllerNotices(t, pool, key); len(notices) != 1 || notices[0].Reason != why {
		t.Fatalf("the controller notices of %s = %+v, want the refusal alone", key, notices)
	}
}

// A move back out of merging onto a step whose role the deployment no longer defines moves the
// task there, as every move back does (design row 3), and ends the open retro beside the merge of
// its run as any move back out of merging ends it (endRetroBesideMerge): stopped, with the cause
// return. The step's start, handed to the workflow core, is refused at its door (StartHandedStep,
// refuseLostStart): no checker starts, the refusal is recorded and the controller is told once.
// LEGION-208 walks `implementer checker reviewer` under a deployment that defines the checker, on
// the line of the retro beside the merge, into merging, which starts the merger and opens the retro
// beside it. Under a deployment that no longer defines the checker, the merger's move back to step
// 2 starts no checker, task a runs at step 2 with its start owed, and the run's retro beside the
// merge is ended stopped by the return.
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
		t.Fatalf("the merger's move back queued %d starts of the checker, want none: the deployment no longer defines it", len(starts)-checkers)
	}
	if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
		t.Fatalf("task a after the move back = %s at %+v, want running at step 2", task.State, task.Place)
	}
	if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused}) {
		t.Fatalf("the start errors of %s after the move back = %q, want the one refusal %q", root.Key, errors, checkerRefused)
	}
	if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 1 || notices[0].Reason != checkerRefused {
		t.Fatalf("the controller notices of %s after the move back = %+v, want exactly one, of the refusal", root.Key, notices)
	}
	row, found := runRetroOf(t, pool, root.Key, root.Generation)
	if !found || row.open() || row.outcome != record.RetroOutcomeStopped || row.endedBy != record.RetroEndReturn {
		t.Fatalf("the run_retros row of %s after the move back = %+v (found %t), want its retro beside the merge ended stopped by %q", root.Key, row, found, record.RetroEndReturn)
	}
}

// A boot under a deployment that no longer defines the role of a step its task still has to run
// stops nothing and stores no lost state (design row 3): the checker running at step 2 keeps its
// task running there, no row that ends, closes or retires a worker is queued, no checker start is
// queued, and no start error or controller notice is written, since no start of the checker is due.
// A failed claim's hold at that step stays a hold through the boot; a person's todo then releases
// it, and the retry of the checker's step is refused at the workflow core's door (restart,
// StartHandedStep, refuseLostStart): no checker starts, task a runs at step 2 with its start owed,
// nothing is held, the refusal is recorded and the controller is told once.
func TestABootUnderADeploymentThatLostARoleStopsNoTask(t *testing.T) {
	t.Parallel()
	t.Run("a running step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := lostChecker()
		root := checkerAtStep2(t, pool)
		seedTreeLifecycle(t, pool, root.Key)
		checkers := len(roleStartsOf(t, pool, root.Key, deploymentChecker))

		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
			t.Fatalf("task a after the boot = %s at %+v, want running at step 2", task.State, task.Place)
		}
		assertNoWorkerEndQueued(t, pool, root.Key, "the boot")
		if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != checkers {
			t.Fatalf("the boot queued %d starts of the running checker, want none", len(starts)-checkers)
		}
		if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
			t.Fatalf("the boot recorded the start errors %q, want none: no start of the checker is due", errors)
		}
		if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 0 {
			t.Fatalf("the boot told the controller %+v, want nothing: no start of the checker is due", notices)
		}
	})

	t.Run("a step a failed claim holds, released by a todo", func(t *testing.T) {
		pool := migratedPool(t)
		engine := lostChecker()
		root := checkerAtStep2(t, pool)
		mustTake(t, "the failure of the checker's claim", applyFacts(t, pool, deploymentEngine())("checker-failed", failedClaim(root.Key, deploymentChecker)))
		assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")

		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

		assertHeld(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(2), "")
		if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
			t.Fatalf("the boot recorded the start errors %q of a held step, want none", errors)
		}
		before := len(roleStartsOf(t, pool, root.Key, deploymentChecker))
		if result := applyFacts(t, pool, engine)("todo", personsTodo(root.Key)); result.Refusal != nil {
			t.Fatalf("the todo was refused: %+v", result.Refusal)
		}
		if starts := roleStartsOf(t, pool, root.Key, deploymentChecker); len(starts) != before {
			t.Fatalf("the todo queued %d starts of the checker, want none: the deployment no longer defines it", len(starts)-before)
		}
		if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
			t.Fatalf("task a after the todo = %s at %+v, want running at step 2", task.State, task.Place)
		}
		if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
			t.Fatalf("%s after the todo stands in %s with hold %+v, want it not held: a lost role holds nothing", root.Key, issue.Phase, issue.Hold)
		}
		if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused}) {
			t.Fatalf("the start errors of %s after the todo = %q, want the one refusal %q", root.Key, errors, checkerRefused)
		}
		if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 1 || notices[0].Reason != checkerRefused {
			t.Fatalf("the controller notices of %s after the todo = %+v, want exactly one, of the refusal", root.Key, notices)
		}
	})
}

// A boot passes over a parent that waits on its open children while its task still has a step of
// a role the deployment no longer defines to run. LEGION-208 waits holding the start of reviewing
// at step 2 of `implementer reviewer checker` under a deployment that defines the checker, and
// boots under one that does not: after the boot it still waits in awaiting_children holding that
// start, its task running at step 2.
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
	assertNoWorkerEndQueued(t, pool, waiting.Key, "the boot")
}

// A return out of awaiting_children onto a step whose role the deployment no longer defines moves
// the task to that step as every return does (design row 3), and the step's start, handed to the
// workflow core, is refused at its door (StartHandedStep, refuseLostStart). LEGION-208 waits
// holding the start of reviewing at step 3 of `implementer checker reviewer`, and its return on an
// open pull request lands on the first step after the implementer's: step 2, the checker's. No role
// is started, the task runs at step 2 with its start owed, the issue stands at step with no hold and
// its wait gone, the refusal is recorded and the controller is told once.
func TestAReturnOntoAStepWhoseRoleTheDeploymentLostRefusesItsStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	cwSeedWaitingOn(t, pool, cwParent, phase.Reviewing, func() {
		seedStepsAt(t, pool, cwParent, 1, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
	})

	returnsFromChildren(t, pool, engine, cwParent)

	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		if starts := roleStartsOf(t, pool, cwParent, role); len(starts) != 0 {
			t.Fatalf("the return started the %s %+v, want no role started", role, starts)
		}
	}
	assertStartRefused(t, pool, engine, cwParent, deploymentChecker, 2, checkerRefused)
	if issue := issueOf(t, pool, engine, cwParent); issue.Phase != phase.Step || issue.ChildrenWait != nil {
		t.Fatalf("%s after the return stands in %s with wait %+v, want the checker's step with no wait", cwParent, issue.Phase, issue.ChildrenWait)
	}
}

// A return out of awaiting_children onto a step whose role the deployment no longer defines writes
// the status of step, as every return writes the status of the phase it takes the issue to.
// LEGION-208 waits as in TestAReturnOntoAStepWhoseRoleTheDeploymentLostRefusesItsStart, but its record
// shows todo, not in_progress, the status of both awaiting_children and step, so the return has a
// status to write: in_progress over todo, once, and the issue at step shows in_progress.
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
	if issue := issueOf(t, pool, engine, cwParent); issue.Phase != phase.Step || issue.Hold != nil || issue.Status != PhaseStatus(phase.Step) {
		t.Fatalf("%s after the return stands in %s with hold %+v and status %q, want the checker's step with status %q", cwParent, issue.Phase, issue.Hold, issue.Status, PhaseStatus(phase.Step))
	}
}

// A child the waiting line starts whose first step names a role the deployment no longer defines
// moves to that step as every first step moves (design row 3), and the architect above it is told
// that the child started (its child-status notice); the step's start, handed to the workflow core,
// is refused at its door (StartHandedStep, refuseLostStart): no checker starts, the child's task
// runs at step 1 with its start owed, nothing is held, the refusal is recorded and the controller
// is told once.
func TestAChildWhoseFirstStepsRoleTheDeploymentLostRefusesItsStart(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	recordedAt(t, pool, "LEGION-208", "LEGION-208")
	recordedAt(t, pool, "LEGION-209", "LEGION-208")
	seedStepsPlan(t, pool, "LEGION-209", 1, string(deploymentChecker), "implementer")

	firstStep(t, pool, engine, "LEGION-209")

	assertWalksAt(t, pool, engine, "LEGION-209", phase.Step, stepPlace(1))
	if started := noticesOf(t, pool, "LEGION-209", "child-status"); len(started) != 1 {
		t.Fatalf("the child-status notices of LEGION-209 = %+v, want one: the architect above is told that its child started", started)
	}
	assertStartRefused(t, pool, engine, "LEGION-209", deploymentChecker, 1,
		"step 1 names the role checker, which the deployment no longer defines; no agent starts for it until the "+
			"deployment's `roles` setting defines the role again, or the owner gives the step another role")
}

// A step that waited for its busy agent, whose role the deployment then lost, starts nothing when
// the agent is free (design row 3): the start the workflow core owes of that wait (its
// agent_available) is refused at its door (StartWaitedStep, refuseLostStart). Tasks x and y each
// have one step of the checker keyed k, and y's step waits for k, which x's step holds. The daemon
// then runs under a deployment that no longer defines the checker, and x's pass frees k: the core
// owes y's start, no checker starts for y, y runs at step 1 with its start still owed (its one
// step obligation), nothing is held, the refusal is recorded against that owed start and the
// controller is told once. A second hand-on of the issue's agents tells nothing again.
//
// The fault it catches is a waited start that reads no deployment (StartWaitedStep without its
// lostWork check), which queues y's checker start and records no refusal. Its control: the same
// pass under a deployment that still defines the checker starts y's step once and records nothing.
func TestAStepThatWaitedForItsAgentWhoseRoleTheDeploymentLostRefusesItsStart(t *testing.T) {
	t.Parallel()
	const refused = "step 1 names the role checker, which the deployment no longer defines; no agent starts for it until the " +
		"deployment's `roles` setting defines the role again, or the owner gives the step another role"
	for _, lost := range []bool{true, false} {
		name := "the role is kept"
		if lost {
			name = "the role is lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, logged := waitEngine()
			withDeployment(engine)
			root := stepRoot(t, pool, phase.Admitted)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "x", steps: []string{"checker:k"}, state: record.TaskWaiting},
				keyedTask{id: "y", steps: []string{"checker:k"}, state: record.TaskWaiting},
				keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and role = $2", root.Key, deploymentChecker); err != nil {
				t.Fatalf("store the type of the checker: %v", err)
			}
			standAsRows(t, pool, root.Key)

			firstStep(t, pool, engine, root.Key)
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitAgent)
			if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"start"}) {
				t.Fatalf("y's open obligations before x passes = %v, want the core's one wait for k", kinds)
			}

			if lost {
				// The daemon now runs under a deployment that no longer defines the checker, as its restart
				// under such settings builds it: every door of a step's start reads the engine's deployment.
				engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
			}
			taskMoves(t, pool, engine, root.Key, "x", TriggerStepPassed, "")

			starts := startsOfTaskStep(t, pool, root.Key, deploymentChecker, "y")
			if !lost {
				if len(starts) != 1 {
					t.Fatalf("y's checker starts once x freed k = %+v, want the one the core owed; the engine logged:\n%s", starts, logged)
				}
				if errors := startErrorsOf(t, pool, root.Key); len(errors) != 0 {
					t.Fatalf("the start of a defined role recorded the start errors %q, want none", errors)
				}
				if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 0 {
					t.Fatalf("the start of a defined role told the controller %+v, want nothing", notices)
				}
				return
			}
			assertWaitedStartRefused := func(after string) {
				t.Helper()
				if starts := startsOfTaskStep(t, pool, root.Key, deploymentChecker, "y"); len(starts) != 0 {
					t.Fatalf("y's checker starts %s = %+v, want none: the deployment no longer defines the checker; the engine logged:\n%s",
						after, starts, logged)
				}
				assertTask(t, tasksOf(t, pool, engine, root.Key), "y", record.TaskRunning, stepPlace(1))
				if kinds := obligationsOf(t, pool, root.Key, "y"); !slices.Equal(kinds, []string{"step"}) {
					t.Fatalf("y's open obligations %s = %v, want its step's one, still owed", after, kinds)
				}
				if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
					t.Fatalf("%s %s stands in %s with hold %+v, want it not held: a lost role holds nothing", root.Key, after, issue.Phase, issue.Hold)
				}
				if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{refused}) {
					t.Fatalf("the start errors of %s %s = %q, want the one refusal %q", root.Key, after, errors, refused)
				}
				notices := coreObligationControllerNotices(t, pool, root.Key)
				if len(notices) != 1 || notices[0].Reason != refused || notices[0].Obligation == nil || notices[0].Obligation.Kind != obligationStepKind {
					t.Fatalf("the controller notices of %s %s = %+v, want exactly one, of the refusal, naming y's step obligation", root.Key, after, notices)
				}
			}
			assertWaitedStartRefused("once x freed k")

			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				return engine.coreEvents.AgentAvailable(ctx, tx, root.Key, "again:"+root.Key)
			})
			assertWaitedStartRefused("after a second hand-on of its agents")
		})
	}
}

// checkerAtStep1Refused is why the start of the checker at step 1 is refused under a deployment
// that no longer defines the checker (refuseLostStart).
const checkerAtStep1Refused = "step 1 names the role checker, which the deployment no longer defines; no agent starts for it until the " +
	"deployment's `roles` setting defines the role again, or the owner gives the step another role"

// lostRefusalRig is LEGION-208 of refusedBesideAWaiter: the pool, the engine under a deployment
// that no longer defines the checker and its log, the issue, and the obligation of x's refused
// start, which the controller's one notice names.
type lostRefusalRig struct {
	t      *testing.T
	pool   *pgxpool.Pool
	engine *Engine
	logged *bytes.Buffer
	root   record.Issue
	owed   record.ObligationRef
}

// refusedBesideAWaiter is a refused start of a lost role whose agent another task waits for. Tasks
// x and y each have one step of the checker keyed k, under a deployment that no longer defines the
// checker, and x runs at its step; z, a reviewer's, needs both. The boot's relaunch of the
// checker's claim (HandLostLaunch) hands x's start to the workflow core, which owes it at once from
// the hand-off, since k is free, and refuses it at its door (StartHandedStep): x stands at step 1
// with its start owed and keeps k, and the controller is told once. y's start then waits for k
// (coreWait).
func refusedBesideAWaiter(t *testing.T) *lostRefusalRig {
	t.Helper()
	r := &lostRefusalRig{t: t, pool: migratedPool(t)}
	r.engine, r.logged = waitEngine()
	r.engine.cfg.Deployment = plan.Deployment{Roles: plan.BuiltinRoles()}
	r.root = stepRoot(t, r.pool, phase.Step)
	seedSlot(t, r.pool, record.Slot{Issue: r.root.Key, Index: 0})
	seedKeyed(t, r.pool, r.root.Key, r.root.Generation,
		keyedTask{id: "x", steps: []string{"checker:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"checker:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
	if _, err := r.pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and role = $2", r.root.Key, deploymentChecker); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	standAsRows(t, r.pool, r.root.Key)
	r.relaunch("first")
	notices := coreObligationControllerNotices(t, r.pool, r.root.Key)
	if len(notices) != 1 || notices[0].Reason != checkerAtStep1Refused || notices[0].Obligation == nil {
		t.Fatalf("the controller notices of %s after the first relaunch = %+v, want one, of the refusal of x's start", r.root.Key, notices)
	}
	r.owed = *notices[0].Obligation
	coreWait(t, r.pool, r.engine, r.root.Key, "y", stepPlace(1), deploymentChecker)
	return r
}

// relaunch is the boot's relaunch of the checker's claim (HandLostLaunch), which must read the step
// the claim works, x's, as lost; which names the relaunch in the test's failure.
func (r *lostRefusalRig) relaunch(which string) {
	r.t.Helper()
	token := wakeTokenOf(r.t, r.root.Key, deploymentChecker)
	var handed bool
	factTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		handed, err = r.engine.HandLostLaunch(ctx, tx, r.root.Key, deploymentChecker, token)
		return err
	})
	if !handed {
		r.t.Fatalf("the %s relaunch of the checker of %s read its step as one the deployment defines, want it lost; the engine logged:\n%s",
			which, r.root.Key, r.logged)
	}
}

// handOnAgents hands the issue's agents on (CoreEvents.AgentAvailable), as a run's end does.
func (r *lostRefusalRig) handOnAgents() {
	r.t.Helper()
	factTx(r.t, r.pool, r.engine, func(ctx context.Context, tx pgx.Tx) error {
		return r.engine.coreEvents.AgentAvailable(ctx, tx, r.root.Key, "again:"+r.root.Key)
	})
}

// assertToldOnce fails the test unless the controller has been told of x's refusal alone, after:
// x keeps its one step obligation and its start error, y keeps its wait, no checker starts, and
// the issue is not held.
func (r *lostRefusalRig) assertToldOnce(after string) {
	t := r.t
	t.Helper()
	key := r.root.Key
	if notices := coreObligationControllerNotices(t, r.pool, key); len(notices) != 1 || notices[0].Obligation == nil || *notices[0].Obligation != r.owed {
		t.Fatalf("the controller notices of %s %s = %+v, want the one of x's refusal alone, naming %+v; the engine logged:\n%s", key, after, notices, r.owed, r.logged)
	}
	if errors := startErrorsOf(t, r.pool, key); !slices.Equal(errors, []string{checkerAtStep1Refused}) {
		t.Fatalf("the start errors of %s %s = %q, want x's refusal %q, still standing", key, after, errors, checkerAtStep1Refused)
	}
	for task, want := range map[string]string{"x": "step", "y": "start"} {
		if kinds := obligationsOf(t, r.pool, key, task); !slices.Equal(kinds, []string{want}) {
			t.Fatalf("%s's open obligations %s = %v, want its one %s obligation", task, after, kinds, want)
		}
	}
	if starts := roleStartsOf(t, r.pool, key, deploymentChecker); len(starts) != 0 {
		t.Fatalf("the checker starts of %s %s = %+v, want none: the deployment no longer defines the checker", key, after, starts)
	}
	tasks := tasksOf(t, r.pool, r.engine, key)
	assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	if issue := issueOf(t, r.pool, r.engine, key); issue.Phase == phase.Held || issue.Hold != nil {
		t.Fatalf("%s %s stands in %s with hold %+v, want it not held: a lost role holds nothing", key, after, issue.Phase, issue.Hold)
	}
}

// A door that sends a step's work again tells the controller of a role the deployment lost once,
// however often it fires, while another task waits for the agent the refused step runs as
// (refusedBesideAWaiter). The relaunch is asked twice more, and the issue's agents are handed on:
// the start the core owes x is refused already (CoreEvents.Refused), so neither ask hands anything,
// and the controller has been told once (assertToldOnce).
//
// The fault it catches is a read of refused starts that passes over a start the core owed from a
// hand-off (refusedStarts skipping Owe.FromAgentWait, agents-b-red-handback-waited-skipped.patch):
// the second ask hands x's start again, the core finds k awaited by y and withdraws the start it
// owed x to wait behind y (awaitAgent's mootOwed), which clears x's start error with the ended
// obligation, and once k is handed on y's start is refused too: a second controller notice of the
// same lost checker.
func TestALostRolesRefusalIsToldOnceWhileAnotherTaskWaitsForItsAgent(t *testing.T) {
	t.Parallel()
	r := refusedBesideAWaiter(t)
	r.relaunch("second")
	r.relaunch("third")
	r.handOnAgents()
	r.assertToldOnce("after two more relaunches")
}

// The version that ends the hold of an issue for its plan's unrecorded needs starts each task that
// stands at a step with no run (startDeferredSteps), and hands a step whose role the deployment no
// longer defines to the workflow core's refusal as every door does (handLostStart): a start the
// core owes refused already is handed nothing again. In refusedBesideAWaiter, the plan in force then
// loses its recorded needs, so the boot holds the issue (holdSinksAtBoot), and a version records z's
// needs again and ends the hold. x stands at its step with no run, so the version reaches it, but
// no agent starts, x keeps its start owed, y its wait, and the controller has been told once. A
// later version that defines the checker as a role of the plan hands x's refused start back once
// (afterVersion, CoreEvents.HandBack), on its own obligation.
//
// The version is applied to the engine as its fact, as every test here applies one: register_plan
// refuses a version naming a role neither the deployment nor the plan defines (plan.Validate), so a
// daemon reaches this end of the hold only through a deployment that changed beneath a version it
// took, and the door is held to the rule every other door keeps.
//
// The fault it catches is the end of the hold starting such a step as a new start
// (startDeferredSteps without handLostStart, agents-b-red-handback-deferred-start.patch): the core
// finds k awaited by y, withdraws the start it owed x to wait behind y, which clears x's start error
// with the ended obligation, and once k is handed on y's start is refused: a second controller
// notice of the same lost checker.
func TestTheEndOfAHoldForUnrecordedNeedsHandsARefusedStartNothingAgain(t *testing.T) {
	t.Parallel()
	r := refusedBesideAWaiter(t)
	key, generation := r.root.Key, r.root.Generation
	tag, err := r.pool.Exec(t.Context(), `update plan_tasks set needs = '{}' where issue = $1 and generation = $2 and cardinality(needs) > 0`, key, int64(generation))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("empty the needs of z of %s = %d rows, %v; want z's one row", key, tag.RowsAffected(), err)
	}
	rebooted(t, r.pool)
	applyRefusingNothing(t, r.pool, r.engine, intake.DaemonBooted{Boot: 1})
	if issue := issueOf(t, r.pool, r.engine, key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.Reason != record.HoldPlanSinks {
		t.Fatalf("%s after the boot stands in %s with hold %+v, want held for its plan's unrecorded needs: the case's premise", key, issue.Phase, issue.Hold)
	}
	tasks := func() []plan.Task {
		return []plan.Task{keyed(t, "x", "Do x.", []string{"checker:k"}), keyed(t, "y", "Do y.", []string{"checker:k"}),
			keyed(t, "z", "Do z.", []string{"reviewer"}, "x", "y")}
	}
	apply := applyFacts(t, r.pool, r.engine)
	mustTake(t, "the version that ends the hold", apply(planID(key, generation, 2), laterVersion(t, key, generation, 2, tasks()...)))
	r.handOnAgents()
	r.assertToldOnce("after the version that ended the hold")

	defined := laterVersion(t, key, generation, 3, tasks()...)
	defined.Plan.Roles = []plan.PlanRole{{Name: string(deploymentChecker), Type: plan.TypeTesting, Prompt: "# Checker\n\nCheck the change."}}
	mustTake(t, "the version that defines the checker", apply(planID(key, generation, 3), defined))
	assertStartHandedBack(t, r.pool, r.engine, key, "x", 1, checkerAtStep1Refused, phase.Step, r.owed, generation)
}

// The boot's relaunch of a claim hands the workflow core the start of the claim's step, where the
// deployment no longer defines that step's role, only where the failure of that same claim would
// (claimFailed): a member of a lingering tree hands nothing (record.TreeLingers), and nor does a
// claim that is not the worker on the step of the role it names (claimWorksOn). Each answers false,
// so the boot relaunches the claim as before, and records no start error and tells the controller
// nothing. The control is the step's own worker in a tree that runs, whose start is handed and
// refused once.
//
// The fault it catches is a relaunch's hand-off without either check (HandLostLaunch without
// TreeLingers, agents-b-red-handback-relaunch-lingering.patch; without claimWorksOn,
// agents-b-red-handback-relaunch-claim-works.patch), under which the relaunch of a claim the
// failure of which holds nothing and tells nobody refuses a start and tells the controller.
func TestABootRelaunchHandsTheCoreAStartOnlyWhereTheClaimsFailureWould(t *testing.T) {
	t.Parallel()
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		member func(t *testing.T, pool *pgxpool.Pool) (string, claim.Token)
		lost   bool
	}{
		{name: "a member of a lingering tree", member: func(t *testing.T, pool *pgxpool.Pool) (string, claim.Token) {
			root, until := "LEGION-208", time.Date(2026, 9, 26, 13, 0, 0, 0, time.UTC)
			seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root,
				Project: "LEGION", Title: "root", Phase: phase.Done, Generation: 1, Status: "done", Rank: "U", LingerUntil: &until}, phase.Done)
			child := stepChildOn(t, pool, "LEGION-209", phase.Step, func() {
				seedStepsAt(t, pool, "LEGION-209", 3, 2, map[string]string{"checker": "testing"}, "implementer", "checker")
			})
			token, err := claim.NewToken(project, child.Key, deploymentChecker)
			if err != nil {
				t.Fatal(err)
			}
			return child.Key, token
		}},
		{name: "a claim that works no step of its role", member: func(t *testing.T, pool *pgxpool.Pool) (string, claim.Token) {
			root := checkerAtStep2(t, pool)
			seedTreeLifecycle(t, pool, root.Key)
			return root.Key, agentClaim(t, root.Key, "checker-2")
		}},
		{name: "control: the step's own worker in a tree that runs", lost: true, member: func(t *testing.T, pool *pgxpool.Pool) (string, claim.Token) {
			root := checkerAtStep2(t, pool)
			seedTreeLifecycle(t, pool, root.Key)
			token, err := claim.NewToken(project, root.Key, deploymentChecker)
			if err != nil {
				t.Fatal(err)
			}
			return root.Key, token
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			key, token := tc.member(t, pool)
			engine := lostChecker()
			var handed bool
			factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
				var err error
				handed, err = engine.HandLostLaunch(ctx, tx, key, deploymentChecker, token)
				return err
			})
			if handed != tc.lost {
				t.Fatalf("the relaunch of %s's claim %s handed the core its step's start = %t, want %t", key, token, handed, tc.lost)
			}
			var errors []string
			if tc.lost {
				errors = []string{checkerRefused}
			}
			if got := startErrorsOf(t, pool, key); !slices.Equal(got, errors) {
				t.Fatalf("the start errors of %s = %q, want %q", key, got, errors)
			}
			if notices := coreObligationControllerNotices(t, pool, key); len(notices) != len(errors) {
				t.Fatalf("the controller notices of %s = %+v, want %d", key, notices, len(errors))
			}
			if starts := roleStartsOf(t, pool, key, deploymentChecker); len(starts) != 0 {
				t.Fatalf("the checker starts of %s = %+v, want none: the deployment no longer defines the checker", key, starts)
			}
		})
	}
}

// The workflow core's resend of the entry a step stands on, to a worker whose completion is of an
// entry behind it (owe_entry, SendOwedEntryOfStep), sends nothing to a step whose role the
// deployment no longer defines: its start is handed to the core, which refuses it (handLostStart).
// The checker of `implementer checker` stands on its second entry at step 2, under a deployment
// that defines it; the daemon then runs without the checker, and the checker completes its first
// entry: the completion is refused as stale, no checker start is queued, task a runs at step 2, the
// issue is not held, the refusal is recorded once and the controller is told once. The control,
// under a deployment that keeps the checker, queues the resend of the second entry.
//
// The fault it catches is the resend without its hand-off (SendOwedEntryOfStep without
// handLostStart, agents-b-red-tip-lost-owe-entry.patch), which sends a lost role its entry.
func TestTheCoresResendOfAnEntryToALostRoleIsRefused(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{true, false} {
		name := "the role is kept"
		if lost {
			name = "the role is lost"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			defined := deploymentEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
				t.Fatalf("store the type of checker: %v", err)
			}
			move(t, pool, defined, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
			stepReports(t, pool, defined, root.Key, claim.RoleImplementer, "built", "impl-1")
			first := roleEntryOf(t, pool, defined, root.Key, "checker").Entry.Entry
			move(t, pool, defined, root.Key, TriggerBackward, stepPlace(1), record.PhaseRow{})
			stepReports(t, pool, defined, root.Key, claim.RoleImplementer, "rebased", "impl-2")
			assertWalksAt(t, pool, defined, root.Key, phase.Step, stepPlace(2))
			if second := roleEntryOf(t, pool, defined, root.Key, "checker").Entry.Entry; second <= first {
				t.Fatalf("the checker stands on entry %d after the re-entry, want one above %d", second, first)
			}
			checkers := len(roleStartsOf(t, pool, root.Key, deploymentChecker))

			engine := defined
			if lost {
				engine = lostChecker()
			}
			result := complete(t, pool, engine, "checker-stale", intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: "checker",
				Claim: wakeTokenOf(t, root.Key, "checker"), Summary: "checked", Commit: stepHead, Verdict: "pass", Entry: first})
			if refusalCode(result) != "HANDOFF_STALE_ENTRY" {
				t.Fatalf("the checker's completion of entry %d = %+v, want HANDOFF_STALE_ENTRY", first, result.Refusal)
			}
			starts := roleStartsOf(t, pool, root.Key, deploymentChecker)
			if !lost {
				if len(starts) != checkers+1 {
					t.Fatalf("the stale completion queued %d checker starts, want the one resend of the entry the step stands on", len(starts)-checkers)
				}
				return
			}
			if len(starts) != checkers {
				t.Fatalf("the stale completion queued the checker starts %+v, want none: the deployment no longer defines the checker", starts[checkers:])
			}
			if task := taskOf(t, pool, engine, root.Key); task.State != record.TaskRunning || task.Place != stepPlace(2) {
				t.Fatalf("task a after the refused resend = %s at %+v, want it running at step 2", task.State, task.Place)
			}
			if issue := issueOf(t, pool, engine, root.Key); issue.Phase == phase.Held || issue.Hold != nil {
				t.Fatalf("%s stands in %s with hold %+v, want it not held: a lost role holds nothing", root.Key, issue.Phase, issue.Hold)
			}
			if errors := startErrorsOf(t, pool, root.Key); !slices.Equal(errors, []string{checkerRefused}) {
				t.Fatalf("the start errors of %s = %q, want the one refusal %q", root.Key, errors, checkerRefused)
			}
			if notices := coreObligationControllerNotices(t, pool, root.Key); len(notices) != 1 || notices[0].Reason != checkerRefused {
				t.Fatalf("the controller notices of %s = %+v, want exactly one, of the refusal", root.Key, notices)
			}
		})
	}
}

// An engine whose configuration sets no deployment holds Legion's own roles (New), and both
// readers of the deployment that write a step's type read them there: the project's default steps
// (defaultRows, through planSteps) and an owner's plan `implementer tester` (writeVersion, through
// givenRows) each store every step with the type of its role, and each run walks to the tester,
// which starts at the implementer's completion. The walk never reads one of Legion's own roles as
// lost, whatever the deployment holds (lostRole), so the stored types are what show the deployment
// the engine holds.
func TestAConfigWithoutADeploymentStartsLegionsRoles(t *testing.T) {
	t.Parallel()
	// noDeployment is an engine built as the daemon builds one whose configuration names no
	// deployment: New, with no Config.Deployment.
	noDeployment := func() *Engine {
		return New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour,
			ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return stepClock }}, nil, testCore)
	}
	// testerRuns fails unless the implementer's completion of key started the tester once and the
	// issue's one task runs.
	testerRuns := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		if starts := roleStartsOf(t, pool, key, claim.RoleTester); len(starts) != 1 {
			t.Fatalf("the tester's starts = %+v, want one", starts)
		}
		if task := taskOf(t, pool, engine, key); task.State != record.TaskRunning {
			t.Fatalf("task %s is %s, want running", task.Task, task.State)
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

// A retry or a restart of a step of a role the deployment defines starts that role: the
// architect's retry of an issue held from step for its checker's failed claim restarts the checker
// and puts the issue back at step; the operator's restart of the checker on an issue at step
// restarts it, and a restart of a role that works no step of it is refused; and a person's todo on
// a root held for its critic's failed claim at its first step starts the critic again at step 1.
func TestARetryOfADeploymentStepRestartsItsRole(t *testing.T) {
	t.Parallel()
	t.Run("the retry of a hold from step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := checkerAtStep2(t, pool)
		applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: root.Key, Role: "checker", Reason: "the pane died"})

		applyRefusingNothing(t, pool, engine, intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Reason: "try again"})

		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 || starts[0].Phase != phase.Step {
			t.Fatalf("the checker's starts after the retry = %+v, want one, of step", starts)
		}
	})

	t.Run("the operator's restart", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := checkerAtStep2(t, pool)

		applyRefusingNothing(t, pool, engine, intake.RestartPhase{Issue: root.Key, Role: "checker"})
		if starts := roleStartsOf(t, pool, root.Key, "checker"); len(starts) != 1 {
			t.Fatalf("the checker's starts after its restart = %+v, want one", starts)
		}
		result := applyFacts(t, pool, engine)("restart-linter", intake.RestartPhase{Issue: root.Key, Role: "linter"})
		if result.Refusal == nil || result.Refusal.Code != "PHASE_NOT_RESTARTED" {
			t.Fatalf("the restart of the linter = %+v, want PHASE_NOT_RESTARTED", result.Refusal)
		}
	})
	t.Run("a todo on a failed claim at its critic's first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 1, map[string]string{"critic": "review"}, "critic", "implementer")
		applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: root.Key, Role: "critic", Reason: "the process ended"})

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
// checker that runs the issue's step holds the issue from step, and the held notice names the
// checker; the held notice of an issue held from step (HeldNotice) names its running role; and the
// checker's pass writes one phase-finished notice, which names the checker.
func TestAHeldStepOfTheDeploymentNamesItsRole(t *testing.T) {
	t.Parallel()
	t.Run("the checker's failed claim", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

		applyRefusingNothing(t, pool, engine, intake.ClaimFailed{Issue: root.Key, Role: "checker", Reason: "the pane died"})

		if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Step {
			t.Fatalf("%s stands in %s with hold %+v, want held from step", root.Key, issue.Phase, issue.Hold)
		}
		if roles := rolesOf(noticesOf(t, pool, root.Key, "held")); len(roles) != 1 || roles[0] != "checker" {
			t.Fatalf("the held notices name %v, want the checker once", roles)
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
// it with the six but the tester, whose claim that check spares; a child moved to icebox suspends
// it (a backlog stops a child and keeps it in the workflow, R36 of dispatch://INFRA-3570/spec); and
// a root's close, a person's done after its merge, suspends it as its tree lingers.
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
	t.Run("a child moved to icebox", func(t *testing.T) {
		pool := migratedPool(t)
		applyRefusingNothing(t, pool, closingTree(t, pool, ""), intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "sjawhar/legion", Seq: 2,
			Type: "issue.updated", Status: "icebox", Title: "child", Parent: "LEGION-208", Rank: "V"})
		wantEachRole(t, superviseRequests(t, pool, "end_session"), "LEGION-209", "")
		if closed := superviseRequests(t, pool, "issue_close"); len(closed) != 0 {
			t.Fatalf("issue_close rows %v, want none for a move to icebox", closed)
		}
	})
	t.Run("a root", func(t *testing.T) {
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Merging)
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
		seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "root-checker", Verdict: "pass"})
		applyRefusingNothing(t, pool, deploymentEngine(), intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42"},
			intake.DispatchIssue{Key: root.Key, ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.closed", Status: "done", Title: "root", Rank: "U"})
		wantEachRole(t, superviseRequests(t, pool, "end_session"), root.Key, "")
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

// assertNoWorkerEndQueued fails unless the outbox holds, for key, no row that ends, closes or
// retires a worker (end_session, tree_close, issue_close, retire_task, each an op a writer can
// queue: record.SuperviseOp) and no worker-died notice: what a boot that stopped a task, or held
// it for a lost role, would have written. when names the act the test read it after.
func assertNoWorkerEndQueued(t *testing.T, pool *pgxpool.Pool, key, when string) {
	t.Helper()
	for _, op := range []string{"end_session", "tree_close", "issue_close", "retire_task"} {
		if rows := superviseRowsOf(t, pool, key, op); len(rows) != 0 {
			t.Fatalf("%s queued the %s rows %+v of %s, want none: it stops no task", when, op, rows, key)
		}
	}
	if died := noticesOf(t, pool, key, "worker-died"); len(died) != 0 {
		t.Fatalf("%s told the worker-died notices %+v of %s, want none: no start of a lost role was due", when, died, key)
	}
}
