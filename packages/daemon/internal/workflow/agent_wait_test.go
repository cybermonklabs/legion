package workflow

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// keyedTask is one task of a plan these tests write through the store: its id, each of its steps
// as `role` or `role:key`, with a leading `+` (plan.JoinMark) on a step that runs together with
// the step before it, the tasks it needs, and where it stands. No agent is named beside the steps:
// seedKeyed names each from the steps' keys alone.
type keyedTask struct {
	id    string
	steps []string
	needs []string
	state record.TaskState
	place record.TaskPlace
}

// seedKeyed writes version 1 of the owner's plan of key at generation, holding tasks (seedTasks),
// with the agent of each step named by the base's one rule of a name (record.NameAgents), where
// each key the steps name holds its own word as its name: so the steps of key k are one agent, k,
// in every task. A step with no key gets the stable name NameAgents assigns it. It writes the
// copy of where those rows put key last (standAsRows).
func seedKeyed(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...keyedTask) {
	t.Helper()
	var steps []record.PlanStep
	var held []record.KeyName
	for _, task := range tasks {
		for i, word := range task.steps {
			role, agentKey, _ := stepWord(word)
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey})
			if agentKey != "" {
				held = append(held, record.KeyName{Name: claim.Agent(agentKey), AgentKey: agentKey, Generation: generation})
			}
		}
	}
	named := record.NameAgents(nil, held, nil, steps)
	seeded := make([]planTask, len(tasks))
	for i, task := range tasks {
		seeded[i] = planTask{id: task.id, steps: task.steps, needs: task.needs, state: task.state, place: task.place}
		for _, step := range named {
			if step.Task == task.id {
				seeded[i].agents = append(seeded[i].agents, step.Agent)
			}
		}
	}
	seedTasks(t, pool, key, generation, seeded...)
	standAsRows(t, pool, key)
}

// assertSupportedPlan fails unless the plan of key at generation, as the store holds it, is one
// Legion takes as an issue's first plan (plan.Refusals and plan.Unattested, over the deployment of
// Legion's own roles). seedKeyed writes a plan through the store, past the checks register_plan
// makes, so a fixture that must state a plan Legion carries out checks it here.
func assertSupportedPlan(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, key, generation)
		if err != nil {
			return err
		}
		if stored == nil {
			t.Fatalf("%s has no plan at generation %d", key, generation)
		}
		given := plan.Plan{}
		for _, row := range stored.Tasks {
			task := row.Block()
			task.Steps = record.NamedSteps(stored.Steps[row.Task])
			given.Tasks = append(given.Tasks, task)
		}
		if refusals := append(plan.Refusals(given, record.BuiltinDeployment), plan.Unattested(given, record.BuiltinDeployment)...); len(refusals) != 0 {
			t.Fatalf("the plan of %s is not one Legion takes: %+v", key, refusals)
		}
		return nil
	})
}

// waitEngine is returnEngine logging into a buffer the test reads, on a clock one second later at
// each read, so each wait a step begins begins later than the one before it, as in production.
func waitEngine() (*Engine, *bytes.Buffer) {
	engine := returnEngine()
	logged := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	tick := stepClock
	engine.cfg.Clock = func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	}
	return engine, logged
}

// coreWait has task of key come to its step at place, running, in a fact whose start of that step
// finds its agent busy, as a move's start does: the engine's start of it (Engine.start, as role)
// hands it to the workflow core at the fact's settle (CoreEvents.Start), and the core, finding the
// agent busy, opens its one wait and the wait's start obligation, and the wait's carrier writes the
// wait on the task's row. A test that seeds the wait on the row alone gives the core a waiter it
// does not own, which its loader skips. task is seeded waiting, not running, so no
// fact before its own settles a running step of it that has no run, which would open a run of it
// the start then ends. The fact is of what the store held before the daemon booted, as a seeded
// wait was (factTx, no boot pass). Each wait coreWait opens begins later than the one before it
// (waitEngine's clock).
func coreWait(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, place record.TaskPlace, role claim.Role) {
	t.Helper()
	factTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := engine.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue == nil {
			return fmt.Errorf("the store holds no %s", key)
		}
		stored, err := engine.store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		row, ok := stored.TaskOf(task)
		if !ok {
			return fmt.Errorf("the plan of %s holds no task %s", key, task)
		}
		if err := engine.store.MoveTask(ctx, tx, row.ID, place, record.TaskRunning); err != nil {
			return err
		}
		s, err := engine.scopeOf(ctx, tx, *issue, task)
		if err != nil {
			return err
		}
		return engine.start(ctx, tx, s, role, record.WaitedStart{}, taskPull{})
	})
	assertWaits(t, tasksOf(t, pool, engine, key), task, place, record.StepWaitAgent)
	if kinds := obligationsOf(t, pool, key, task); !slices.Equal(kinds, []string{"start"}) {
		t.Fatalf("task %s's open obligations once its start found its agent busy = %v, want the core's one wait", task, kinds)
	}
}

// assertWaits fails unless task of tasks is running at place and its step waits for wait.
func assertWaits(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace, wait record.StepWait) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskRunning, place)
	if got := tasks[task].StepWait; got != wait {
		t.Fatalf("the step of task %s waits for %q, want %q", task, got, wait)
	}
}

// newestStart is the newest start of role key's outbox holds, which fails the test where it holds
// none.
func newestStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		t.Fatalf("the outbox of %s holds no start of the %s", key, role)
	}
	return starts[len(starts)-1]
}

// assertStartOf fails unless start is the start of task's step. A start names the claim of its
// role, whichever agent its step names (record.SuperviseClaimNamed), so it is told apart by the
// role its caller read it by and by the task it names.
func assertStartOf(t *testing.T, start record.SuperviseRequest, task string) {
	t.Helper()
	if !strings.Contains(start.Task, " Task: "+task+".") {
		t.Fatalf("the %s's start names the task %q, want the task of task %s", start.Role, start.Task, task)
	}
}

// assertNothingStarted fails unless nothing of task's step at place has started: no count of its
// starts and no record of its step.
func assertNothingStarted(t *testing.T, pool *pgxpool.Pool, key, task string, place record.TaskPlace) {
	t.Helper()
	starts, err := startRows(t.Context(), pool)
	if err != nil {
		t.Fatalf("read the counts of starts: %v", err)
	}
	if count, ok := starts[key+" "+task+" "+place.Kind+" "+strconv.Itoa(place.Position)]; ok {
		t.Fatalf("the step of task %s at %+v counts starts %q, want none: its start waits", task, place, count)
	}
	for _, write := range stepWrites(t, pool, key) {
		if write.Task == task && write.Step == place.Position && write.Kind == place.Kind {
			t.Fatalf("the step of task %s at %+v has the record %+v, want none: its start waits", task, place, write)
		}
	}
}

// ownersMoveBack is the owner's move back of task of key to its first step, for reason, as the
// architect's backward move makes it: on the copy of key read for task, with the architect's
// phases row and the pull request of that task (Engine.scopePullRequest).
func ownersMoveBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task, reason string) {
	t.Helper()
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		row, err := engine.phaseRowOn(ctx, tx, s.issue, s.walk, claim.RoleArchitect)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerBackward, record.TaskPlace{Kind: record.PlaceStep, Position: 1}, row, pr, reason)
	})
}

// An agent does one step at a time: tasks x and y each have one step of the implementer keyed
// k, and z, a reviewer's, needs both. At the first step x and y run, and the one start queued is
// of x's step for agent k; y's step waits for its agent, with no start counted and no record of
// it, and the log says that it waits, for agent k: the line the fact's settle writes where the
// workflow core holds the start it was handed on its one wait (giveStarts), which names the step
// and its agent and not the step that holds the agent, since the core alone reads that. x's step
// passes, on stepRoot's #42 on the issue's branch, which x took: in that transaction y's step
// starts, for agent k. y's step passes, on its own pull request: z starts.
//
// The fault it catches is one agent on two steps at one time (its control: the key taken off y's
// step, so the plan gives it an agent of its own, which starts at the first step beside x's, and
// the assertion of one start of the implementer fails).
func TestAStepWaitsForItsAgentInAnotherTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "x", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})

	firstStep(t, pool, engine, root.Key)

	starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
	if len(starts) != 1 {
		t.Fatalf("the implementer's starts of %s = %+v, want one: agent k does x's step, and y's waits", root.Key, starts)
	}
	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitAgent)
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	assertStartOf(t, starts[0], "x")
	assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
	if line := logged.String(); !strings.Contains(line, `msg="workflow: a step waits for its agent"`) || !strings.Contains(line, "task=y") ||
		!strings.Contains(line, "agent=k") || !strings.Contains(line, `place="step 1"`) {
		t.Fatalf("the log of the first step = %q, want the line of a step that waits for its agent: task y at step 1, agent k", line)
	}

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "y")
	if got, want := startClaim(t, root.Key, newestStart(t, pool, root.Key, claim.RoleImplementer)), agentClaim(t, root.Key, "k"); got != want {
		t.Fatalf("y's start names claim %q, want agent k's claim %q", got, want)
	}

	seedTaskPRs(t, pool, root.Key, "y")
	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "y", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "z", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), "z")
}

// The move of a task to its next step obeys the same rule as its first start: task x is
// `implementer tester:k`, y is `tester:k` and needs p, an implementation task already done, so the
// plan is one Legion takes (assertSupportedPlan), and z needs x and y. p holds the issue's branch,
// and each of p, x and y has a pull request of its own (seedTaskPRs), p's in place of stepRoot's
// #42. At the first step y's tester starts at once, for agent k. x's implementer passes: x stands
// at its tester's step, which waits for k, with nothing of it started, and the one start of the
// tester stands queued, y's. y's step ends: x's tester's step starts, for agent k.
//
// The owner's move back of a task to a step of k while k works another task waits the same way:
// task m runs its step of k, and w, `implementer:k reviewer`, stands at its review; the owner moves
// w back to its first step, which waits for k with nothing of it started. m passes, on its own
// pull request, and w's step starts for k.
//
// The fault it catches is a rule that only the first start of a task obeys (its control: the wait
// read only at a task's first start, startReady, so the transition queues a second start of k).
func TestATransitionToTheNextStepOfABusyAgentWaits(t *testing.T) {
	t.Parallel()
	t.Run("the next step", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "p", steps: []string{"implementer:p"}, state: record.TaskDone, place: stepPlace(1)},
			keyedTask{id: "x", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting},
			keyedTask{id: "y", steps: []string{"tester:k"}, needs: []string{"p"}, state: record.TaskWaiting},
			keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
		assertSupportedPlan(t, pool, root.Key, root.Generation)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
		})
		seedTaskPRs(t, pool, root.Key, "p", "x", "y")

		firstStep(t, pool, engine, root.Key)
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)

		taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s = %+v, want one: agent k does y's step, and x's waits", root.Key, starts)
		}
		assertStartOf(t, starts[0], "y")
		tasks = tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))

		taskMoves(t, pool, engine, root.Key, "y", TriggerTesterPassed, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "y", record.TaskDone, stepPlace(1))
		assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleTester), "x")
	})

	t.Run("the owner's move back", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "w", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"m", "w"}, state: record.TaskWaiting})
		seedTaskPRs(t, pool, root.Key, "m")

		ownersMoveBack(t, pool, engine, root.Key, "w", "the owner sends the work back")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "w", stepPlace(1), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "w", stepPlace(1))
		if starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer); len(starts) != 0 {
			t.Fatalf("the implementer's starts of %s after the move back = %+v, want none: agent k does m's step", root.Key, starts)
		}

		taskMoves(t, pool, engine, root.Key, "m", TriggerImplementationReady, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "m", record.TaskDone, stepPlace(1))
		assertWaits(t, tasks, "w", stepPlace(1), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "w")
	})
}

// An agent that a move frees goes to the step that waits for it in the same transaction, once the
// move's own start is made: task y, `implementer:k`, waits for k, which does x's first step.
// (1) x is `implementer:k reviewer`: x's implementer passes, x stands at its review, and y's step
// starts for k in that transaction. (2) x is `implementer:k reviewer:k`: x's implementer passes, y's
// step starts for k, and x's review waits for k, behind y, whose wait began first.
//
// The fault it catches is a freed agent that goes to nobody, or to a step that waited less long
// (its control: the settle with no hand-on, under which y keeps its wait in both cases).
func TestAnAgentFreedByAMoveToANextStepGoesToItsWaiter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		steps  []string
		review record.StepWait
	}{
		{"its next step is another agent's", []string{"implementer:k", "reviewer"}, record.StepWaitNone},
		{"its next step is the same agent's", []string{"implementer:k", "reviewer:k"}, record.StepWaitAgent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Admitted)
			seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "x", steps: tc.steps, state: record.TaskWaiting},
				keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
			firstStep(t, pool, engine, root.Key)
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitAgent)

			taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

			tasks := tasksOf(t, pool, engine, root.Key)
			assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "y")
			assertWaits(t, tasks, "x", stepPlace(2), tc.review)
			if tc.review == record.StepWaitAgent {
				assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))
			}
		})
	}
}

// A freed agent takes the step that waited longest for it, not the step a move makes ready in the
// same act: the steps of tasks p and q wait for k, which does s's step, p's first, each on the
// workflow core's one wait its start found k busy for (coreWait), and r, which needs s, has a first
// step of k. s passes, on its own pull request: r is ready and runs in that act, and its step waits
// for k behind p and q; p's step starts for k; q's and r's wait.
//
// The fault it catches is a step that takes an agent ahead of steps that waited for it longer
// (its control: the core's busy read without the steps that wait, AgentWaiters, so r's step takes
// k and p and q keep waiting).
func TestAFreedAgentTakesTheStepThatWaitedLongest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "q", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "r", steps: []string{"implementer:k"}, needs: []string{"s"}, state: record.TaskWaiting},
		keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "q", "r"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "s")
	coreWait(t, pool, engine, root.Key, "p", stepPlace(1), claim.RoleImplementer)
	coreWait(t, pool, engine, root.Key, "q", stepPlace(1), claim.RoleImplementer)

	taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "s", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "p", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "q", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "r", stepPlace(1), record.StepWaitAgent)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "p")
	assertNothingStarted(t, pool, root.Key, "r", stepPlace(1))
}

// aWaitsWhileMWorks is the issue TestAStepThatWaitsIsNoRunningStep reads: task m does its step of
// agent k, x, a tester's, has passed, and a, `implementer:k`, which needs x and comes before m in
// task id order, waits for k. z, a reviewer's, needs a and m. x needs p, an implementation task
// already done, whose head head-p the store records (seedTasks), so the plan is one Legion takes
// (assertSupportedPlan). p worked on a branch of its own (seedTaskBranch), so m, the first task to
// start, takes the issue's branch and stepRoot's #42 at head.
func aWaitsWhileMWorks(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer:k"}, needs: []string{"x"}, state: record.TaskWaiting},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "p", steps: []string{"implementer:p"}, state: record.TaskDone, place: stepPlace(1)},
		keyedTask{id: "x", steps: []string{"tester"}, needs: []string{"p"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"a", "m"}, state: record.TaskWaiting})
	assertSupportedPlan(t, pool, root.Key, root.Generation)
	seedTaskBranch(t, pool, root.Key, "p", claim.TaskBranch(root.Key, "p"))
	firstStep(t, pool, engine, root.Key)
	taskMoves(t, pool, engine, root.Key, "x", TriggerTesterPassed, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "m", stepPlace(1), record.StepWaitNone)
	return pool, engine, root
}

// seedSuspendedAgent records the claim of agent on key, a root, as a claim of role the daemon's own
// rule suspended at launch 1, the one state the boot's resume acts on (booted), and answers its
// token (agentClaim).
func seedSuspendedAgent(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, agent claim.Agent) claim.Token {
	t.Helper()
	token := agentClaim(t, key, agent)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
		values ($1, 'legion', $2, $2, $3, 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
		string(token), key, string(role)); err != nil {
		t.Fatalf("seed the suspended claim of %s on %s: %v", agent, key, err)
	}
	return token
}

// bootOwners is the suspended phase owners the boot's resume reads now (suspendedPhaseOwners).
func bootOwners(t *testing.T, pool *pgxpool.Pool, engine *Engine) []suspendedOwner {
	t.Helper()
	var owners phaseOwners
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		var err error
		owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
		return err
	}); err != nil {
		t.Fatalf("read the boot's owners: %v", err)
	}
	return owners.suspended
}

// A step that waits is no running step, so no reader that gives work reaches it: task m does its
// step of agent k, x, a tester's that needs p, an implementation task already done, passes, and a,
// `implementer:k`, which needs x and comes before m in task id order, waits for k. The issue's
// running steps hold m's and not a's; of k's claim and the implementer's own, both suspended, the
// boot's resume names k's, the agent the plan names for m's step, once, at m's phase; and a failed
// claim of k (failedClaimOf) is m's lost worker: worker_lost holds nothing. m stays running on
// its queued start, and a still waits without a start.
// A completion of k that names no task, which the engine reads as the task of the step k runs, is
// m's: m is done, and a is not. Its stored run names k's full claim, which the completion must
// name too.
//
// The fault it catches is a reader that gives a step that never started the work of its agent (its
// control: the issue's read of its running steps without the filter of the wait, so a's step is
// read as k's: the lost worker owes a's entry, whose step never started, and k's completion
// makes a done and leaves m at work), and a boot that reads the owner of a step of one of several
// tasks from the role's phases row (its control: suspendedPhaseOwners reading workers.of(step.Role),
// under which the boot names the implementer's own claim, which works no step).
func TestAStepThatWaitsIsNoRunningStep(t *testing.T) {
	t.Parallel()
	t.Run("its reads, the boot's resume and a failed claim of the implementer", func(t *testing.T) {
		pool, engine, root := aWaitsWhileMWorks(t)
		issue := issueOf(t, pool, engine, root.Key)
		if at := slices.IndexFunc(issue.Running, func(step record.RunningStep) bool { return step.Agent == "k" }); at < 0 || issue.Running[at].Task != "m" || len(issue.Running) != 1 {
			t.Fatalf("the running steps of %s = %+v, want m's alone, of agent k: a's step waits", root.Key, issue.Running)
		}

		k := seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "k")
		seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "implementer")
		if owners := bootOwners(t, pool, engine); len(owners) != 1 || owners[0].token != k || owners[0].scope.issue.Phase != phase.Implementing {
			t.Fatalf("the boot's owners of %s = %+v, want k's claim once, at m's implementing: the agent of m's step", root.Key, owners)
		}

		mustTake(t, "the failure of k", applyFacts(t, pool, engine)("k-failed", failedClaimOf(t, root.Key, claim.RoleImplementer, "k")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "m", record.TaskRunning, stepPlace(1))
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
		// m's start, still queued, carries m's entry, so the lost worker's owe adds no second start
		// (record.Store.EnqueueStart: one start per wait); nothing starts a, whose step never started.
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		named := make([]string, 0, len(starts))
		for _, start := range starts {
			named = append(named, start.PlanTask)
		}
		if len(starts) == 0 || slices.Contains(named, "a") || named[len(named)-1] != "m" {
			t.Fatalf("the implementer's starts after k's failure name %v, want m's and none of a's", named)
		}
	})

	t.Run("k's completion moves m", func(t *testing.T) {
		pool, engine, root := aWaitsWhileMWorks(t)
		// The run that actually started m names k, independent of the number of plan tasks.
		completed := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), Summary: "done", Commit: "head", HandoffRecord: "k-m", HandoffVersion: 1}

		mustTake(t, "k's completion", complete(t, pool, engine, "k-implemented", completed))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "m", record.TaskDone, stepPlace(1))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	})
}

// The boot reads a one-task plan's owner from its stored run, as it does for several tasks. The
// step names keyed agent k. Both k and the role's own claim are suspended, but only k's claim
// works the run, so only that claim is resumed.
func TestTheBootsOwnerOfAPlanOfOneTaskIsItsStoredRunClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation, keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	k := seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "k")
	seedSuspendedAgent(t, pool, root.Key, claim.RoleImplementer, "implementer")

	if owners := bootOwners(t, pool, engine); len(owners) != 1 || owners[0].token != k || owners[0].scope.placedAt() != phase.Implementing {
		t.Fatalf("the boot's owners of %s = %+v, want k's stored run claim once, at implementing", root.Key, owners)
	}
}

// The hand-on goes on to each issue a fact wrote after one the record does not hold: the fact
// writes LEGION-999, which the daemon records nothing of, and then LEGION-208, whose task p waits
// for agent k on the workflow core's one wait, opened while h's step held k (coreWait), which no
// step holds since h's step left it without a fact of LEGION-208. The settle starts p's step for k.
//
// The fault it catches is a hand-on that stops at the first issue with no record, so the agents of
// every later issue the same fact wrote are handed on to nobody (its control: the hand-on that
// returns at such an issue, under which p keeps its wait).
func TestTheHandOnGoesOnPastAnIssueWithNoRecord(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "h", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"h", "p"}, state: record.TaskWaiting})
	coreWait(t, pool, engine, root.Key, "p", stepPlace(1), claim.RoleImplementer)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("h")
		return record.NewStore().MoveTask(t.Context(), tx, row.ID, stepPlace(1), record.TaskDone)
	})

	applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range []string{"LEGION-999", root.Key} {
			if err := engine.store.DeleteHandover(ctx, tx, key); err != nil {
				return err
			}
		}
		return nil
	})

	assertWaits(t, tasksOf(t, pool, engine, root.Key), "p", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "p")
}

// A start held on the workflow core's wait for its agent is released only by the core's settle
// (its agent_available, the start after the wait, StartWaitedStep), never by a hand-off of the
// same step (the copy's held start leaves agentWaiters only so): y waits for k on
// the core's wait, opened while h's step held k (coreWait), and h's step leaves k with no fact of
// the issue. A fact then hands the core y's start again. The core makes nothing of that hand-off,
// since its wait of y stands, and logs so; the same fact's settle hands k to y, which starts once,
// as the start after the wait.
//
// The fault it catches is a hand-off that starts a step the core holds on its wait (its control:
// the core's awaitAgent without its rule that a valid held wait stands, under which the hand-off
// owes y at once and no line says the core made nothing of it).
func TestAHeldStartIsReleasedOnlyByTheCoresSettle(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "h", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "y", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"h", "y"}, state: record.TaskWaiting})
	coreWait(t, pool, engine, root.Key, "y", stepPlace(1), claim.RoleImplementer)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		stored, err := record.NewStore().Plan(t.Context(), tx, root.Key, root.Generation)
		if err != nil {
			return err
		}
		row, _ := stored.TaskOf("h")
		return record.NewStore().MoveTask(t.Context(), tx, row.ID, stepPlace(1), record.TaskDone)
	})
	logged.Reset()

	onTask(t, pool, engine, root.Key, "y", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		return engine.start(ctx, tx, s, claim.RoleImplementer, record.WaitedStart{}, taskPull{})
	})

	assertWaits(t, tasksOf(t, pool, engine, root.Key), "y", stepPlace(1), record.StepWaitNone)
	if starts := startsOfTaskStep(t, pool, root.Key, claim.RoleImplementer, "y"); len(starts) != 1 {
		t.Fatalf("y's starts = %+v, want one", starts)
	}
	line := logged.String()
	refused := strings.Index(line, `msg="`+handedStartRefusedLine+`"`)
	freed := strings.Index(line, `msg="workflow: a freed agent starts the step that waited for it"`)
	if refused < 0 || freed < refused || !strings.Contains(line[refused:], "task=y") || !strings.Contains(line[freed:], "task=y") {
		t.Fatalf("the fact's log = %q, want the core to make nothing of y's hand-off and then the settle to start y as the start after its wait", line)
	}
}

// moveBack is a move of task w, `implementer:k <second>`, back from its second step to its first,
// on an issue standing at at: report is the phases row of the second step's role the move reads,
// none where nil, and move makes the move on key.
type moveBack struct {
	second string
	at     phase.Phase
	report *record.PhaseRow
	move   func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
}

// moveBackStart is the start of w's first step, `implementer:k`, after back moved w there, and the
// run of the implementer's entry after that start (entryOf). Task m holds k at its step when
// busy and passes on its own pull request (seedTaskPRs). Otherwise m is done and w starts at
// once. Task w holds the issue branch and reads its own #42 again after the wait.
func moveBackStart(t *testing.T, back moveBack, busy bool) (record.SuperviseRequest, record.Run) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, back.at)
	m := keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskDone, place: stepPlace(1)}
	if busy {
		m.state = record.TaskRunning
	}
	last := "reviewer"
	if back.second == last {
		last = "tester"
	}
	seedKeyed(t, pool, root.Key, root.Generation, m,
		keyedTask{id: "w", steps: []string{"implementer:k", back.second}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "z", steps: []string{last}, needs: []string{"m", "w"}, state: record.TaskWaiting})
	seedTaskBranch(t, pool, root.Key, "w", "legion/"+root.Key)
	seedTaskPRs(t, pool, root.Key, "m")
	if back.report != nil {
		row := *back.report
		row.Issue, row.Claim = root.Key, agentClaim(t, root.Key, claim.Agent(back.second))
		seedPhase(t, pool, row)
	}

	back.move(t, pool, engine, root.Key)
	if busy {
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "w", stepPlace(1), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "w", stepPlace(1))
		taskMoves(t, pool, engine, root.Key, "m", TriggerImplementationReady, "")
	}
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "w", stepPlace(1), record.StepWaitNone)
	start := newestStart(t, pool, root.Key, claim.RoleImplementer)
	assertStartOf(t, start, "w")
	return start, entryOf(t, pool, root.Key, claim.RoleImplementer)
}

// A move back whose step waits for its agent keeps what makes it a move back until the agent is
// free: task w, `implementer:k <second>`, is moved back from its second step to its first, whose
// agent k does task m's step, so it waits for k; m passes, and w's step starts for k. That start is
// told word for word what the start of the same move back is told where k was free: the report of
// the step that sent the work back, once, with the head it names, the pull request, and the move's
// own reason, a person's or a review's text. Each start's entry counts as raised by a move back
// (record.RunEntry.MovedBack), from the phase the move left (record.RunEntry.From). Three
// move backs: a tester's fail, which gives a report and no reason; a review's request for changes,
// which gives both; and the owner's send-back, which gives a reason alone.
//
// The fault it catches is a move back that, once it has waited for its agent, starts as a step the
// task reached going forward: told nothing of the report or the reason that sent the work back, and
// its entry fence taking the completion of the entry before it at the head the record holds (its
// control: the start after a wait for its agent that tells no start reason).
func TestAMoveBackWhoseAgentIsBusyKeepsItsMarkThroughTheWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		back moveBack
		// names is each name the start of the move back holds: the head of the report, the pull
		// request and the move's reason.
		names    []string
		handoffs int
	}{
		{
			name: "a tester's fail",
			back: moveBack{second: "tester", at: phase.Testing,
				report: &record.PhaseRow{Role: claim.RoleTester, HandoffRecord: "test-w", HandoffVersion: 1, HandoffCommit: "head-w", Verdict: "fail", StepTask: "w", StepPlace: 2},
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					taskMoves(t, pool, engine, key, "w", TriggerTesterFailed, "")
				}},
			names:    []string{"head-w", "sjawhar/legion#42"},
			handoffs: 1,
		},
		{
			name: "a review's request for changes",
			back: moveBack{second: "reviewer", at: phase.Reviewing,
				report: &record.PhaseRow{Role: claim.RoleReviewer, HandoffRecord: "review-w", HandoffVersion: 1, HandoffCommit: "head-w", StepTask: "w", StepPlace: 2},
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					taskMoves(t, pool, engine, key, "w", TriggerReviewRejected, changesBody)
				}},
			names:    []string{"head-w", "sjawhar/legion#42", changesBody},
			handoffs: 1,
		},
		{
			name: "the owner's send-back",
			back: moveBack{second: "reviewer", at: phase.Implementing,
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					ownersMoveBack(t, pool, engine, key, "w", "the owner sends the work back")
				}},
			names: []string{"sjawhar/legion#42", "the owner sends the work back"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, atRun := moveBackStart(t, tc.back, false)
			waited, waitedRun := moveBackStart(t, tc.back, true)
			t.Run("told", func(t *testing.T) {
				if waited.Task != at.Task {
					t.Fatalf("the start after the wait for k is told %q,\nwant what the start where k was free is told: %q", waited.Task, at.Task)
				}
			})
			t.Run("entry mark", func(t *testing.T) {
				if !atRun.Entry.MovedBack || !waitedRun.Entry.MovedBack || waitedRun.Entry.From != atRun.Entry.From {
					t.Fatalf("the implementer's entry is counted as raised by a move back %t from %q where k was free and %t from %q after the wait for k, want both, from one phase",
						atRun.Entry.MovedBack, atRun.Entry.From, waitedRun.Entry.MovedBack, waitedRun.Entry.From)
				}
			})
			t.Run("report and names", func(t *testing.T) {
				if slices.ContainsFunc(tc.names, func(name string) bool { return !strings.Contains(at.Task, name) }) ||
					strings.Count(at.Task, "Handoff:") != tc.handoffs {
					t.Fatalf("the start of the move back is told %q,\nwant the report %d times and the names %q", at.Task, tc.handoffs, tc.names)
				}
			})
		})
	}
}

// A step of the one task of a plan of one starts at once for its agent, which no other task holds,
// the outcome a step of several tasks reaches once its agent is free: task x is `implementer
// tester:k`, and its implementer's pass starts its tester's step for k in that transaction, with
// nothing of it waiting; task w is `implementer:k reviewer` at its review, and the owner's move
// back to its first step starts that step for k at once.
//
// It is the twin of TestATransitionToTheNextStepOfABusyAgentWaits on a plan of one task.
func TestAStepOfThePlansOneTaskStartsForItsAgentAtOnce(t *testing.T) {
	t.Parallel()
	t.Run("the next step", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "x", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting})

		firstStep(t, pool, engine, root.Key)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(1), record.StepWaitNone)

		taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "x", stepPlace(2), record.StepWaitNone)
		if starts := startsIn(t, pool, root.Key, claim.RoleTester, phase.Testing); len(starts) != 1 {
			t.Fatalf("the tester's starts of %s = %+v, want the one of x's agent k", root.Key, starts)
		}
	})

	t.Run("the owner's move back", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Reviewing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "w", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)})

		ownersMoveBack(t, pool, engine, root.Key, "w", "the owner sends the work back")

		assertWaits(t, tasksOf(t, pool, engine, root.Key), "w", stepPlace(1), record.StepWaitNone)
		if starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Implementing); len(starts) != 1 {
			t.Fatalf("the implementer's starts of %s after the move back = %+v, want the one of w's agent k", root.Key, starts)
		}
	})
}

// This starts from the state the owner migration leaves; no register_plan reaches it.
// a owns its held reviewer start, b runs on k, c waits for k on the workflow core's one wait its
// start opened while b held k (coreWait), and z needs all three. The issue stands in implementing
// beside a's wait. Each case seeds that migrated state directly with seedTasks and cwOwnedWait
// rather than changing a running one-task plan.
// b's pass frees k for c; if b's next step also needs k, b waits behind c. A settle while b
// still holds k starts nothing. If a's held reviewer also uses k, it neither reserves k against
// c nor takes c's turn when b frees it. No case starts a's held review.
func TestAFreedAgentIsHandedOnWhileAnotherTasksStartWaitsOnChildren(t *testing.T) {
	t.Parallel()
	t.Run("b finishes and frees k", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		for _, task := range []string{"b", "c"} {
			seedTaskBranch(t, pool, root.Key, task, claim.TaskBranch(root.Key, task))
		}
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.Implementing, "in_progress")
		seedRun(t, pool, root.Key, root.Generation, "b", 1, agentClaim(t, root.Key, "k"), true)
		seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), PlanTask: "b", Branch: claim.TaskBranch(root.Key, "b"),
			Generation: root.Generation, Phase: phase.Implementing, Task: "Continue b. Task: b.", NeedsSlot: true})
		root = storedIssue(t, pool, root.Key)
		coreWait(t, pool, engine, root.Key, "c", stepPlace(1), claim.RoleImplementer)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitAgent)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")

		seedTaskPRs(t, pool, root.Key, "b")
		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "c")
	})

	t.Run("b's next step also uses k", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer:k", "reviewer:k"}, agents: []claim.Agent{"k", "k"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		for _, task := range []string{"b", "c"} {
			seedTaskBranch(t, pool, root.Key, task, claim.TaskBranch(root.Key, task))
		}
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.Implementing, "in_progress")
		seedRun(t, pool, root.Key, root.Generation, "b", 1, agentClaim(t, root.Key, "k"), true)
		seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), PlanTask: "b", Branch: claim.TaskBranch(root.Key, "b"),
			Generation: root.Generation, Phase: phase.Implementing, Task: "Continue b. Task: b.", NeedsSlot: true})
		root = storedIssue(t, pool, root.Key)
		coreWait(t, pool, engine, root.Key, "c", stepPlace(1), claim.RoleImplementer)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitAgent)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")

		// Put a merged pull request on b's own branch so b's move onto its reviewer's step is not
		// held by the open child (childrenHoldingStart), while a's move, on stepRoot's #42 on the
		// issue's branch, which a took, still is.
		seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.Repo, Branch: claim.TaskBranch(root.Key, "b"),
			Base: root.DefaultBranch, Number: 11, State: record.PullRequestMerged, HeadSHA: "head-b"})

		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "c")
		assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "b", stepPlace(2))
	})

	t.Run("k is still held by b", func(t *testing.T) {
		pool := migratedPool(t)
		engine, logged := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"tester", "reviewer"}, agents: []claim.Agent{"tester", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		for _, task := range []string{"b", "c"} {
			seedTaskBranch(t, pool, root.Key, task, claim.TaskBranch(root.Key, task))
		}
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.Implementing, "in_progress")
		seedRun(t, pool, root.Key, root.Generation, "b", 1, agentClaim(t, root.Key, "k"), true)
		seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), PlanTask: "b", Branch: claim.TaskBranch(root.Key, "b"),
			Generation: root.Generation, Phase: phase.Implementing, Task: "Continue b. Task: b.", NeedsSlot: true})
		root = storedIssue(t, pool, root.Key)
		coreWait(t, pool, engine, root.Key, "c", stepPlace(1), claim.RoleImplementer)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitAgent)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")

		// Touch the issue in a settled transaction while b still holds k: the core's hand-on must
		// see b's running step and leave c waiting, without logging a hand-on.
		logged.Reset()
		applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
			return engine.store.DeleteHandover(ctx, tx, root.Key)
		})

		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "b", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "c", stepPlace(1))
		if line := logged.String(); strings.Contains(line, `msg="workflow: a freed agent starts the step that waited for it"`) {
			t.Fatalf("the settle while b holds k logged %q, want no hand-on line", line)
		}
	})

	t.Run("a's held start shares k", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"tester", "reviewer:k"}, agents: []claim.Agent{"tester", "k"}, state: record.TaskRunning, place: stepPlace(2)},
			planTask{id: "b", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:k"}, agents: []claim.Agent{"k"}, state: record.TaskWaiting},
			planTask{id: "z", steps: []string{"reviewer"}, agents: []claim.Agent{"reviewer-z"}, needs: []string{"a", "b", "c"}, state: record.TaskWaiting})
		for _, task := range []string{"b", "c"} {
			seedTaskBranch(t, pool, root.Key, task, claim.TaskBranch(root.Key, task))
		}
		mirrorChild(t, pool, cwChild, root.Key, "todo", 1)
		cwOwnedWait(t, pool, root.Key, "a", phase.Reviewing, phase.Implementing, "in_progress")
		seedRun(t, pool, root.Key, root.Generation, "b", 1, agentClaim(t, root.Key, "k"), true)
		seedOutboxRow(t, pool, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), PlanTask: "b", Branch: claim.TaskBranch(root.Key, "b"),
			Generation: root.Generation, Phase: phase.Implementing, Task: "Continue b. Task: b.", NeedsSlot: true})
		root = storedIssue(t, pool, root.Key)
		coreWait(t, pool, engine, root.Key, "c", stepPlace(1), claim.RoleImplementer)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(1), record.StepWaitAgent)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "b")
		before := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, before, "a", stepPlace(2), record.StepWaitNone)
		if waiting := issueOf(t, pool, engine, root.Key); waiting.ChildrenWait.Start != phase.Reviewing {
			t.Fatalf("the start %s's wait holds before b finishes = %s, want a's reviewing", root.Key, waiting.ChildrenWait.Start)
		}

		seedTaskPRs(t, pool, root.Key, "b")
		taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
		assertWaits(t, tasks, "c", stepPlace(1), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), "c")
		assertWaits(t, tasks, "a", stepPlace(2), record.StepWaitNone)
		if waiting := issueOf(t, pool, engine, root.Key); waiting.Phase != phase.Implementing || waiting.ChildrenWait == nil ||
			waiting.ChildrenWait.Start != phase.Reviewing || waiting.ChildrenWait.Owner != root.ChildrenWait.Owner {
			t.Fatalf("%s after b finishes stands in %s holding %+v, want c's implementing phase holding a's reviewing", root.Key, waiting.Phase, waiting.ChildrenWait)
		}
		assertNothingStarted(t, pool, root.Key, "a", stepPlace(2))
	})
}

func TestGitHubReviewsDoNotDecideAStepThatWaitsForItsAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		review intake.PullRequestReview
	}{
		{name: "the previous reviewer's request for changes", review: intake.PullRequestReview{
			Repo: "sjawhar/legion", Number: 44, ID: 1, State: "changes_requested", CommitID: headOne,
			Author: testReviewApp, Body: "Rename the widget.", SubmittedAt: stepClock.Add(-time.Minute)}},
		{name: "a maintainer's approval", review: intake.PullRequestReview{
			Repo: "sjawhar/legion", Number: 44, ID: 2, State: "approved", CommitID: "head-c",
			Author: "a-writer", AuthorCanWrite: true, Body: "Looks good.", SubmittedAt: stepClock}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "c", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "c")
			k := agentClaim(t, root.Key, "k")
			// An old completed round may leave its decision on the stored row before the next entry.
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: 2,
				HandoffRecord: "review-c", HandoffVersion: 1, Summary: "reviewed",
				Decision: &record.ReviewDecision{State: "changes_requested", Body: "Rename the widget.", Head: headOne}})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: 2}, k,
				record.RunEntry{Entry: 1, Task: "Review C at #44."}, stepClock.Add(-time.Hour), false)
			seedClaimSession(t, pool, k, "ses-reviewer")
			assertUndecided := func(when string, entry int64) {
				t.Helper()
				row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", 2)
				run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"c", 2}]
				if run.Entry.Entry != entry || run.Claim != k || row.Decision != nil {
					t.Fatalf("C's review %s: run %+v, decision %+v; want entry %d on %s and no decision", when, run, row.Decision, entry, k)
				}
			}

			taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			review := tc.review
			if review.Author == testReviewApp {
				review.Submitted = submittedAt(k, headOne, 1)
			}
			apply := applyFacts(t, pool, engine)
			apply("review-in-the-wait", review)
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
			assertUndecided("during the wait", 1)
			if seen := pullRequestsOf(t, pool, root.Key)[44].ReviewSeen; seen.ID != 0 || !seen.SubmittedAt.IsZero() {
				t.Fatalf("GitHub review wrote a deciding revision during the wait: %+v", seen)
			}

			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
			assertWaits(t, tasks, "c", stepPlace(2), record.StepWaitNone)
			assertUndecided("after hand-on", 2)
			deliverStart(t, pool, root.Key, "c", claim.RoleReviewer)
			report := reviewCompletion(t, pool, root.Key, "head-c", "pass")
			mustTake(t, "the unblocked reviewer's completion", apply("c-review-pass", report))
			assertTask(t, tasksOf(t, pool, engine, root.Key), "c", record.TaskDone, stepPlace(2))
		})
	}
}

func TestAGitHubApprovalCannotStartAKeyedReviewersFirstRun(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return engine.store.DeletePullRequest(t.Context(), tx, "sjawhar/legion", 42)
	})
	seedTaskPRs(t, pool, root.Key, "a", "b")
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2})
	aRun := seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, k,
		record.RunEntry{Entry: 1, Task: "Review A at #44."}, stepClock, true)
	seedClaimSession(t, pool, k, "ses-k")
	assertRun := func(when string, entry int64, wantWorker claim.Token) {
		t.Helper()
		row, found := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "b", 2)
		run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"b", 2}]
		if run.Entry.Entry != entry || run.Claim != wantWorker || row.Decision != nil {
			t.Fatalf("B's review %s: run %+v, decision %+v; want entry %d, claim %s, no decision", when, run, row.Decision, entry, wantWorker)
		}
		if entry == 0 && found != record.NoRowOfTheStep || entry != 0 && found != record.RowOfTheStep {
			t.Fatalf("B's review %s: entry %d has phase-row lookup %d", when, entry, found)
		}
		var worker claim.Token
		onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) (err error) {
			worker, err = entryWorker(s, claim.RoleReviewer, run)
			return err
		})
		if worker != k {
			t.Fatalf("the worker of B's review %s = %s, want %s", when, worker, k)
		}
	}

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitAgent)
	assertRun("before the GitHub review", 0, "")
	apply := applyFacts(t, pool, engine)
	apply("review-in-the-wait", intake.PullRequestReview{Repo: "sjawhar/legion",
		Number: 45, ID: 1, State: "approved", CommitID: "head-b", Author: "a-writer", AuthorCanWrite: true,
		Body: "Looks good.", SubmittedAt: stepClock.Add(time.Hour)})
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitAgent)
	assertRun("during the wait", 0, "")

	mustTake(t, "A's completion frees the keyed agent", apply("a-review-pass", reviewCompletionOfRun(root.Key, aRun, "head-a", "pass")))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)
	assertRun("after A completed", 2, k)
	deliverStart(t, pool, root.Key, "b", claim.RoleReviewer)
	report := reviewCompletion(t, pool, root.Key, "head-b", "pass")
	report.HandoffRecord = "review-b"
	mustTake(t, "B's own completion", apply("b-review-pass", report))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskDone, stepPlace(2))
}

func TestALateGitHubReviewDoesNotOverwriteAStoredReviewRevisionOrDecideTheNextRun(t *testing.T) {
	t.Parallel()
	raised := stepClock.Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{name: "a submission that names the entry", entry: 1},
		{name: "a submission that names no entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			key := root.Key
			seedKeyed(t, pool, key, root.Generation,
				keyedTask{id: "a", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "b", steps: []string{"implementer", "reviewer:r", "tester:k"}, state: record.TaskRunning, place: stepPlace(2)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, key, "b")
			pr := pullRequestsOf(t, pool, key)[44]
			pr.ReviewSeen = record.ReviewOrder{ID: 1, SubmittedAt: raised}
			seedPR(t, pool, pr)
			reviewer := agentClaim(t, key, "r")
			late := intake.PullRequestReview{Repo: pr.Repo, Number: pr.Number, ID: 2, State: "changes_requested", CommitID: pr.HeadSHA,
				Author: testReviewApp, Body: "Rename the widget.", Submitted: submittedAt(reviewer, pr.HeadSHA, tc.entry), SubmittedAt: raised.Add(time.Minute)}
			seedPhase(t, pool, record.PhaseRow{Issue: key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2})
			run := seedRunAt(t, pool, key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
				record.RunEntry{Entry: 1, Task: "Review B at #44."}, raised, true)
			seedClaimSession(t, pool, reviewer, "ses-reviewer")
			assertSeen := func(when string) {
				t.Helper()
				if seen := pullRequestsOf(t, pool, key)[pr.Number].ReviewSeen; seen.ID != pr.ReviewSeen.ID ||
					!seen.SubmittedAt.Equal(pr.ReviewSeen.SubmittedAt) {
					t.Fatalf("B's stored review revision %s = %+v, want %+v", when, seen, pr.ReviewSeen)
				}
			}
			assertSeen("before completion")
			apply := applyFacts(t, pool, engine)
			mustTake(t, "B's review completion releases it to testing", apply("b-review-pass", reviewCompletionOfRun(key, run, pr.HeadSHA, "pass")))
			assertWaits(t, tasksOf(t, pool, engine, key), "b", stepPlace(3), record.StepWaitAgent)
			assertSeen("after completion")

			const delivery = "review-in-the-wait"
			mustTake(t, tc.name, apply(delivery, late))
			if !processedEvent(t, pool, delivery) {
				t.Fatalf("no processed event for B's late GitHub review %q", delivery)
			}
			assertWaits(t, tasksOf(t, pool, engine, key), "b", stepPlace(3), record.StepWaitAgent)
			row, _ := record.StepRowOf(issuePhases(t, pool, key), claim.RoleReviewer, "b", 2)
			first := roleEntryRuns(t, pool, key, claim.RoleReviewer)[rowStep{"b", 2}]
			if first.Entry.Entry != 1 || row.Decision == nil || row.Decision.State != "approved" || row.Decision.Head != pr.HeadSHA {
				t.Fatalf("the late request for changes altered the reviewer's verdict: %+v", row.Decision)
			}
			assertSeen("after the late GitHub review")

			taskMoves(t, pool, engine, key, "a", TriggerImplementationReady, "")
			tasks := tasksOf(t, pool, engine, key)
			assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
			assertWaits(t, tasks, "b", stepPlace(3), record.StepWaitNone)
			taskMoves(t, pool, engine, key, "b", TriggerTesterFailed, "")
			taskMoves(t, pool, engine, key, "b", TriggerImplementationReady, "")
			assertRoundTwo := func(when string) {
				t.Helper()
				assertWaits(t, tasksOf(t, pool, engine, key), "b", stepPlace(2), record.StepWaitNone)
				row, _ := record.StepRowOf(issuePhases(t, pool, key), claim.RoleReviewer, "b", 2)
				restarted := roleEntryRuns(t, pool, key, claim.RoleReviewer)[rowStep{"b", 2}]
				if restarted.Entry.Entry != 2 || row.Decision != nil {
					t.Fatalf("B's review %s stands at entry %d with decision %+v, want entry 2 without a decision", when, restarted.Entry.Entry, row.Decision)
				}
				assertSeen(when)
			}
			assertRoundTwo("before redelivery")
			if result := apply(delivery, late); !result.Duplicate {
				t.Fatalf("same GitHub delivery = %+v, want a duplicate", result)
			}
			mustTake(t, "same review with a new delivery ID", apply("review-in-round-2", late))
			assertRoundTwo("after redelivery")
		})
	}
}
