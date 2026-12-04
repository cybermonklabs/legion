package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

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
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", string(tc.role))
			if _, err := pool.Exec(t.Context(), "update plan_steps set type = $2 where issue = $1 and task = 'a' and position = 2", root.Key, tc.typ); err != nil {
				t.Fatalf("store the type of %s: %v", tc.role, err)
			}
			move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})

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

// A summary a role the deployment defines gives with a completion that names no handoff record is
// carried whole: in `implementer checker`, the checker's fail with a summary of 1,500 UTF-16 units
// gives the implementer's task a report_summary block of that whole summary with no rest, and the
// checker's pass, after the implementer reports again, gives the architect a phase-finished notice
// whose summary is the whole summary and whose words object counts no rest for it.
func TestADeploymentRolesSummaryWithNoHandoffRecordIsCarriedWhole(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "checker")
	if _, err := pool.Exec(t.Context(), "update plan_steps set type = 'testing' where issue = $1 and task = 'a' and position = 2", root.Key); err != nil {
		t.Fatalf("store the type of the checker: %v", err)
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, "", record.PhaseRow{})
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
	report := PhaseAssignment(issue, WorkingCopy(issue, nil), checker, nil, PhaseMove{}).ReportSummary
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

	fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "linter", Claim: "linter-claim", Summary: "Linted.", Commit: stepHead,
		Verdict: "pass", HandoffVersion: 1}
	if result := applyFacts(t, pool, engine)("linter-pass", fact); result.Refusal == nil || result.Refusal.Code != "HANDOFF_NOT_CURRENT_PHASE" {
		t.Fatalf("the linter's pass at the checker's step = %+v, want HANDOFF_NOT_CURRENT_PHASE", result.Refusal)
	}
	assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))

	stepVerdict(t, pool, engine, root.Key, "checker", "pass", "All clear.")
	assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
}

// This release walks one step of a role the deployment defines in a task: the table of a line
// moves by phases, so two steps that both run as step would read as one place. The walks of a run
// whose stored plan rows hold such a task (readWalks, whose walkOfTask every reader of a run's
// walks reads) are refused, naming both steps; a task with one such step beside Legion's own is
// walked, on its stored line.
func TestATaskWithTwoStepsOfStepIsNoWalkOfThisRelease(t *testing.T) {
	t.Parallel()
	// walkOf is the walk of task a, the one task of LEGION-208's run whose plan rows hold it on the
	// steps roles.
	walkOf := func(t *testing.T, roles ...string) (Walk, error) {
		t.Helper()
		pool := migratedPool(t)
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, roles...)
		tx, err := pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(t.Context())
		_, walks, err := readWalks(t.Context(), record.NewStore(), tx, root)
		if err != nil {
			return Walk{}, err
		}
		if len(walks) != 1 {
			t.Fatalf("the walks of `%s` = %+v, want the one of task a", strings.Join(roles, " "), walks)
		}
		return walks[0], nil
	}
	if _, err := walkOf(t, "implementer", "checker", "linter"); err == nil || !strings.Contains(err.Error(), "steps 2 (checker) and 3 (linter) of task a both run as step") {
		t.Fatalf("the walk of `implementer checker linter`: %v, want it refused naming steps 2 and 3", err)
	}
	w, err := walkOf(t, "implementer", "checker", "reviewer")
	if want := []phase.Phase{phase.Implementing, phase.Step, phase.Reviewing, phase.Retro, phase.Merging}; err != nil || !w.Stored || !slices.Equal(w.Line, want) {
		t.Fatalf("the walk of `implementer checker reviewer` = %+v, %v; want it taken on the stored line %v", w, err, want)
	}
}
