package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// exampleStand is where one task of the example plan stands (seedExamplePlan).
type exampleStand struct {
	state record.TaskState
	place record.TaskPlace
}

// seedExamplePlan is stepRoot standing at at, holding the example plan of tasks a to e, each task
// where stands places it: a needs nothing and runs `implementer reviewer`, b needs nothing and runs
// `planner implementer reviewer`, c needs b and d needs a and c, each running `implementer
// reviewer`, and e needs d and runs `implementer tester`, so e is the task that merges. The steps
// of a role share one key and one agent in every task, and each key's agent holds the name
// record.NameAgents gives the first agent of its role, the role's own (claim.RoleAgentName), so
// each step starts on that name's claim and that agent's completion is the run's worker's. Each
// task works on the branch the starts of a plan give it, a on the issue's own legion/<KEY>
// and each other task on legion/<KEY>.<id>, where its own pull request is open at
// head-<id>: #1 for a (which takes the place of stepRoot's #42 on that branch) to #5 for e, in
// task order.
func seedExamplePlan(t *testing.T, pool *pgxpool.Pool, at phase.Phase, stands map[string]exampleStand) record.Issue {
	t.Helper()
	root := stepRoot(t, pool, at)
	task := func(id string, needs []string, steps ...string) planTask {
		agents := make([]claim.Agent, len(steps))
		for i, step := range steps {
			role, _, _ := strings.Cut(step, ":")
			agents[i] = claim.RoleAgentName(claim.Role(role))
		}
		return planTask{id: id, steps: steps, agents: agents, needs: needs, state: stands[id].state, place: stands[id].place}
	}
	seedTasks(t, pool, root.Key, root.Generation,
		task("a", nil, "implementer:i", "reviewer:r"),
		task("b", nil, "planner:p", "implementer:i", "reviewer:r"),
		task("c", []string{"b"}, "implementer:i", "reviewer:r"),
		task("d", []string{"a", "c"}, "implementer:i", "reviewer:r"),
		task("e", []string{"d"}, "implementer:i", "tester:t"))
	for number, id := range []string{"a", "b", "c", "d", "e"} {
		pr := examplePR(root.Key, id, number+1)
		seedTaskBranch(t, pool, root.Key, id, pr.Branch)
		seedPR(t, pool, pr)
	}
	return root
}

// examplePR is the open pull request #number of task id of the example plan of key, on the task's
// branch (seedExamplePlan) at head-<id>.
func examplePR(key, id string, number int) record.PullRequest {
	branch := claim.IssueBranch(key)
	if id != "a" {
		branch += "." + id
	}
	return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: "sjawhar/legion", Number: number,
		Branch: branch, HeadSHA: "head-" + id, Failing: []string{}}
}

// resumedBy is the task of role's newest start of key after the boot's resume by rule of role's
// claim, which the daemon itself suspended level with its entry (startSuspendedOwner): the resume
// task composed on the scope of the step role works (PromotedScope, as suspendedPhaseOwners reads
// it), which a worker resumed in a fresh session reads with no earlier task to read anything from.
func resumedBy(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role) string {
	t.Helper()
	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		owner, err := engine.ownerOn(ctx, tx, *issue, role, record.RoleRun{Claim: &record.RoleClaim{}})
		if err != nil {
			return err
		}
		_, err = engine.startSuspendedOwner(ctx, tx, owner, record.Run{})
		return err
	})
	resumed := lastStart(t, pool, key, role)
	if !strings.Contains(resumed, " Resume the existing phase work.") {
		t.Fatalf("the boot's start of the %s of %s = %q, want the resume of its phase", role, key, resumed)
	}
	return resumed
}

// namesOnce fails unless task names sjawhar/legion#number exactly once and no other pull request.
func namesOnce(t *testing.T, who, task string, number int) {
	t.Helper()
	want := fmt.Sprintf(" Pull request: sjawhar/legion#%d.", number)
	if strings.Count(task, want) != 1 || strings.Count(task, " Pull request: ") != 1 {
		t.Fatalf("the %s's task = %q, want it to name sjawhar/legion#%d once, and no other pull request", who, task, number)
	}
}

// namesResumedWork checks the composed work identity and the pull request's placement between
// the task's steps and the resume instruction, without fixing the surrounding prose.
func namesResumedWork(t *testing.T, text, task string, at phase.Phase, step, steps string, number int) {
	t.Helper()
	namesOnce(t, "resumed "+task, text, number)
	stepsAt := strings.Index(text, " Steps: "+steps)
	if stepsAt < 0 {
		t.Fatalf("the resumed task = %q, want the steps %q", text, steps)
	}
	for _, part := range []string{" Task: " + task + ".", fmt.Sprintf(" Phase: %s.", at), step} {
		if part != "" {
			if pos := strings.Index(text, part); pos < 0 || pos >= stepsAt {
				t.Fatalf("the resumed task = %q, want %q before its steps", text, part)
			}
		}
	}
	stepsEnd := strings.IndexByte(text[stepsAt:], '.')
	pullAt := strings.Index(text, fmt.Sprintf(" Pull request: sjawhar/legion#%d.", number))
	resumeAt := strings.Index(text, " Resume the existing phase work.")
	if stepsEnd < 0 || pullAt < stepsAt+stepsEnd+1 || resumeAt <= pullAt {
		t.Fatalf("the resumed task = %q, want its pull request after the task's steps and before the resume instruction", text)
	}
}

// Each step's task names its repository-qualified pull request in a resume as in a start.
// Of the example plan a to e, the resumed merger of e names sjawhar/legion#5 and the resumed
// reviewer of c names sjawhar/legion#3.
// A resumed reviewer of a plan of one names sjawhar/legion#42 on the issue's own branch.
// Each resume places its sole pull request after the task's steps and before the resume instruction.
//
// The fault it catches is a resumed merger told no number, which reads the pull request on
// legion/<KEY>, a's, by the prompts' fallback (`prompts/go/worker-common.md`), and merges it (its
// control: the resume task composed with no pull request, resumeText without Standing.pull, under
// which the resumed merger names no number).
func TestAResumedStepNamesItsTasksPullRequest(t *testing.T) {
	t.Parallel()
	done := func(at int) exampleStand { return exampleStand{state: record.TaskDone, place: stepPlace(at)} }
	waiting := exampleStand{state: record.TaskWaiting}

	t.Run("the merger of the task that merges, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Merging, map[string]exampleStand{"a": done(2), "b": done(3), "c": done(2), "d": done(2),
			"e": {state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceMerge}}})

		merger := resumedBy(t, pool, engine, root.Key, claim.RoleMerger)
		namesResumedWork(t, merger, "e", phase.Merging, "", "1 implementer:i, 2 tester:t", 5)
	})

	t.Run("the reviewer of a task that does not merge, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Reviewing, map[string]exampleStand{
			"a": done(2), "b": done(3), "c": {state: record.TaskRunning, place: stepPlace(2)}, "d": waiting, "e": waiting,
		})

		reviewer := resumedBy(t, pool, engine, root.Key, claim.RoleReviewer)
		namesResumedWork(t, reviewer, "c", phase.Reviewing, " Step 2 of 2: reviewer:r.", "1 implementer:i, 2 reviewer:r", 3)
	})

	t.Run("the reviewer of the one task of a plan of one, resumed by the boot", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "a"), stepPlace(2), record.TaskRunning)
		})

		reviewer := resumedBy(t, pool, engine, root.Key, claim.RoleReviewer)
		namesResumedWork(t, reviewer, "a", phase.Reviewing, " Step 2 of 2: reviewer.", "1 implementer, 2 reviewer", 42)
	})
}

// Each start names the pull request of its own task, once. Of the example plan, the implementer's
// completion of c, which starts c's review through the transition, names c's #3; the tester's pass
// of an issue with no plan rows, which starts its review on the row of the issue's merge, names
// #42; so do the retry of its held implementing, which starts its implementer again (retryPhase,
// restart), and a person's todo on the root a plan of one task holds for its stopped task, which
// restarts the task at its first step (startAtFirstStep). The release of the example plan's task
// that merges, e, held for its children at its retro (StartHeldRetro), names e's #5, not a's #1 on
// the issue's own branch.
func TestAStartNamesItsTasksPullRequestOnce(t *testing.T) {
	t.Parallel()
	done := func(at int) exampleStand { return exampleStand{state: record.TaskDone, place: stepPlace(at)} }
	waiting := exampleStand{state: record.TaskWaiting}

	t.Run("a completion that starts the next step of its task", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Implementing, map[string]exampleStand{
			"a": done(2), "b": done(3), "c": {state: record.TaskRunning, place: stepPlace(1)}, "d": waiting, "e": waiting,
		})

		mustTake(t, "the implementer's completion of c", complete(t, pool, engine, "implement-c",
			completedBy(t, root.Key, claim.RoleImplementer, "implementer", "c", "")))

		reviewer := lastStart(t, pool, root.Key, claim.RoleReviewer)
		if !strings.Contains(reviewer, " Task: c. Step 2 of 2: reviewer:r.") {
			t.Fatalf("the reviewer's start = %q, want c's review", reviewer)
		}
		namesOnce(t, "implementer's completion of c", reviewer, 3)
	})

	t.Run("a completion of an issue with no plan rows", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Testing)
		seedAt(t, pool, root, phase.Testing)

		completes(t, pool, engine, claim.RoleTester, "test", 1)

		namesOnce(t, "tester's pass", lastStart(t, pool, root.Key, claim.RoleReviewer), 42)
	})

	t.Run("the retry of a held phase of an issue with no plan rows", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stepRoot(t, pool, phase.Implementing)
		root.Phase, root.Hold = phase.Held, &record.Hold{From: phase.Implementing}
		seedAt(t, pool, root, phase.Held)

		mustTake(t, "the retry", applyFacts(t, pool, engine)("retry", intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision,
			Reason: "the claim failed"}))

		namesOnce(t, "retry", lastStart(t, pool, root.Key, claim.RoleImplementer), 42)
	})

	t.Run("the restart of the stopped task of a plan of one", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := stoppedAtTesting(t, pool, engine)

		mustTake(t, "the todo", applyFacts(t, pool, engine)("todo", personsTodo(root.Key)))

		implementer := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(implementer, restartedBy) {
			t.Fatalf("the implementer's start = %q, want the restart's, holding %q", implementer, restartedBy)
		}
		namesOnce(t, "todo's restart", implementer, 42)
	})

	t.Run("the release of a held retro of the task that merges", func(t *testing.T) {
		pool, engine := migratedPool(t), textEngine()
		root := seedExamplePlan(t, pool, phase.Admitted, map[string]exampleStand{"a": done(2), "b": done(3), "c": done(2), "d": done(2),
			"e": {state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}}})
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			if err := records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "e"), record.HoldForChildren); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), `update issues set phase = 'held', held_from = 'retro', hold_reason = 'children' where key = $1`, root.Key)
			return err
		})

		var started bool
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			issue, err := engine.store.Issue(ctx, tx, root.Key)
			if err != nil {
				return err
			}
			started, err = engine.StartHeldRetro(ctx, tx, *issue)
			return err
		})

		if !started {
			t.Fatalf("StartHeldRetro(%s) = false, want true: e's held retro is released, nothing holding it", root.Key)
		}
		retro := lastStart(t, pool, root.Key, claim.RoleImplementer)
		if !strings.Contains(retro, " Phase: retro. Task: e.") {
			t.Fatalf("the implementer's start = %q, want e's retro", retro)
		}
		namesOnce(t, "release of e's held retro", retro, 5)
	})
}
