package workflow

import (
	"context"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/texts"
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
// whose task carries the role's report under its own name, not the tester's; the failed step's
// record says failed, returned to 1; a failed step of the type review counts a review round. The
// role's pass, of the task's last step, moves the task to its merge, starts the merger, gives the
// implementer the retro beside the merge as a task of no phase, and tells the architect in a
// phase-finished notice that names the role.
func TestADeploymentRoleOfAnyTypeStartsAndReports(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role   claim.Role
		typ    string
		rounds int
	}{
		{"checker", "testing", 0},
		{"critic", "review", 1},
		{"audit", "security", 0},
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
			if got := issueOf(t, pool, engine, root.Key).WorkerAt(phase.Step); got != tc.role {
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
			told := readTaskOf(t, starts[len(starts)-1].Task)
			if told.fields["report_step"] != "2" || told.fields["report_role"] != string(tc.role) || told.fields["report_verdict"] != "fail" {
				t.Fatalf("the implementer's task fields = %v, want report_step 2, report_role %s and report_verdict fail", told.fields, tc.role)
			}
			if summary := told.block(t, "report_summary"); summary.text != "The check found a gap." || summary.attrs["by"] != string(tc.role) {
				t.Fatalf("the implementer's report_summary block = %+v, want the %s's words, by the %s", summary, tc.role, tc.role)
			}
			if verdict, tester := told.fields["tester_verdict"]; tester {
				t.Fatalf("the implementer's task names tester_verdict %q, want none: the report is the %s's", verdict, tc.role)
			}
			if end := lastEndOfStep(t, pool, root.Key, 2); resultOf(end) != "failed" || end.ReturnedTo == nil || *end.ReturnedTo != 1 {
				t.Fatalf("the end of step 2 = %+v, want failed, returned to 1", end)
			}
			if counts := taskCounts(t, pool, engine, root.Key, root.Generation); counts.Rounds != tc.rounds {
				t.Fatalf("the task's rounds = %d, want %d", counts.Rounds, tc.rounds)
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

// A summary a role the deployment defines gives with a completion that names no handoff record is
// carried whole: in `implementer checker`, under a deployment that defines the checker
// (deploymentEngine), the checker's fail with a summary of 1,500 UTF-16 units gives the
// implementer's task a report_summary block of that whole summary with no rest, and the checker's
// pass, after the implementer reports again, gives the architect a phase-finished notice whose
// summary is the whole summary and whose words object counts no rest for it.
func TestADeploymentRolesSummaryWithNoHandoffRecordIsCarriedWhole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	failed, passed := strings.Repeat("a", 1500), strings.Repeat("b", 1500)

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "built", "impl-1")
	stepVerdict(t, pool, engine, root.Key, "checker", "fail", failed)
	assertWalksAt(t, pool, engine, root.Key, phase.Implementing, stepPlace(1))
	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) == 0 {
		t.Fatalf("the implementer has no start after the checker's fail")
	}
	summary := readTaskOf(t, starts[len(starts)-1].Task).block(t, "report_summary")
	if summary.text != failed || summary.attrs["by"] != "checker" {
		t.Fatalf("the implementer's report_summary block = %d units, by %q, want the checker's whole summary of %d units", len(summary.text), summary.attrs["by"], len(failed))
	}
	if rest, cut := summary.attrs["rest"]; cut {
		t.Fatalf("the implementer's report_summary block names rest %q, want none: the completion names no handoff record", rest)
	}

	stepReports(t, pool, engine, root.Key, claim.RoleImplementer, "fixed", "impl-2")
	stepVerdict(t, pool, engine, root.Key, "checker", "pass", passed)
	finished := noticesOf(t, pool, root.Key, "phase-finished")
	if len(finished) == 0 {
		t.Fatalf("the outbox holds no phase-finished notice after the checker's pass")
	}
	last := finished[len(finished)-1]
	meta, held := last.Words["summary"]
	if last.Role != "checker" || last.Summary != passed || !held || meta.Rest != 0 || meta.More {
		t.Fatalf("the notice of the checker's pass = role %q, summary of %d units, words %+v, want the checker's whole summary of %d units and its words with no rest",
			last.Role, len(last.Summary), last.Words, len(passed))
	}
}

// A summary is bounded at texts.Summary where the completion names a handoff record, whose
// reference is where a reader reads the rest: of a 1,500-unit summary, the phase-finished notice of
// a tester's completion that names one carries 1,000 units with a rest of 500 counted in its words
// object, beside the handoff's phase word `test`, and the report_summary of the task a role the
// deployment defines gives, whose row names one, carries 1,000 units with a rest of 500.
func TestASummaryWithAHandoffRecordIsBoundedAtTheSummaryLimit(t *testing.T) {
	t.Parallel()
	summary := strings.Repeat("a", 1500)
	now := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)

	tester := record.PhaseRow{Role: claim.RoleTester, HandoffRecord: "test-1", HandoffVersion: 1, Verdict: "pass", Summary: summary, CompletedAt: now}
	finished, ok := NoticeFor("LEGION-208", TriggerTesterPassed, phase.Testing, phase.Reviewing, tester, "", claim.RoleTester, now).(texts.PhaseFinishedRecord)
	if !ok {
		t.Fatalf("NoticeFor of a tester's pass is not a phase-finished record")
	}
	if finished.Summary != summary[:texts.Summary] || finished.Words["summary"].Rest != len(summary)-texts.Summary || finished.HandoffPhase != "test" {
		t.Errorf("the notice of a tester's pass naming a handoff record = summary of %d units, words %+v, handoff phase %q, want %d units, a rest of %d and handoff phase test",
			texts.Units(finished.Summary), finished.Words, finished.HandoffPhase, texts.Summary, len(summary)-texts.Summary)
	}

	issue := record.Issue{Key: "LEGION-208", Title: "root", Phase: phase.Implementing}
	checker := record.PhaseRow{Role: "checker", HandoffRecord: "checker-1", HandoffVersion: 1, Verdict: "fail", Summary: summary, CompletedAt: now}
	assignment, err := PhaseAssignment(issue, WorkingCopy(issue, nil), checker, nil, PhaseMove{})
	if err != nil {
		t.Fatal(err)
	}
	report := assignment.ReportSummary
	if report == nil {
		t.Fatalf("PhaseAssignment of a checker's report that names a handoff record carries no report_summary")
	}
	if report.Text != summary[:texts.Summary] || report.Rest != len(summary)-texts.Summary {
		t.Errorf("the report_summary of a task carrying a checker's report that names a handoff record = %d units with a rest of %d, want %d units with a rest of %d",
			texts.Units(report.Text), report.Rest, texts.Summary, len(summary)-texts.Summary)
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

	checker := wakeTokenOf(t, root.Key, "checker")
	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: checker, Summary: "The plan misses a case.", Commit: stepHead,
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
// every task's (its control: startAgent naming the claim of issue.WorkerAt(at), the checker's).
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
// (record.Issue.StepIsOf). It is refused HANDOFF_NOT_CURRENT_PHASE and moves nothing. The control
// is the checker's own pass, which moves the task to its retro.
func TestAReportOfADeploymentRoleThatRunsNoStepThereMovesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Step)
	seedStepsAt(t, pool, root.Key, root.Generation, 2, map[string]string{"checker": "testing"}, "implementer", "checker")

	// The real claim of the linter: the step-worker fence takes only the claim that runs a step.
	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "linter", Claim: wakeTokenOf(t, root.Key, "linter"), Summary: "Linted.", Commit: stepHead,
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
	// The role's real claim: the step-worker fence takes only the claim that runs the step.
	fact := intake.HandoffComplete{Generation: 1, Issue: key, Role: role, Claim: wakeTokenOf(t, key, role), Summary: summary, Commit: stepHead,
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
		if got := issueOf(t, pool, engine, root.Key).WorkerAt(phase.Step); got != "linter" {
			t.Fatalf("the running role = %q, want linter", got)
		}
		if starts := roleStartsOf(t, pool, root.Key, "linter"); len(starts) != 1 {
			t.Fatalf("the linter's starts = %+v, want one", starts)
		}

		// The checker's real claim: the step-worker fence takes only the claim that runs a step, so a
		// made-up claim would be refused before the late completion's own rule is reached.
		fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: wakeTokenOf(t, root.Key, "checker"), Summary: "Checked again.", Commit: stepHead,
			Verdict: "pass", HandoffVersion: 1}
		applyFacts(t, pool, engine)("checker-late", fact)
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		if got := issueOf(t, pool, engine, root.Key).WorkerAt(phase.Step); got != "linter" {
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
// it is refused naming the two nearest and who names one with returnTo, the role running the
// issue's phase, and nothing moves; with one earlier step that runs as step, the move goes there
// and starts its role. The earlier steps are counted before where the task stands in the issue's
// phase (Walk.placeIn): a task at no act whose issue already stands in accepting stands at the
// place of the acceptance so backwardPlace finds the two earlier steps, yet no role runs accepting,
// so the move gets the role refusal instead of naming returnTo; while the task of a held issue
// stands at no place of held, so no backward row of held serves the move, which is the refusal it gets.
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
		noAct    bool
		held     bool
		two      []record.TaskPlace
		returnTo record.TaskPlace
		refused  string
	}{
		{name: "two earlier steps", words: twoEarlier, two: []record.TaskPlace{stepPlace(2), stepPlace(3)},
			refused: fmt.Sprintf(refusal, "2 (checker)", "3 (linter)", "the architect")},
		{name: "three earlier steps, the two nearest named", words: []string{"implementer", "checker", "critic", "linter", "acceptance:owner"},
			two: []record.TaskPlace{stepPlace(3), stepPlace(4)}, refused: fmt.Sprintf(refusal, "3 (critic)", "4 (linter)", "the architect")},
		{name: "a task at no place in accepting", words: twoEarlier, noAct: true, two: []record.TaskPlace{stepPlace(2), stepPlace(3)},
			refused: "a backward move is the role running the issue's phase: accepting of LEGION-208 is no role's, so the architect's move to step changed nothing"},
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
				return record.NewStore().MoveTask(t.Context(), tx, root.Key, root.Generation, "a", tc.place, record.TaskRunning)
			})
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

// A step whose role neither the deployment nor the plan in force defines stops its task where the
// task would start it: in `implementer checker`, the implementer's completion starts no checker,
// the task stops naming step 2 and the checker, the issue is held from implementing for the
// stopped task, and the owner is told once, in a task-stopped notice that names the checker.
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
	want := &record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped, Since: new(stepClock)}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || !reflect.DeepEqual(issue.Hold, want) {
		t.Fatalf("%s stands in %s with hold %+v, want held %+v", root.Key, issue.Phase, issue.Hold, want)
	}
	stopped := noticesOf(t, pool, root.Key, "task-stopped")
	wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: root.Key, Role: "checker", Phase: phase.Implementing, Task: "a",
		Cause: texts.TaskStoppedLostRole, Step: 2}
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0], wantNotice) {
		t.Fatalf("the task-stopped notices = %+v, want the one %+v", stopped, wantNotice)
	}
}

// A move back out of merging onto a step whose role the deployment no longer defines stops the
// task where it stands, naming that step, and ends the open retro beside the merge of its run as
// any move back out of merging ends it (endRetroAtReturn): stopped, with the cause return.
// LEGION-208 walks `implementer checker reviewer` under a deployment that defines the checker, on
// the line of the retro beside the merge (its run starts in this release), into merging, which
// starts the merger and opens the retro beside it. Under a deployment that no longer defines the
// checker, the merger's move back to step 2, the checker's, starts no checker: task a stops at its
// merge naming step 2 and the checker, the issue is held from merging for the stopped task, and
// the run's retro beside the merge is ended stopped by the return.
//
// The fault it catches is a lost-role stop on that move that leaves the retro beside the merge
// open, though the merger sent the work back (its control: transition's lost-role stop without
// endRetroAtReturn, under which the run's retro is still open after the stop).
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
	mustTake(t, "the failure of the checker's claim", applyFacts(t, pool, deploymentEngine())("checker-failed", failedClaim(root.Key, deploymentChecker)))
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
// the checker's step stops the task (TestAStepWhoseRoleTheDeploymentLostStopsTheTask).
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
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	seedStepsAt(t, pool, cwParent, waiting.Generation, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")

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
	wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: cwParent, Role: deploymentChecker, Phase: phase.Step, Task: "a",
		Cause: texts.TaskStoppedLostRole, Step: 2}
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0], wantNotice) {
		t.Fatalf("the task-stopped notices = %+v, want the one %+v", stopped, wantNotice)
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
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	seedStepsAt(t, pool, cwParent, waiting.Generation, 3, map[string]string{string(deploymentChecker): "testing"}, "implementer", string(deploymentChecker), "reviewer")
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

// A return out of awaiting_children of a parent whose two tasks each hold a start of their own
// writes the issue once, after both tasks are back, and only then stops the task whose return
// lands on a step whose role the deployment no longer defines. LEGION-208 shows todo and waits in
// awaiting_children. Task a, `implementer checker reviewer`, holds the start of reviewing at step
// 3; task b, `implementer reviewer`, holds the start of implementing at step 1; c needs both. a's
// return on an open pull request lands on step 2, the checker's, which the deployment no longer
// defines; b's return goes back to implementing. The return applies: nobody starts the checker,
// a stops at step 2 naming the checker, and its owner is told once; b's implementer starts once,
// at implementing; no task holds a start; and LEGION-208 stands in implementing, where b runs,
// with no wait. Dispatch is written in_progress over todo once.
//
// The fault it catches is a stop in the middle of the return (its control: goBack stopping a at
// once, under which the stop writes LEGION-208 in awaiting_children with no wait, since b still
// holds its start, and the issues table refuses that row, issues_children_wait_shape).
func TestAReturnOfTwoTasksOntoALostStepWritesTheIssueOnceAndStopsTheTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := lostChecker()
	waiting := cwSeedWaiting(t, pool, cwParent, phase.Reviewing)
	if _, err := pool.Exec(t.Context(), "update issues set status = 'todo', dispatch_status = 'todo' where key = $1", cwParent); err != nil {
		t.Fatalf("record %s showing todo: %v", cwParent, err)
	}
	seedTasks(t, pool, cwParent, waiting.Generation,
		planTask{id: "a", steps: []string{"implementer:a", string(deploymentChecker), "reviewer"}, agents: []claim.Agent{"impl-a", "checker", "reviewer"},
			state: record.TaskRunning, place: stepPlace(3)},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"test-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and role = $2", cwParent, string(deploymentChecker)); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		if err := records.SetHeldStart(t.Context(), tx, cwParent, waiting.Generation, "a",
			record.HeldStart{Start: phase.Reviewing, Task: waiting.ChildrenWait.Task, Reason: waiting.ChildrenWait.Reason}); err != nil {
			return err
		}
		return records.SetHeldStart(t.Context(), tx, cwParent, waiting.Generation, "b", record.HeldStart{Start: phase.Implementing, Task: "Do b.",
			Reason: "the first step of b came due while these Dispatch children of " + cwParent + " were open: " + cwChild + " (todo)"})
	})

	returnsFromChildren(t, pool, engine, cwParent)

	if starts := roleStartsOf(t, pool, cwParent, deploymentChecker); len(starts) != 0 {
		t.Fatalf("the return started the checker %+v, want none: the deployment no longer defines it", starts)
	}
	const why = "step 2 names the role checker, which the deployment no longer defines"
	tasks := tasksOf(t, pool, engine, cwParent)
	if a := tasks["a"]; a.State != record.TaskStopped || a.StoppedReason != why || a.Place != stepPlace(2) {
		t.Fatalf("task a after the return = %s (%q) at %+v, want stopped at step 2 with %q", a.State, a.StoppedReason, a.Place, why)
	}
	assertRuns(t, tasks, "b", stepPlace(1))
	for _, id := range []string{"a", "b"} {
		if held := tasks[id].HeldStart; held != (record.HeldStart{}) {
			t.Fatalf("task %s after the return holds the start %+v, want none: the return clears each start it sends", id, held)
		}
	}
	if starts := startsOfTask(t, pool, cwParent, claim.RoleImplementer, "b"); len(starts) != 1 || starts[0].Phase != phase.Implementing {
		t.Fatalf("the implementer's starts of task b after the return = %+v, want one, of implementing", starts)
	}
	// Task c needs task a, so it waits for the stopped task, and the notice names it.
	stopped := noticesOf(t, pool, cwParent, "task-stopped")
	wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: cwParent, Role: deploymentChecker, Phase: phase.Step, Task: "a",
		Cause: texts.TaskStoppedLostRole, Step: 2, Waiting: []string{"c"}}
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0], wantNotice) {
		t.Fatalf("the task-stopped notices = %+v, want the one %+v", stopped, wantNotice)
	}
	if back := issueOf(t, pool, engine, cwParent); back.Phase != phase.Implementing || back.Hold != nil || back.ChildrenWait != nil || back.Status != PhaseStatus(phase.Implementing) {
		t.Fatalf("%s after the return stands in %s with hold %+v and status %q, holding %+v, want implementing with %q, where b runs, holding no start",
			cwParent, back.Phase, back.Hold, back.Status, back.ChildrenWait, PhaseStatus(phase.Implementing))
	}
	if got, want := statusWrites(t, pool, cwParent), []record.StatusWrite{record.OrdinaryStatusWrite(PhaseStatus(phase.Step), "todo", "")}; !slices.Equal(got, want) {
		t.Fatalf("the return's status writes = %+v, want %+v: the status of step over the todo the record shows, once", got, want)
	}
}

// The owner's stop_task of a task at a step of a role the deployment defines names that role, the
// one the plan gives the step (record.Issue.WorkerAt), where the phase step names none: at step 2 of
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
	wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: root.Key, Role: deploymentChecker, Phase: phase.Step, Task: "a",
		Cause: texts.TaskStoppedByOwner, StoppedBy: stop.By}
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0], wantNotice) {
		t.Fatalf("the task-stopped notices = %+v, want the one %+v", stopped, wantNotice)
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
	if task := taskOf(t, pool, engine, "LEGION-209"); task.State != record.TaskStopped || task.StoppedReason != why {
		t.Fatalf("task a = %s stopped with %q, want stopped with %q", task.State, task.StoppedReason, why)
	}
	stopped := noticesOf(t, pool, "LEGION-209", "task-stopped")
	wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: "LEGION-209", Role: deploymentChecker, Phase: phase.Admitted, Task: "a",
		Cause: texts.TaskStoppedLostRole, Step: 1}
	if len(stopped) != 1 || !reflect.DeepEqual(stopped[0], wantNotice) {
		t.Fatalf("the task-stopped notices = %+v, want the one %+v", stopped, wantNotice)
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
			wantNotice := record.Notice{Kind: texts.TaskStopped, Issue: root.Key, Role: "checker", Phase: held.Hold.From, Task: "a",
				Cause: texts.TaskStoppedLostRole, Step: 1}
			if len(stopped) != told+1 || !reflect.DeepEqual(stopped[told], wantNotice) {
				t.Fatalf("the task-stopped notices = %+v, want one more after the todo: %+v", stopped, wantNotice)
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
		return New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), ReviewRoundCap: 3, Linger: time.Hour,
			ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories, Clock: func() time.Time { return stepClock }}, nil)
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

	result := applyFacts(t, pool, engine)("reviewer-late", intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: claim.RoleReviewer,
		Claim: reviewer, Summary: "Approved.", Commit: stepHead, HandoffRecord: "review-1", HandoffVersion: 1})

	if result.Refusal != nil {
		t.Fatalf("the reviewer's late completion = %+v, want it taken", result.Refusal)
	}
	if row := roleRowOf(t, pool, engine, root.Key, claim.RoleReviewer); row.HandoffRecord != "review-1" || row.LastHandoff != "review-1" {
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
// a root whose stopped task's first step is the critic's starts the critic again at step 1.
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
		issue := record.Issue{Key: "LEGION-208", Phase: phase.Held, Hold: &record.Hold{From: phase.Step},
			Running: []record.RunningStep{{Task: "a", Place: stepPlace(2), Role: "checker", Phase: phase.Step, Agent: "checker"}}}
		got, err := HeldNotice(context.Background(), record.NewStore(), nil, issue)
		if err != nil || got.Role != "checker" || got.Phase != phase.Step {
			t.Fatalf("HeldNotice of an issue held from step = %+v (%v), want the checker's, of step", got, err)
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
	engine := closingTree(t, pool, "")
	seedStepsPlan(t, pool, "LEGION-209", 7, "implementer")
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().MoveTask(t.Context(), tx, "LEGION-209", 7, "a", record.TaskPlace{Kind: record.PlaceMerge}, record.TaskRunning)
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
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleMerger, Claim: "merger", HandoffCommit: "head"})
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: "checker", Claim: "root-checker", Verdict: "pass"})
	// No production check, which would hold the tree's close open past the linger.
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateOff.Steps(), Linger: time.Hour, Repositories: testRepositories,
		Clock: func() time.Time { return stepClock }}, nil)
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

// The owner's stop_task while a role the deployment defines runs stops that role's process and
// names it in the notice.
func TestAStopReachesTheDeploymentRoleThatRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := checkerAtStep2(t, pool)

	if result := applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")); result.Refusal != nil {
		t.Fatalf("the owner's stop was refused: %+v", result.Refusal)
	}

	if stops := superviseRequests(t, pool, "step_stop"); stops[root.Key+"/checker"] != 1 {
		t.Fatalf("step_stop rows %v, want one for the checker", stops)
	}
	if roles := rolesOf(noticesOf(t, pool, root.Key, "task-stopped")); len(roles) != 1 || roles[0] != "checker" {
		t.Fatalf("the task-stopped notices name %v, want the checker once", roles)
	}
}

// closingTree seeds the root LEGION-208 implementing at generation 7 and its child LEGION-209
// awaiting its merge on sjawhar/legion#43, the child's checker having run (its phases row), and
// answers an engine whose production check is checkRole ("" for none).
func closingTree(t *testing.T, pool *pgxpool.Pool, checkRole claim.Role) *Engine {
	t.Helper()
	seedMergingChild(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 7, Status: "in_progress", Rank: "U", LastDispatchSeq: 1})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-209", Role: "checker", Claim: "child-checker", Verdict: "pass"})
	now := time.Date(2026, 9, 23, 4, 0, 0, 0, time.UTC)
	return New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: checkRole,
		Repositories: testRepositories, Clock: func() time.Time { return now }}, nil)
}

// stepRoleOf is key's running role at step as the store reads it (record.Issue.WorkerAt).
func stepRoleOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) claim.Role {
	t.Helper()
	return issueOf(t, pool, engine, key).WorkerAt(phase.Step)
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
