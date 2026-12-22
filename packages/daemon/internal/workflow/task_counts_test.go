package workflow

import (
	"maps"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// defaultTaskWorkedBack is a database where the default task of an issue whose owner gave no plan
// (seedWorkBackIssue's plan of the one task default) went back once, at its tester's fail, under a
// work-back hook that fires at every move back and prompts the implementer and the tester.
func defaultTaskWorkedBack(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer, claim.RoleTester}, Prompt: saySoFar})
	seedWorkBackIssue(t, pool, "h0")
	testerFails(t, pool, engine, "1")
	return pool
}

// The returns of a task are counted on that task (record.Store.ReturnCounts), so what the counts
// tell names the task: each prompt a work-back hook sends starts `task <id>: `, since a run with
// plan rows can hold more than one task and the owner must know which one went round. The default
// task of an issue whose owner gave no plan is named too: a work-back hook's prompt reads
// `task default: `.
//
// The fault this holds: a prompt that names no task, which with two tasks at one time cannot say
// whose review went round. Its control is taskLabel answering "" for every run, under which the
// prompt is the hook's own text alone.
func TestTheHookPromptNamesTheTask(t *testing.T) {
	t.Parallel()
	t.Run("a plan of task a", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "tester", "reviewer")
		move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
		for range 3 {
			move(t, pool, engine, root.Key, TriggerImplementationReady, record.TaskPlace{}, record.PhaseRow{})
			move(t, pool, engine, root.Key, TriggerTesterPassed, record.TaskPlace{}, record.PhaseRow{})
			reviewRequestsChanges(t, pool, engine, root.Key)
		}
		testsFail(t, pool, engine, root.Key, 2)
		prompts := hookPrompts(t, pool)
		if roles := []string{"implementer", "tester", "reviewer"}; !sameStrings(promptRoles(prompts), roles) {
			t.Fatalf("the hook prompted %v at the 5th return, want %v: a plan of one task prompts each role the hook names, as before", promptRoles(prompts), roles)
		}
		for _, prompt := range prompts {
			if !strings.HasPrefix(prompt.Prompt, "task a: ") || strings.TrimPrefix(prompt.Prompt, "task a: ") == "" {
				t.Fatalf("the %s's prompt reads %q, want `task a: ` before the hook's own text", prompt.Role, prompt.Prompt)
			}
		}
	})
	t.Run("the default task of an upgraded issue", func(t *testing.T) {
		prompts := hookPrompts(t, defaultTaskWorkedBack(t))
		if len(prompts) == 0 {
			t.Fatal("the work-back hook wrote no prompt at the default task's move back, want one to each role it names")
		}
		for _, prompt := range prompts {
			if !strings.HasPrefix(prompt.Prompt, "task default: ") {
				t.Errorf("the %s's hook prompt reads %q, want `task default: ` before the hook's own text", prompt.Role, prompt.Prompt)
			}
		}
	})
}

// twoTasksAtReview is the plan of tasks a and b, each `implementer reviewer` with agents of its own,
// named on its plan steps (seedTasks; a: implementer-2 and reviewer-2, b: implementer-3 and
// reviewer-3), both running at their review, and c, needing both, waiting. Each step of a and b is
// of its agent's own role, so it starts on the claim of its own agent's name (record.StepRunClaim),
// and neither task's start waits for the other's agent.
func twoTasksAtReview() []planTask {
	return []planTask{
		{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"implementer-2", "reviewer-2"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "b", steps: []string{"implementer:b", "reviewer:br"}, agents: []claim.Agent{"implementer-3", "reviewer-3"}, state: record.TaskRunning, place: stepPlace(2)},
		{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting},
	}
}

// Two tasks of one issue keep their own return counts and hook recipients. Task b returns once
// and task a returns three times before a reaches the review-round cap. Before a's fifth return,
// b starts the role's newest reviewer run: that run must not receive a's hook prompt.
func TestTwoTasksOfOneIssueKeepTheirOwnCounts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedTasks(t, pool, root.Key, root.Generation, twoTasksAtReview()...)
	// Each running task holds the branch its start gave it, so each has its own pull request: b's
	// review starts on b's, not on a's.
	seedTaskPRs(t, pool, root.Key, "a", "b")

	taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	for range 2 {
		taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	}

	tasks := tasksOf(t, pool, engine, root.Key)
	if a := tasks["a"].Counts; a.Pass != 3 {
		t.Fatalf("task a counts %d passes, want 3: its own three returns", a.Pass)
	}
	if b := tasks["b"].Counts; b.Pass != 1 {
		t.Fatalf("task b counts %d passes, want 1: its own one return", b.Pass)
	}

	// A role-wide lookup would select b's reviewer, whose start raised the highest entry.
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	if run := entryOf(t, pool, root.Key, claim.RoleReviewer); run.Ref.Place().Task != "b" {
		t.Fatalf("the reviewer's newest run is of task %q before a's fifth return, want b's: the case's premise", run.Ref.Place().Task)
	}
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)

	prompted := map[claim.Role]claim.Token{}
	for _, prompt := range hookPrompts(t, pool) {
		if !strings.HasPrefix(prompt.Prompt, "task a: ") {
			t.Fatalf("the hook prompt %+v names no task a: want each prompt of a's fifth return to name task a", prompt)
		}
		if _, twice := prompted[prompt.Role]; twice {
			t.Fatalf("the hook prompted the %s twice: %+v", prompt.Role, hookPrompts(t, pool))
		}
		prompted[prompt.Role] = prompt.Claim
	}
	want := map[claim.Role]claim.Token{
		claim.RoleImplementer: agentClaim(t, root.Key, "implementer-2"),
		claim.RoleReviewer:    agentClaim(t, root.Key, "reviewer-2"),
	}
	if !maps.Equal(prompted, want) {
		t.Fatalf("the hook prompted %v at a's fifth return, want a's implementer and a's reviewer alone: %v", prompted, want)
	}
}

// The messages a task's counts post on the issue name that task too: of tasks a and b, each
// `implementer reviewer` with agents of their own, both at their review, b's review requests
// changes once and a's five times, so its fifth return fires the hook a deployment runs that
// names none (config.DefaultHooks). The firing's message keeps the fixed start a reader of a
// fleet greps them out by, and ends `Task: a.`: a's counts, said as a's and not b's. The firing's
// message of the default task of an issue whose owner gave no plan ends `Task: default.`.
//
// The fault it catches is a message that tells the count of one task of several as the issue's,
// so its reader cannot say whose returns they were (its control: the task's sentence left off
// each message).
func TestTheIssuesMessagesOfATasksCountsNameTheTask(t *testing.T) {
	t.Parallel()
	t.Run("a plan of tasks a and b", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedTasks(t, pool, root.Key, root.Generation, twoTasksAtReview()...)

		taskMoves(t, pool, engine, root.Key, "b", TriggerReviewRejected, changesBody)
		taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
		for range 4 {
			taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
			taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)
		}
		fired := "Legion hook work-back fired at 5 moves back: reviewing to implementing. Prompted: implementer, reviewer. Task: a."
		if posted := firingMessages(t, pool); !sameStrings(posted, []string{fired}) {
			t.Fatalf("the hook's messages on %s = %q, want the one message %q, naming task a", root.Key, posted, fired)
		}
	})
	t.Run("the default task", func(t *testing.T) {
		posted := firingMessages(t, defaultTaskWorkedBack(t))
		if len(posted) == 0 {
			t.Fatal("the work-back hook posted no message at the default task's move back, want its firing's message")
		}
		for _, message := range posted {
			if !strings.HasSuffix(message, " Task: default.") {
				t.Errorf("the hook's message reads %q, want it to end %q", message, " Task: default.")
			}
		}
	})
}
