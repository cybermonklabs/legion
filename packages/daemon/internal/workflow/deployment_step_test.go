package workflow

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// checker's at step 2 of `implementer checker`, the role read with the issue (record.Issue.WorkerAt).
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
		engine := returnEngine()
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

		fact := intake.HandoffComplete{Generation: 1, Issue: root.Key, Role: "checker", Claim: "checker-claim", Summary: "Checked again.", Commit: stepHead,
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
		engine := returnEngine()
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
			engine := returnEngine()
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
	engine := returnEngine()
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

	if got, held := agentVersions(t, pool, root.Key, root.Key, "linter"); !held || !reflect.DeepEqual(got, took3) {
		t.Fatalf("the linter's holder record after entering step 3 = %v (held %t), want its own at %v", got, held, took3)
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
