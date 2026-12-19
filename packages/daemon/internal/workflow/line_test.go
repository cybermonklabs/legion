package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// ownersLine is the line of the owner's plan seedOwnersPlan writes: an implementer, a reviewer,
// then Legion's own retro and merge.
var ownersLine = []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}

// seedOwnersPlan writes the plan key's owner gave for its run generation: version 2, one task a
// whose steps are `implementer reviewer`, waiting at no act.
func seedOwnersPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	v := record.PlanVersion{Issue: key, Generation: generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: key, Generation: generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: key, Generation: generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: key, Generation: generation, Task: "a", Position: 2, Role: "reviewer", Type: "review"},
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})
}

// walkOf is the walk engine reads of key as the store holds it now.
func walkOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) Walk {
	t.Helper()
	var w Walk
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", key, err, issue != nil)
		}
		s, err := firstScope(ctx, tx, engine, *issue)
		w = s.walk
		return err
	})

	return w
}

// An issue whose run has no plan rows walks today's line, phase.Order, and the table of that line
// is today's (TestAWalkWithNoPlanRowsMovesByTodaysTable): what an admitted issue walks before its
// first step writes its rows. Plan rows of another run of the issue are not its run's. Once its run
// has rows, the walk is theirs: the task, its steps, its line, and where the task stands.
func TestAWalkWithNoRowsIsTodaysLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedOwnersPlan(t, pool, root.Key, 0)

	w := walkOf(t, pool, engine, root.Key)
	if w.Stored || w.Task != "default" || !slices.Equal(w.Line, phase.Order) || len(w.Steps) != 5 || w.Steps[0].Role != "planner" || w.Steps[4].AgentKey != "owner" {
		t.Fatalf("the walk of %s with no plan rows of its run = %+v, want today's line %v on today's five steps of the task default, not stored", root.Key, w, phase.Order)
	}

	seedOwnersPlan(t, pool, root.Key, root.Generation)
	w = walkOf(t, pool, engine, root.Key)
	if !w.Stored || w.Task != "a" || !slices.Equal(w.Line, ownersLine) || len(w.Steps) != 2 || w.State != record.TaskWaiting || w.Place != (record.TaskPlace{}) {
		t.Fatalf("the walk of %s with its run's plan = %+v, want task a on %v, waiting at no act", root.Key, w, ownersLine)
	}
}

// A step of a role the deployment defines runs as the phase step, whatever its type: the walk of
// the stored steps `implementer checker linter`, whose checker does review work and whose linter
// does work of a type of the deployment's own, is the implementer's phase, step two times, then
// Legion's own retro and merge. The line is read from each step's role, never from its type.
func TestAWalkOfDeploymentStepsRunsThemAsStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Implementing)
	v := record.PlanVersion{Issue: root.Key, Generation: root.Generation, Version: 2, ArtifactID: "plan-artifact", Source: record.PlanSourceOwner,
		GivenBy: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), GivenAt: stepClock}
	task := record.PlanTask{Issue: root.Key, Generation: root.Generation, Task: "a", PlanVersion: 2, BlockText: "Build the widget.", State: record.TaskWaiting}
	steps := []record.PlanStep{
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 1, Role: "implementer", Type: "implementation"},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 2, Role: "checker", Type: "review"},
		{Issue: root.Key, Generation: root.Generation, Task: "a", Position: 3, Role: "linter", Type: "security"},
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlan(t.Context(), tx, v, []record.PlanTask{task}, steps)
	})

	w := walkOf(t, pool, engine, root.Key)
	want := []phase.Phase{phase.Implementing, phase.Step, phase.Step, phase.Retro, phase.Merging}
	if !w.Stored || !slices.Equal(w.Line, want) || len(w.Steps) != 3 {
		t.Fatalf("the walk of %s with the steps implementer checker linter = %+v, want the line %v", root.Key, w, want)
	}
}

// taskStands says why key's task does not stand at place in state with issues.phase the phase
// that place derives, nil when it does. The phase and the task's row are read in one select, so
// the two are the store's at one moment; want is the phase the move should have reached, which
// holds the derivation (record.PhaseAt) to the line as well as to itself. An issue in verifying
// stands over its merged task done at its merge, which derives done (writeIssueOn).
func taskStands(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, place record.TaskPlace, state record.TaskState, want phase.Phase) error {
	t.Helper()
	var got string
	var stood record.TaskPlace
	var stoodState record.TaskState
	if err := pool.QueryRow(t.Context(), `select i.phase, t.running_kind, t.position, t.state from issues i
		join plan_tasks t on t.issue = i.key and t.generation = i.generation where i.key = $1`, key).
		Scan(&got, &stood.Kind, &stood.Position, &stoodState); err != nil {
		return fmt.Errorf("read the phase and the task of %s: %w", key, err)
	}
	if stood != place || stoodState != state {
		return fmt.Errorf("the task of %s stands at %+v, %s; want %+v, %s", key, stood, stoodState, place, state)
	}
	derived := record.PhaseAt(walkOf(t, pool, engine, key).Line, stood, stoodState)
	over := phase.Phase(got) == phase.Verifying && derived == phase.Done
	if phase.Phase(got) != derived && !over || phase.Phase(got) != want {
		return fmt.Errorf("issues.phase of %s = %s with its task at %+v, %s, which derives %s; want %s", key, got, stood, stoodState, derived, want)
	}
	return nil
}

func leaveAs(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, status string) {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		return engine.leave(ctx, tx, *issue, status, "a test")
	})

}

// The task's place and issues.phase move in one write: after each move of an issue with plan rows,
// the phase the store holds is the one the task's place derives. A root and a
// child with the plan `implementer reviewer` each walk it from admitted to their merge, which the
// review's approval, the pass of the last step, moves them into with the retro beside it, and then
// leave as done: the root through its linger (beginLinger), the child through its own write
// (leave). A root and a child parked at backlog in the middle of their first step leave before
// their task is done: the task is left at that step, and the phase it derives is done, the phase of
// an issue out of the workflow. The control writes issues.phase done and leaves the task's row
// running at its merge, and the check fails.
func TestTheTaskPlaceAndThePhaseMoveInOneWrite(t *testing.T) {
	t.Parallel()
	moves := []struct {
		trigger TriggerKind
		place   record.TaskPlace
		phase   phase.Phase
	}{
		{TriggerGateOpened, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, phase.Implementing},
		{TriggerImplementationReady, record.TaskPlace{Kind: record.PlaceStep, Position: 2}, phase.Reviewing},
		{TriggerReviewApproved, record.TaskPlace{Kind: record.PlaceMerge}, phase.Merging},
	}
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	walkToMerge := func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
		t.Helper()
		if err := taskStands(t, pool, engine, key, record.TaskPlace{}, record.TaskWaiting, phase.Admitted); err != nil {
			t.Fatal(err)
		}
		for _, m := range moves {
			move(t, pool, engine, key, m.trigger, record.TaskPlace{}, record.PhaseRow{})
			if err := taskStands(t, pool, engine, key, m.place, record.TaskRunning, m.phase); err != nil {
				t.Fatalf("after %s: %v", m.trigger, err)
			}
		}
	}
	child := func(t *testing.T, pool *pgxpool.Pool) record.Issue {
		t.Helper()
		seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
		issue := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: "sjawhar/legion", Number: 43,
			Branch: "legion/LEGION-209", HeadSHA: "child-head", Failing: []string{}})
		return issue
	}

	t.Run("a root walked to done through its linger", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		root := stepRoot(t, pool, phase.Admitted)
		seedOwnersPlan(t, pool, root.Key, root.Generation)
		walkToMerge(t, pool, engine, root.Key)
		leaveAs(t, pool, engine, root.Key, "done")
		if err := taskStands(t, pool, engine, root.Key, merge, record.TaskDone, phase.Done); err != nil {
			t.Fatal(err)
		}
		var lingers bool
		if err := pool.QueryRow(t.Context(), "select linger_until is not null from issues where key = $1", root.Key).Scan(&lingers); err != nil || !lingers {
			t.Fatalf("the root lingers = %t (%v), want true: its leave as done is its linger", lingers, err)
		}
	})

	t.Run("a child walked to done through its leave", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		issue := child(t, pool)
		seedOwnersPlan(t, pool, issue.Key, issue.Generation)
		walkToMerge(t, pool, engine, issue.Key)
		leaveAs(t, pool, engine, issue.Key, "done")
		if err := taskStands(t, pool, engine, issue.Key, merge, record.TaskDone, phase.Done); err != nil {
			t.Fatal(err)
		}
	})

	// A leave at a status that is not done takes the issue out before its work is done: its task is
	// left where it stands, not done, and a todo opens a new run with rows of its own.
	stepOne := record.TaskPlace{Kind: record.PlaceStep, Position: 1}
	t.Run("a child parked at backlog in the middle of its first step", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		issue := child(t, pool)
		seedOwnersPlan(t, pool, issue.Key, issue.Generation)
		move(t, pool, engine, issue.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		leaveAs(t, pool, engine, issue.Key, "backlog")
		if err := taskStands(t, pool, engine, issue.Key, stepOne, record.TaskLeft, phase.Done); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a root parked at backlog in the middle of its first step, through its linger", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		root := stepRoot(t, pool, phase.Admitted)
		seedOwnersPlan(t, pool, root.Key, root.Generation)
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		leaveAs(t, pool, engine, root.Key, "backlog")
		if err := taskStands(t, pool, engine, root.Key, stepOne, record.TaskLeft, phase.Done); err != nil {
			t.Fatal(err)
		}
	})

	// A merge that lands while the tree lingers runs no transition: the move writes the issue into
	// verifying itself, with its task done at its merge (closeMerged).
	t.Run("a member of a lingering tree waits in verifying at its merge", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		issue := child(t, pool)
		seedOwnersPlan(t, pool, issue.Key, issue.Generation)
		walkToMerge(t, pool, engine, issue.Key)
		leaveAs(t, pool, engine, "LEGION-208", "done")
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Issue(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			pr, err := engine.store.PullRequestOnBranch(ctx, tx, issue.Key, claim.IssueBranch(issue.Key))
			if err != nil {
				return err
			}
			pr.State = record.PullRequestMerged
			if err := engine.store.PutPullRequest(ctx, tx, *pr); err != nil {
				return err
			}
			s, err := firstScope(ctx, tx, engine, *stored)
			if err != nil {
				return err
			}
			_, err = engine.closeMerged(ctx, tx, s, pr, pr)
			return err
		})

		if err := taskStands(t, pool, engine, issue.Key, merge, record.TaskDone, phase.Verifying); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("control: the phase written alone fails the check", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		issue := child(t, pool)
		seedOwnersPlan(t, pool, issue.Key, issue.Generation)
		walkToMerge(t, pool, engine, issue.Key)
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			stored, err := engine.store.Issue(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			return engine.store.PutStanding(ctx, tx, *stored, record.PhaseCopy{Phase: phase.Done})
		})

		if err := taskStands(t, pool, engine, issue.Key, merge, record.TaskRunning, phase.Done); err == nil {
			t.Fatal("the check passed a phase written without its task: it cannot see a write that skips the task")
		}
	})
}

// A move back is served by the table of the issue's walk, so it reaches only a phase its task's
// line holds: the reviewer of `implementer reviewer` can send the work back to implementing, and a
// move back to testing or planning, which no step of the task runs, is refused and moves nothing.
// The same move to testing of an issue on today's plan is served, as every pair of today's line
// is (TestEveryBackwardEdgeAppliesThroughIntake).
func TestABackwardMoveReachesOnlyThePhasesOfTheTasksLine(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedOwnersPlan(t, pool, root.Key, root.Generation)
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	reviewing := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
	if err := taskStands(t, pool, engine, root.Key, reviewing, record.TaskRunning, phase.Reviewing); err != nil {
		t.Fatal(err)
	}
	back := func(to phase.Phase) intake.Result {
		t.Helper()
		result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "api", "back-to-"+string(to),
			intake.BackwardMove{Issue: root.Key, Requester: claim.RoleReviewer, To: to, Reason: "probe"}, engine, admissionStub{})
		if err != nil {
			t.Fatalf("the move back to %s: %v", to, err)
		}
		return result
	}
	for _, to := range []phase.Phase{phase.Testing, phase.Planning} {
		if result := back(to); refusalCode(result) != "BACKWARD_REFUSED" {
			t.Fatalf("the move back to %s = %+v, want BACKWARD_REFUSED: the task's line holds no %s", to, result.Refusal, to)
		}
		if err := taskStands(t, pool, engine, root.Key, reviewing, record.TaskRunning, phase.Reviewing); err != nil {
			t.Fatalf("after the refused move back to %s: %v", to, err)
		}
	}
	if result := back(phase.Implementing); result.Refusal != nil {
		t.Fatalf("the move back to implementing was refused: %+v", result.Refusal)
	}
	if err := taskStands(t, pool, engine, root.Key, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskRunning, phase.Implementing); err != nil {
		t.Fatalf("after the move back to implementing: %v", err)
	}
}

// A task in another order than today's goes back to a step before it by its own order: with the
// steps `implementer reviewer tester`, the tester runs after the review, and its move back to
// reviewing puts the task at the review's step, from which the approval moves it on to the test
// again and the test's pass to Legion's own merge, with the retro beside it. Each place moves with
// issues.phase in one write.
// The twin: an issue on today's plan (seedAt) walks today's line, where testing comes before
// reviewing, so the tester's same move back to reviewing is refused there and moves nothing.
func TestATaskInAnyOrderGoesBackToAStepBeforeIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer", "tester")
	stands := func(place record.TaskPlace, want phase.Phase) {
		t.Helper()
		if err := taskStands(t, pool, engine, root.Key, place, record.TaskRunning, want); err != nil {
			t.Fatal(err)
		}
	}
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	stands(record.TaskPlace{Kind: record.PlaceStep, Position: 1}, phase.Implementing)
	move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
	stands(record.TaskPlace{Kind: record.PlaceStep, Position: 2}, phase.Reviewing)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	stands(record.TaskPlace{Kind: record.PlaceStep, Position: 3}, phase.Testing)

	result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "api", "tester-back-to-reviewing",
		intake.BackwardMove{Issue: root.Key, Requester: claim.RoleTester, To: phase.Reviewing, Reason: "the review missed a case"}, engine, admissionStub{})
	if err != nil {
		t.Fatalf("the tester's move back to reviewing: %v", err)
	}
	if result.Refusal != nil {
		t.Fatalf("the tester's move back to reviewing was refused: %+v", result.Refusal)
	}
	stands(record.TaskPlace{Kind: record.PlaceStep, Position: 2}, phase.Reviewing)
	move(t, pool, engine, root.Key, TriggerReviewApproved, record.TaskPlace{}, record.PhaseRow{})
	stands(record.TaskPlace{Kind: record.PlaceStep, Position: 3}, phase.Testing)
	move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
	stands(record.TaskPlace{Kind: record.PlaceMerge}, phase.Merging)

	// The twin: an issue on today's plan, in testing, is refused the same move.
	todays := migratedPool(t)
	today := stepRoot(t, todays, phase.Testing)
	seedAt(t, todays, today, phase.Testing)
	result, err = intake.ApplyFact(t.Context(), countedFixturePool(todays), "api", "tester-back-to-reviewing",
		intake.BackwardMove{Issue: today.Key, Requester: claim.RoleTester, To: phase.Reviewing, Reason: "the review missed a case"}, engine, admissionStub{})
	if err != nil {
		t.Fatalf("the tester's move back to reviewing on today's plan: %v", err)
	}
	if refusalCode(result) != "BACKWARD_REFUSED" {
		t.Fatalf("the tester's move back to reviewing on today's plan = %+v, want BACKWARD_REFUSED", result.Refusal)
	}
	if got := issueOf(t, todays, engine, today.Key); got.Phase != phase.Testing {
		t.Fatalf("after the refused move %s stands in %s, want testing", today.Key, got.Phase)
	}
}

// seedTwoDeploymentSteps writes the plan `implementer checker linter` of key's run, checker of the
// type testing and linter of the type review, with its task running at step at, which runs as
// step, and the issue standing there.
func seedTwoDeploymentSteps(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, at int) {
	t.Helper()
	seedStepsAt(t, pool, key, generation, at, map[string]string{"checker": "testing", "linter": "review"}, "implementer", "checker", "linter")
}

// A task moves to the place of the row it takes, not to the first place whose step runs as the
// row's phase: in `implementer checker linter` both checker and linter run as step, so the
// checker's pass moves the task from step 2 to step 3, still in step, and the linter's pass moves
// it on to its retro. A move back from step 3 to step 2 stays in step and is a move back all the
// same: it counts the task a pass under its pair, step-step.
func TestATaskMovesToItsRowsPlaceAndCountsItsReturn(t *testing.T) {
	t.Parallel()
	t.Run("two passes", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedTwoDeploymentSteps(t, pool, root.Key, root.Generation, 2)

		move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(3))
		move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Retro, record.TaskPlace{Kind: record.PlaceRetro})
	})

	t.Run("a move back from step 3 to step 2", func(t *testing.T) {
		pool := migratedPool(t)
		engine := deploymentEngine()
		root := stepRoot(t, pool, phase.Step)
		seedTwoDeploymentSteps(t, pool, root.Key, root.Generation, 3)

		move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
		assertWalksAt(t, pool, engine, root.Key, phase.Step, stepPlace(2))
		if counts := taskCounts(t, pool, engine, root.Key, root.Generation); counts.Pass != 1 || !maps.Equal(counts.BackwardMoves, map[string]int{"step-step": 1}) {
			t.Fatalf("after the move back from step 3 to step 2 the task counts %+v, want pass 1 and step-step 1", counts)
		}
	})
}

// The hook a deployment that writes no `hooks:` key runs (config.DefaultHooks: every fifth move
// back, whatever its pair) fires on the fifth return from one step that runs as step to another,
// as on any other: in `implementer checker linter`, five moves back from the linter's step 3 to
// the checker's step 2 prompt the hook's roles once, naming the move step-step, whose pair the
// daemon counts (phase.MovePairs) and the outbox takes (record.HookPrompt).
func TestTheFifthReturnFromOneStepOfStepToAnotherFiresTheHook(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := deploymentEngine()
	root := stepRoot(t, pool, phase.Step)
	seedTwoDeploymentSteps(t, pool, root.Key, root.Generation, 3)

	for back := 1; back <= 5; back++ {
		move(t, pool, engine, root.Key, TriggerBackward, stepPlace(2), record.PhaseRow{})
		if back < 5 {
			move(t, pool, engine, root.Key, TriggerStepPassed, record.TaskPlace{}, record.PhaseRow{})
		}
	}
	prompts := hookPrompts(t, pool)
	if len(prompts) == 0 {
		t.Fatalf("after five moves back from step 3 to step 2 the hook wrote no prompt")
	}
	for _, prompt := range prompts {
		if prompt.From != phase.Step || prompt.To != phase.Step || prompt.Count != 5 || prompt.Counts["step-step"] != 5 {
			t.Fatalf("the hook prompt = %+v, want the move step-step at its fifth count", prompt)
		}
	}
}

// A move of the task puts its running step at the place it moves to on the issue the caller holds.
// Once the move's writer persists the standing (putScope), a reader of that issue in the same
// transaction reads the running steps a fresh read of the store gives: the implementer's at the
// first step, the reviewer's at the second and the implementer's at the retro, which it works.
func TestAMoveOfTheTaskSetsTheRoleOfItsStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedOwnersPlan(t, pool, root.Key, root.Generation)
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, root.Key)
		if err != nil || issue == nil {
			return fmt.Errorf("read %s: %v (recorded %t)", root.Key, err, issue != nil)
		}
		s, err := engine.standingScope(ctx, tx, *issue)
		if err != nil {
			return err
		}
		for _, move := range []struct {
			to   phase.Phase
			role claim.Role
		}{
			{phase.Implementing, claim.RoleImplementer},
			{phase.Reviewing, claim.RoleReviewer},
			{phase.Retro, claim.RoleImplementer},
		} {
			place, ok := s.walk.PlaceOf(move.to)
			if !ok {
				return fmt.Errorf("the line %v of %s holds no place of %s", s.walk.Line, root.Key, move.to)
			}
			if err := engine.moveTask(ctx, tx, &s, move.to, place, record.TaskRunning); err != nil {
				return err
			}
			if _, err := engine.putScope(ctx, tx, &s); err != nil {
				return err
			}
			read, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			if len(s.issue.Running) != 1 || s.issue.Running[0].Role != move.role || s.issue.Running[0].Phase != move.to ||
				!slices.Equal(s.issue.Running, read.Running) {
				t.Errorf("after the move to %s, the moved issue's running steps = %+v and a fresh read's = %+v, want the %s's step there",
					move.to, s.issue.Running, read.Running, move.role)
			}
		}
		return nil
	})
}

// A move to verifying is checked as a move to done (moveTask): record.PhaseAt derives no
// verifying, so the place and state the move names must derive done. On a stored walk of
// `implementer`, then Legion's retro and merge, the move to verifying of the task running at its
// first step is refused with the error that names the phase that place runs as, and the issue's
// own state stands where it stood, none; the move to verifying of the task done at its merge,
// where it already stands, is taken, and the issue's own state is verifying. That move writes no
// task, but it reads every task of the plan from the store for the own state it writes
// (ownStateAfter), so the test seeds the plan, its task a done at its merge.
//
// The faults it catches are a move to verifying checked as a phase no place derives (its control:
// no mapping of verifying to done, which refuses the move at the merge) and a move to verifying
// not checked at all (its control: no check, which takes the move at the first step).
func TestAMoveToVerifyingIsCheckedAsAMoveToDone(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	root := stepRoot(t, pool, phase.Admitted)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer")
	line := record.Line([]record.PlanStep{{Task: "a", Position: 1, Role: "implementer", Type: "implementation"}}, true)
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), merge, record.TaskDone)
	})
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		running := TaskScope{issue: record.Issue{Key: root.Key, Generation: root.Generation, Phase: phase.Implementing},
			walk: Walk{Stored: true, Task: "a", Line: line, Merges: true, State: record.TaskRunning, Place: stepPlace(1)}}
		want := fmt.Sprintf("move task a of LEGION-208 to verifying at %+v: that place of its line %v runs as %q",
			stepPlace(1), line, phase.Implementing)
		if err := engine.moveTask(ctx, tx, &running, phase.Verifying, stepPlace(1), record.TaskRunning); err == nil || err.Error() != want {
			t.Errorf("the move to verifying of the task running at its first step answered %v, want the refusal %q", err, want)
		}
		if running.issue.OwnState != record.IssueStateNone {
			t.Errorf("after the refused move to verifying the issue's own state is %q, want none", running.issue.OwnState)
		}

		done := TaskScope{issue: record.Issue{Key: root.Key, Generation: root.Generation, Phase: phase.Merging},
			walk: Walk{Stored: true, Task: "a", Line: line, Merges: true, State: record.TaskDone, Place: merge}}
		if err := engine.moveTask(ctx, tx, &done, phase.Verifying, merge, record.TaskDone); err != nil {
			t.Errorf("the move to verifying of the task done at its merge: %v", err)
		}
		if done.issue.OwnState != record.IssueVerifying {
			t.Errorf("after the move to verifying of the task done at its merge the issue's own state is %q, want verifying", done.issue.OwnState)
		}
		return nil
	})
}

// The merge's move into verifying writes the issue's own state verifying only where no other task
// runs, waits at no act or is held (ownStateAfter over tasksPhaseBesides): beside a task passed,
// done or left it writes verifying, beside any other none. The workflow core's loader reads the
// done task that merges as verifying only under that own state (corerun/workflowcore's line.state),
// so a merge taken while another task runs leaves no task verifying, and the copy's guard (a) on the
// rerun of a done attester (no task verifying, rerunsDone) does not hold that rerun back
// (INFRA-6532, Witnesses/ReachFinishedVerifying.lean on the progress line).
//
// The faults it catches are an own state written over a running, waiting or held task (the first
// three rows) and one refused over a task that only waits for its attestation (the passed row,
// which a check that read every task not done as running would fail).
func TestTheMergeEntersVerifyingOnlyWhereNoOtherTaskRuns(t *testing.T) {
	t.Parallel()
	mergeLine := record.Line([]record.PlanStep{{Task: "m", Position: 1, Role: "reviewer", Type: "review"}}, true)
	testLine := record.Line([]record.PlanStep{{Task: "b", Position: 1, Role: "tester", Type: "test"}}, false)
	merged := Walk{Stored: true, Task: "m", Line: mergeLine, Merges: true, State: record.TaskDone,
		Place: record.TaskPlace{Kind: record.PlaceMerge}}
	for _, c := range []struct {
		state record.TaskState
		place record.TaskPlace
		want  record.IssueState
	}{
		{record.TaskRunning, stepPlace(1), record.IssueStateNone},
		{record.TaskHeld, stepPlace(1), record.IssueStateNone},
		{record.TaskWaiting, record.TaskPlace{}, record.IssueStateNone},
		{record.TaskPassed, stepPlace(1), record.IssueVerifying},
		{record.TaskDone, stepPlace(1), record.IssueVerifying},
		{record.TaskLeft, stepPlace(1), record.IssueVerifying},
	} {
		other := Walk{Stored: true, Task: "b", Line: testLine, State: c.state, Place: c.place}
		if got := ownStateAfter(record.IssueVerifying, []Walk{other, merged}); got != c.want {
			t.Errorf("the merge's move into verifying beside a task %s writes the own state %q, want %q", c.state, got, c.want)
		}
	}
}
