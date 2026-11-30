package workflow

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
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
// as `role` or `role:key`, its needs, `merges` and `part_of` attributes, and where it stands.
// No agent is named beside the steps: seedKeyed names each from the steps' keys alone.
type keyedTask struct {
	id     string
	steps  []string
	needs  []string
	merges bool
	partOf string
	state  record.TaskState
	place  record.TaskPlace
}

// seedKeyed writes version 1 of the owner's plan of key at generation, holding tasks (seedTasks),
// with the agent of each step named by the base's one rule of a name (record.NameAgents), where
// each key the steps name holds its own word as its name: so the steps of key k are one agent, k,
// in every task, and a step with no key is the agent of its own role (record.RoleName). Taking a
// key off a step gives that step an agent of its own.
func seedKeyed(t *testing.T, pool *pgxpool.Pool, key string, generation uint64, tasks ...keyedTask) {
	t.Helper()
	var steps []record.PlanStep
	var held []record.KeyName
	for _, task := range tasks {
		for i, word := range task.steps {
			role, agentKey, _ := strings.Cut(word, ":")
			steps = append(steps, record.PlanStep{Issue: key, Generation: generation, Task: task.id, Position: i + 1, Role: role, AgentKey: agentKey})
			if agentKey != "" {
				held = append(held, record.KeyName{Name: claim.Agent(agentKey), AgentKey: agentKey, Generation: generation})
			}
		}
	}
	named := record.NameAgents(nil, steps, held)
	seeded := make([]planTask, len(tasks))
	for i, task := range tasks {
		seeded[i] = planTask{id: task.id, steps: task.steps, needs: task.needs, merges: task.merges,
			partOf: task.partOf, state: task.state, place: task.place}
		for _, step := range named {
			if step.Task == task.id {
				seeded[i].agents = append(seeded[i].agents, step.Agent)
			}
		}
	}
	seedTasks(t, pool, key, generation, seeded...)
}

// waitEngine is returnEngine under a deployment that also defines the agent k, whose name is a
// key's and no role of Legion's (an agent runs in the slot of its name, which a deployment builds
// only for a role it defines: Walk.lostAt), logging into a buffer the test reads, on a clock one
// second later at each read, so each wait a step begins begins later than the one before it, as in
// production.
func waitEngine() (*Engine, *bytes.Buffer) {
	engine := returnEngine()
	roles := maps.Clone(engine.cfg.Deployment.Roles)
	roles["k"] = plan.RoleDef{Name: "k", Type: plan.BuiltinRoles()["implementer"].Type}
	engine.cfg.Deployment = plan.Deployment{Roles: roles}
	logged := &bytes.Buffer{}
	engine.log = slog.New(slog.NewTextHandler(logged, nil))
	tick := stepClock
	engine.cfg.Clock = func() time.Time {
		tick = tick.Add(time.Second)
		return tick
	}
	return engine, logged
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

// assertStartOf fails unless start is the start of task's step, under the claim of agent on key.
func assertStartOf(t *testing.T, start record.SuperviseRequest, key, task string, agent claim.Agent) {
	t.Helper()
	if want := agentClaim(t, key, agent); start.Claim != want || !strings.Contains(start.Task, " Task: "+task+".") {
		t.Fatalf("the start names the claim %s and the task %q, want the claim %s of agent %s and the task of task %s", start.Claim, start.Task, want, agent, task)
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
// phases row and the issue's pull request.
func ownersMoveBack(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task, reason string) {
	t.Helper()
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		pr, err := engine.store.PullRequest(ctx, tx, key)
		if err != nil {
			return err
		}
		row, err := engine.phaseRow(ctx, tx, key, claim.RoleArchitect)
		if err != nil {
			return err
		}
		return engine.transition(ctx, tx, s, TriggerBackward, stepPlace(1), row, pr, reason)
	})
}

// An agent does one step at a time: tasks x and y each have one step of the implementer keyed
// k, and z, a reviewer's, needs both. At the first step x and y run, and the one start queued is
// of x's step for agent k; y's step waits for its agent, with no start counted and no record of
// it, and the log says that it waits, for agent k, which runs step 1 of x. x's step passes: in that
// transaction y's step starts, for agent k, under k's claim. y's step passes: z starts.
//
// The fault it catches is one agent on two steps at one time (its control,
// p5-agent-wait-key.patch: the key taken off y's step, so the plan gives it an agent of its own,
// which starts at the first step beside x's, and the assertion of one start of the implementer
// fails).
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
	assertStartOf(t, starts[0], root.Key, "x", "k")
	assertNothingStarted(t, pool, root.Key, "y", stepPlace(1))
	if line := logged.String(); !strings.Contains(line, `msg="workflow: a step waits for its agent"`) || !strings.Contains(line, "task=y") ||
		!strings.Contains(line, "agent=k") || !strings.Contains(line, `runs="x 1"`) {
		t.Fatalf("the log of the first step = %q, want the line of a step that waits for its agent: task y, agent k, which runs x 1", line)
	}

	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "x", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), root.Key, "y", "k")

	taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "y", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "z", stepPlace(1), record.StepWaitNone)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleReviewer), root.Key, "z", "reviewer")
}

// The move of a task to its next step obeys the same rule as its first start: task x is
// `implementer tester:k`, y is `tester:k`, and z needs both. At the first step y's tester starts
// at once, for agent k. x's implementer passes: x stands at its tester's step, which waits for k,
// with nothing of it started, and the one start of the tester stands queued, y's. y's step ends:
// x's tester's step starts, for agent k.
//
// The owner's move back of a task to a step of k while k works another task waits the same way:
// task m runs its step of k, and w, `implementer:k reviewer`, stands at its review; the owner moves
// w back to its first step, which waits for k with nothing of it started. m passes, and w's step
// starts for k.
//
// The fault it catches is a rule that only the first start of a task obeys (its control,
// p5-agent-wait-first-only.patch: the wait read only at a task's first start, startReady, so the
// transition queues a second start of k).
func TestATransitionToTheNextStepOfABusyAgentWaits(t *testing.T) {
	t.Parallel()
	t.Run("the next step", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "x", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting},
			keyedTask{id: "y", steps: []string{"tester:k"}, state: record.TaskWaiting},
			keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})

		firstStep(t, pool, engine, root.Key)
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)

		taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")

		starts := roleStartsOf(t, pool, root.Key, claim.RoleTester)
		if len(starts) != 1 {
			t.Fatalf("the tester's starts of %s = %+v, want one: agent k does y's step, and x's waits", root.Key, starts)
		}
		assertStartOf(t, starts[0], root.Key, "y", "k")
		tasks = tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitAgent)
		assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))

		taskMoves(t, pool, engine, root.Key, "y", TriggerTesterPassed, "")

		tasks = tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "y", record.TaskDone, stepPlace(1))
		assertWaits(t, tasks, "x", stepPlace(2), record.StepWaitNone)
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleTester), root.Key, "x", "k")
	})

	t.Run("the owner's move back", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
			keyedTask{id: "w", steps: []string{"implementer:k", "reviewer"}, state: record.TaskRunning, place: stepPlace(2)},
			keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"m", "w"}, state: record.TaskWaiting})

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
		assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), root.Key, "w", "k")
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
			assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), root.Key, "y", "k")
			assertWaits(t, tasks, "x", stepPlace(2), tc.review)
			if tc.review == record.StepWaitAgent {
				assertNothingStarted(t, pool, root.Key, "x", stepPlace(2))
			}
		})
	}
}

// A freed agent takes the step that waited longest for it, not the step a move makes ready in the
// same act: the steps of tasks p and q wait for k, which does s's step, since t1 and t2, and r,
// which needs s, has a first step of k. s passes: r is ready and runs in that act, and its step
// waits for k behind p and q; p's step starts for k; q's and r's wait.
//
// The fault it catches is a step that takes an agent ahead of steps that waited for it longer
// (its control: start's check without the steps that wait, AgentWaiter, so r's step takes k and
// p and q keep waiting).
func TestAFreedAgentTakesTheStepThatWaitedLongest(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "q", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "r", steps: []string{"implementer:k"}, needs: []string{"s"}, state: record.TaskWaiting},
		keyedTask{id: "s", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p", "q", "r"}, state: record.TaskWaiting})
	t1, t2 := stepClock.Add(-2*time.Hour), stepClock.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if err := record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "p", record.StepWaitAgent, &t1); err != nil {
			return err
		}
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "q", record.StepWaitAgent, &t2)
	})

	taskMoves(t, pool, engine, root.Key, "s", TriggerImplementationReady, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "s", record.TaskDone, stepPlace(1))
	assertWaits(t, tasks, "p", stepPlace(1), record.StepWaitNone)
	assertWaits(t, tasks, "q", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "r", stepPlace(1), record.StepWaitAgent)
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), root.Key, "p", "k")
	assertNothingStarted(t, pool, root.Key, "r", stepPlace(1))
}

// aWaitsWhileMWorks is the issue TestAStepThatWaitsIsNoRunningStep reads: task m does its step of
// agent k, x, a tester's, has passed, and a, `implementer:k`, which needs x and comes before m in
// task id order, waits for k. z, a reviewer's, needs a and m.
func aWaitsWhileMWorks(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer:k"}, needs: []string{"x"}, state: record.TaskWaiting},
		keyedTask{id: "m", steps: []string{"implementer:k"}, state: record.TaskWaiting},
		keyedTask{id: "x", steps: []string{"tester"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"reviewer"}, needs: []string{"a", "m"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	taskMoves(t, pool, engine, root.Key, "x", TriggerTesterPassed, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "m", stepPlace(1), record.StepWaitNone)
	return pool, engine, root
}

// A step that waits is no running step, so no reader that gives work reaches it: task m does its
// step of agent k, x, a tester's, passes, and a, `implementer:k`, which needs x and comes before m
// in task id order, waits for k. The issue's running steps hold m's and not a's; the boot's resume
// reaches the claim of k once, at m's phase; and a failed claim of k holds m and leaves a waiting.
// A completion of k that names no task, which the engine reads as the task of the step k runs, is
// m's: m is done, and a is not.
//
// The fault it catches is a reader that gives a step that never started the work of its agent (its
// control: the issue's read of its running steps without the filter of the wait, so a's step is
// read as k's: the failed claim holds a, whose step never started, and k's completion makes a
// done and leaves m at work).
func TestAStepThatWaitsIsNoRunningStep(t *testing.T) {
	t.Parallel()
	t.Run("its reads, the boot's resume and a failed claim of k", func(t *testing.T) {
		pool, engine, root := aWaitsWhileMWorks(t)
		issue := issueOf(t, pool, engine, root.Key)
		if step, ok := issue.StepOfAgent("k"); !ok || step.Task != "m" || len(issue.Running) != 1 {
			t.Fatalf("the running steps of %s = %+v, want m's alone, of agent k: a's step waits", root.Key, issue.Running)
		}

		project, err := claim.ProjectToken("LEGION")
		if err != nil {
			t.Fatal(err)
		}
		k := agentClaim(t, root.Key, "k")
		if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, suspended_by)
			values ($1, $2, $3, $3, 'implementer', 1, 'ses', '/sessions/ses.jsonl', 'suspended', 0, 0, 0, 0, 'daemon')`,
			string(k), project, root.Key); err != nil {
			t.Fatalf("seed the suspended claim of k: %v", err)
		}
		var owners phaseOwners
		if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			var err error
			owners, err = engine.suspendedPhaseOwners(t.Context(), tx)
			return err
		}); err != nil {
			t.Fatalf("read the boot's owners: %v", err)
		}
		if len(owners.suspended) != 1 || owners.suspended[0].token != k || owners.suspended[0].scope.issue.Phase != phase.Implementing {
			t.Fatalf("the boot's owners of %s = %+v, want the claim of k once, at m's implementing", root.Key, owners.suspended)
		}

		mustTake(t, "the failure of k", applyFacts(t, pool, engine)("k-failed", failedClaimOf(t, root.Key, claim.RoleImplementer, "k")))
		tasks := tasksOf(t, pool, engine, root.Key)
		assertHeld(t, tasks, "m", stepPlace(1), "")
		assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
	})

	t.Run("k's completion moves m", func(t *testing.T) {
		pool, engine, root := aWaitsWhileMWorks(t)
		completed := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), Summary: "done", Commit: "head", HandoffRecord: "k-m", HandoffVersion: 1}

		mustTake(t, "k's completion", applyFacts(t, pool, engine)("k-implemented", completed))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "m", record.TaskDone, stepPlace(1))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	})
}

// The hand-on goes on to each issue a fact wrote after one the record does not hold: the fact
// writes LEGION-999, which the daemon records nothing of, and then LEGION-208, whose task p waits
// for agent k, which no step holds. The settle starts p's step for k.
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
		keyedTask{id: "p", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"p"}, state: record.TaskWaiting})
	since := stepClock.Add(-time.Hour)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().SetStepWait(t.Context(), tx, root.Key, root.Generation, "p", record.StepWaitAgent, &since)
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
	assertStartOf(t, newestStart(t, pool, root.Key, claim.RoleImplementer), root.Key, "p", "k")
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
// implementer's phases row after that start. Task m, `implementer:k`, holds k at its step where
// busy, and w's step waits for k until m passes; else m is done and w's step starts at once. z,
// which needs m and w, is of a role neither runs.
func moveBackStart(t *testing.T, back moveBack, busy bool) (record.SuperviseRequest, record.PhaseRow) {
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
	assertStartOf(t, start, root.Key, "w", "k")
	return start, storedPhaseRow(t, pool, root.Key, claim.RoleImplementer)
}

// A move back whose step waits for its agent keeps what makes it a move back until the agent is
// free: task w, `implementer:k <second>`, is moved back from its second step to its first, whose
// agent k does task m's step, so it waits for k; m passes, and w's step starts for k. That start is
// told word for word what the start of the same move back is told where k was free: the report of
// the step that sent the work back (under the labels the prompts read: Handoff:, Handoff commit:,
// Tester's verdict:), the pull request, then the move's own reason, a person's or a review's text,
// last, and that report once. Each start's entry counts as raised by a move back
// (record.PhaseRow.EntryMovedBack), from the phase the move left (record.PhaseRow.EntryFrom). Three
// move backs: a tester's fail, which gives a report and no reason; a review's request for changes,
// which gives both; and the owner's send-back, which gives a reason alone.
//
// The fault it catches is a move back that, once it has waited for its agent, starts as a step the
// task reached going forward: told nothing of the report or the reason that sent the work back, and
// its entry fence taking the completion of the entry before it at the head the record holds (its
// control, p5-hand-on-reason.patch: the start after a wait for its agent that tells no start
// reason).
func TestAMoveBackWhoseAgentIsBusyKeepsItsMarkThroughTheWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		back     moveBack
		told     string
		handoffs int
	}{
		{
			name: "a tester's fail",
			back: moveBack{second: "tester", at: phase.Testing,
				report: &record.PhaseRow{Role: claim.RoleTester, HandoffRecord: "test-w", HandoffVersion: 1, HandoffCommit: "head-w", Verdict: "fail", StepTask: "w", StepPlace: 2},
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					taskMoves(t, pool, engine, key, "w", TriggerTesterFailed, "")
				}},
			told:     " Handoff commit: head-w. Where a later version names another head, the head this task names is still head-w. Tester's verdict: fail. Pull request: #42.",
			handoffs: 1,
		},
		{
			name: "a review's request for changes",
			back: moveBack{second: "reviewer", at: phase.Reviewing,
				report: &record.PhaseRow{Role: claim.RoleReviewer, HandoffRecord: "review-w", HandoffVersion: 1, HandoffCommit: "head-w", StepTask: "w", StepPlace: 2},
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					taskMoves(t, pool, engine, key, "w", TriggerReviewRejected, changesBody)
				}},
			told:     " Handoff commit: head-w. Where a later version names another head, the head this task names is still head-w. Pull request: #42. Reason: " + changesBody,
			handoffs: 1,
		},
		{
			name: "the owner's send-back",
			back: moveBack{second: "reviewer", at: phase.Implementing,
				move: func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
					ownersMoveBack(t, pool, engine, key, "w", "the owner sends the work back")
				}},
			told: " Pull request: #42. Reason: the owner sends the work back.",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, atRow := moveBackStart(t, tc.back, false)
			waited, waitedRow := moveBackStart(t, tc.back, true)
			if waited.Task != at.Task {
				t.Fatalf("the start after the wait for k is told %q,\nwant what the start where k was free is told: %q", waited.Task, at.Task)
			}
			if !atRow.EntryMovedBack || !waitedRow.EntryMovedBack || waitedRow.EntryFrom != atRow.EntryFrom {
				t.Fatalf("the implementer's entry is counted as raised by a move back %t from %q where k was free and %t from %q after the wait for k, want both, from one phase",
					atRow.EntryMovedBack, atRow.EntryFrom, waitedRow.EntryMovedBack, waitedRow.EntryFrom)
			}
			if !strings.Contains(at.Task, tc.told) || strings.Count(at.Task, "Handoff:") != tc.handoffs {
				t.Fatalf("the start of the move back is told %q,\nwant the report %d times, the pull request, then the move's reason last: %q", at.Task, tc.handoffs, tc.told)
			}
		})
	}
}

// A step of the one task of a plan of one starts at once for its agent, which no other task holds,
// the outcome a step of several tasks reaches once its agent is free: task x is `implementer
// tester:k`, and its implementer's pass starts its tester's step for k in that transaction, under
// k's claim, with nothing of it waiting; task w is `implementer:k reviewer` at its review, and the
// owner's move back to its first step starts that step for k at once.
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
		if claims := startClaims(t, pool, root.Key, claim.RoleTester); len(claims) != 1 || claims[0] != agentClaim(t, root.Key, "k") {
			t.Fatalf("the tester's starts of %s name %v, want the one of x's agent k", root.Key, claims)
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
		if claims := startClaims(t, pool, root.Key, claim.RoleImplementer); len(claims) != 1 || claims[0] != agentClaim(t, root.Key, "k") {
			t.Fatalf("the implementer's starts of %s after the move back name %v, want the one of w's agent k", root.Key, claims)
		}
	})
}
