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

type keyedTask struct {
	id    string
	steps []string
	needs []string
	state record.TaskState
	place record.TaskPlace
}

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
		if refusals := plan.Refusals(given, record.BuiltinDeployment); len(refusals) != 0 {
			t.Fatalf("the plan of %s is not one Legion takes: %+v", key, refusals)
		}
		return nil
	})
}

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

func assertWaits(t *testing.T, tasks map[string]record.PlanTask, task string, place record.TaskPlace, wait record.StepWait) {
	t.Helper()
	assertTask(t, tasks, task, record.TaskRunning, place)
	if got := tasks[task].StepWait; got != wait {
		t.Fatalf("the step of task %s waits for %q, want %q", task, got, wait)
	}
}

func newestStart(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role) record.SuperviseRequest {
	t.Helper()
	starts := roleStartsOf(t, pool, key, role)
	if len(starts) == 0 {
		t.Fatalf("the outbox of %s holds no start of the %s", key, role)
	}
	return starts[len(starts)-1]
}

func assertStartOf(t *testing.T, start record.SuperviseRequest, task string) {
	t.Helper()
	if !strings.Contains(start.Task, " Task: "+task+".") {
		t.Fatalf("the %s's start names the task %q, want the task of task %s", start.Role, start.Task, task)
	}
}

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

func TestATransitionToTheNextStepOfABusyAgentWaits(t *testing.T) {
	t.Parallel()
	t.Run("the next step", func(t *testing.T) {
		pool := migratedPool(t)
		engine, _ := waitEngine()
		root := stepRoot(t, pool, phase.Admitted)
		seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
		seedKeyed(t, pool, root.Key, root.Generation,
			keyedTask{id: "p", steps: []string{"implementer:p", "reviewer"}, state: record.TaskDone, place: stepPlace(2)},
			keyedTask{id: "x", steps: []string{"implementer", "tester:k"}, state: record.TaskWaiting},
			keyedTask{id: "y", steps: []string{"implementer", "tester:k"}, needs: []string{"p"}, state: record.TaskWaiting},
			keyedTask{id: "z", steps: []string{"implementer", "reviewer"}, needs: []string{"x", "y"}, state: record.TaskWaiting})
		assertSupportedPlan(t, pool, root.Key, root.Generation)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return engine.store.DeletePullRequest(t.Context(), tx, root.Repo, 42)
		})
		seedTaskPRs(t, pool, root.Key, "p", "x", "y")

		firstStep(t, pool, engine, root.Key)
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "x", stepPlace(1), record.StepWaitNone)
		assertWaits(t, tasks, "y", stepPlace(1), record.StepWaitNone)

		taskMoves(t, pool, engine, root.Key, "y", TriggerImplementationReady, "")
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
		assertTask(t, tasks, "y", record.TaskDone, stepPlace(2))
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

func seedStepWaitingForBusyAgent(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	engine.cfg.Deployment = listingModels("m-a", "m-b").cfg.Deployment
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "busy", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "owed", steps: []string{"checker:k"}, state: record.TaskWaiting},
		keyedTask{id: "join", steps: []string{"reviewer"}, needs: []string{"busy", "owed"}, state: record.TaskWaiting})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutPlanRoles(t.Context(), tx, root.Key, root.Generation, 1, []record.PlanRole{
			{Issue: root.Key, Generation: root.Generation, Role: "checker", PlanVersion: 1, Type: plan.TypeTesting, Model: "m-b"},
		})
	})
	seedTaskPRs(t, pool, root.Key, "busy")
	coreWait(t, pool, engine, root.Key, "owed", stepPlace(1), "checker")
	assertNothingStarted(t, pool, root.Key, "owed", stepPlace(1))
	return pool, engine, root
}

func bootWithLostModelWhileAgentBusy(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) record.Notice {
	t.Helper()
	place := stepPlace(1)
	owed := record.ObligationRef{
		Kind: "start", Subject: root.Key + "/owed/1/checker/agent-wait",
		Episode: tasksOf(t, pool, engine, root.Key)["owed"].AgentWaitEffect,
	}
	if owed.Episode == 0 {
		t.Fatal("the waiting step holds no start obligation")
	}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	seedTreeLifecycle(t, pool, root.Key)
	engine.cfg.Deployment = lostChecker().cfg.Deployment
	var notice record.Notice
	for boot := int64(1); boot <= 2; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		tasks := tasksOf(t, pool, engine, root.Key)
		assertWaits(t, tasks, "owed", place, record.StepWaitAgent)
		assertTask(t, tasks, "busy", record.TaskRunning, place)
		assertNothingStarted(t, pool, root.Key, "owed", place)
		if got := tasks["owed"].AgentWaitEffect; got != owed.Episode {
			t.Fatalf("after boot %d the waiter holds episode %d, want %d", boot, got, owed.Episode)
		}
		if kinds := obligationsOf(t, pool, root.Key, "owed"); !slices.Equal(kinds, []string{"start"}) {
			t.Fatalf("after boot %d the waiter holds obligations %v, want its original start", boot, kinds)
		}
		errs := startErrorsOf(t, pool, root.Key)
		if len(errs) != 1 || !strings.Contains(errs[0], "checker") || !strings.Contains(errs[0], "m-b") {
			t.Fatalf("after boot %d the start refusals are %q, want one naming checker and its missing model", boot, errs)
		}
		notices := obligationNoticesOf(t, pool, root.Key, record.OutboxKindNotice, record.CoreObligationOwnerNotice)
		if len(notices) != 1 || notices[0].Claim != architect || notices[0].Reason != errs[0] ||
			notices[0].Obligation == nil || *notices[0].Obligation != owed {
			t.Fatalf("after boot %d the notices are %+v, want one to %s for %+v", boot, notices, architect, owed)
		}
		notice = notices[0]
	}
	return notice
}

func TestABootKeepsAStepWaitingForABusyAgentWhileTheModelIsMissing(t *testing.T) {
	t.Parallel()
	pool, engine, root := seedStepWaitingForBusyAgent(t)
	bootWithLostModelWhileAgentBusy(t, pool, engine, root)
	place := stepPlace(1)

	engine.cfg.Deployment = listingModels("m-a", "m-b").cfg.Deployment
	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 3})
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "owed", place, record.StepWaitAgent)
	assertNothingStarted(t, pool, root.Key, "owed", place)

	taskMoves(t, pool, engine, root.Key, "busy", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "owed", place, record.StepWaitNone)
	starts := roleStartsOf(t, pool, root.Key, "checker")
	if len(starts) != 1 || starts[0].PlanTask != "owed" {
		t.Fatalf("the checker's starts are %+v, want one for the waiting task", starts)
	}
	if errs := startErrorsOf(t, pool, root.Key); len(errs) != 0 {
		t.Fatalf("the started checker leaves refusals %q, want none", errs)
	}
	if notices := obligationNoticesOf(t, pool, root.Key, record.OutboxKindNotice, record.CoreObligationOwnerNotice); len(notices) != 1 {
		t.Fatalf("the architect has %d refusal notices after the start, want the original one", len(notices))
	}
}

func TestAWaitAndReleaseRefusalForTheSameMissingModelQueueOneNotice(t *testing.T) {
	t.Parallel()
	pool, engine, root := seedStepWaitingForBusyAgent(t)
	first := bootWithLostModelWhileAgentBusy(t, pool, engine, root)
	place := stepPlace(1)

	taskMoves(t, pool, engine, root.Key, "busy", TriggerImplementationReady, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "busy", record.TaskDone, place)
	assertWaits(t, tasks, "owed", place, record.StepWaitNone)
	assertNothingStarted(t, pool, root.Key, "owed", place)
	notices := obligationNoticesOf(t, pool, root.Key, record.OutboxKindNotice, record.CoreObligationOwnerNotice)
	if len(notices) != 1 || notices[0].Claim != first.Claim || notices[0].Reason != first.Reason ||
		notices[0].Obligation == nil || *notices[0].Obligation != *first.Obligation {
		t.Fatalf("after release with the same missing model the architect has %d refusal notices, want the original notice only: %+v",
			len(notices), notices)
	}
	if errs := startErrorsOf(t, pool, root.Key); !slices.Equal(errs, []string{first.Reason}) {
		t.Fatalf("after release the start refusals are %q, want the same missing-model refusal", errs)
	}
	var owed record.ObligationRef
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(t.Context(), `select o.kind, o.subject, o.episode
			from core_live_obligations o
			join core_start_errors e on e.issue = o.issue and e.project = o.project
				and e.generation = o.generation and e.owed_effect = o.episode
			where o.core = 'workflow' and o.issue = $1 and o.generation = $2 and o.kind = 'step'`,
			root.Key, int64(root.Generation)).Scan(&owed.Kind, &owed.Subject, &owed.Episode)
	})

	engine.cfg.Deployment = listingModels("m-a", "m-b").cfg.Deployment
	for boot := int64(3); boot <= 4; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		starts := roleStartsOf(t, pool, root.Key, "checker")
		if len(starts) != 1 || starts[0].PlanTask != "owed" || starts[0].Obligation == nil || *starts[0].Obligation != owed ||
			starts[0].ObligationGeneration != root.Generation {
			t.Fatalf("after boot %d the checker's starts are %+v, want one for the released obligation %+v", boot, starts, owed)
		}
		if errs := startErrorsOf(t, pool, root.Key); len(errs) != 0 {
			t.Fatalf("the started checker leaves refusals %q, want none", errs)
		}
	}
}

func TestABootDoesNotFindAnAgentWaitForAnotherRole(t *testing.T) {
	t.Parallel()
	pool, engine, root := seedStepWaitingForBusyAgent(t)
	place := stepPlace(1)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx := t.Context()
		before, err := engine.coreEvents.OwedStart(ctx, tx, root, "owed", place)
		if err != nil {
			return err
		}
		if before.Kind != "start" || before.Subject != root.Key+"/owed/1/checker/agent-wait" || before.Episode <= 0 {
			t.Fatalf("the control lookup found %+v, want the checker's open wait", before)
		}
		wrongRole := root.Key + "/owed/1/tester/agent-wait"
		tag, err := tx.Exec(ctx, `update core_live_obligations set subject = $1
			where core = 'workflow' and project = $2 and issue = $3 and generation = $4 and kind = $5 and subject = $6 and episode = $7`,
			wrongRole, root.Project, root.Key, int64(root.Generation), before.Kind, before.Subject, before.Episode)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			t.Fatalf("changed %d live wait subjects, want one", tag.RowsAffected())
		}
		got, err := engine.coreEvents.OwedStart(ctx, tx, root, "owed", place)
		if err != nil {
			return err
		}
		if got != (record.ObligationRef{}) {
			t.Fatalf("boot found %+v with a different role in the subject, want no current wait", got)
		}
		return nil
	})
}

func TestAFreedAgentKeepsItsOwedStepPendingWhileTheModelIsMissing(t *testing.T) {
	t.Parallel()
	pool, engine, root := seedStepWaitingForBusyAgent(t)

	engine.cfg.Deployment = lostChecker().cfg.Deployment
	taskMoves(t, pool, engine, root.Key, "busy", TriggerImplementationReady, "")
	assertTask(t, tasksOf(t, pool, engine, root.Key), "busy", record.TaskDone, stepPlace(1))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "owed", record.TaskRunning, stepPlace(1))
	assertNothingStarted(t, pool, root.Key, "owed", stepPlace(1))
	errs := startErrorsOf(t, pool, root.Key)
	if len(errs) != 1 || !strings.Contains(errs[0], "checker") || !strings.Contains(errs[0], "m-b") {
		t.Fatalf("the freed-agent start errors are %q, want one naming checker and its missing model", errs)
	}
	reason := errs[0]
	owed := refusalForArchitect(t, pool, root.Key, reason)
	seedTreeLifecycle(t, pool, root.Key)

	rebooted(t, pool)
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})
	assertTask(t, tasksOf(t, pool, engine, root.Key), "owed", record.TaskRunning, stepPlace(1))
	assertNothingStarted(t, pool, root.Key, "owed", stepPlace(1))
	if got := refusalForArchitect(t, pool, root.Key, reason); got != owed {
		t.Fatalf("the boot kept notice %+v, want the freed agent's pending obligation %+v", got, owed)
	}

	engine.cfg.Deployment = listingModels("m-a", "m-b").cfg.Deployment
	for boot := int64(2); boot <= 3; boot++ {
		rebooted(t, pool)
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		starts := roleStartsOf(t, pool, root.Key, "checker")
		if len(starts) != 1 || starts[0].PlanTask != "owed" || starts[0].Obligation == nil || *starts[0].Obligation != owed ||
			starts[0].ObligationGeneration != root.Generation {
			t.Fatalf("after boot %d the checker's starts are %+v, want one for the original obligation %+v", boot, starts, owed)
		}
		assertWaits(t, tasksOf(t, pool, engine, root.Key), "owed", stepPlace(1), record.StepWaitNone)
		if errs := startErrorsOf(t, pool, root.Key); len(errs) != 0 {
			t.Fatalf("the started checker leaves start errors %q, want none", errs)
		}
		if got := refusalForArchitect(t, pool, root.Key, reason); got != owed {
			t.Fatalf("the architect's notice names %+v, want the original obligation %+v", got, owed)
		}
	}
}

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

func aWaitsWhileMWorks(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer:k", "reviewer"}, needs: []string{"x"}, state: record.TaskWaiting},
		keyedTask{id: "m", steps: []string{"implementer:k", "reviewer"}, state: record.TaskWaiting},
		keyedTask{id: "p", steps: []string{"implementer:p", "reviewer"}, state: record.TaskDone, place: stepPlace(2)},
		keyedTask{id: "x", steps: []string{"implementer", "tester"}, needs: []string{"p"}, state: record.TaskWaiting},
		keyedTask{id: "z", steps: []string{"implementer", "reviewer"}, needs: []string{"a", "m"}, state: record.TaskWaiting})
	assertSupportedPlan(t, pool, root.Key, root.Generation)
	seedTaskBranch(t, pool, root.Key, "p", claim.TaskBranch(root.Key, "p"))
	firstStep(t, pool, engine, root.Key)
	seedTaskPRs(t, pool, root.Key, "x")
	taskMoves(t, pool, engine, root.Key, "x", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "x", TriggerTesterPassed, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertWaits(t, tasks, "a", stepPlace(1), record.StepWaitAgent)
	assertWaits(t, tasks, "m", stepPlace(1), record.StepWaitNone)
	return pool, engine, root
}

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
		starts := roleStartsOf(t, pool, root.Key, claim.RoleImplementer)
		named := make([]string, 0, len(starts))
		for _, start := range starts {
			if start.PlanTask == "a" || start.PlanTask == "m" {
				named = append(named, start.PlanTask)
			}
		}
		if !slices.Equal(named, []string{"m"}) {
			t.Fatalf("the implementer's starts after k's failure name %v, want m's and none of a's", named)
		}
	})

	t.Run("k's completion moves m", func(t *testing.T) {
		pool, engine, root := aWaitsWhileMWorks(t)
		completed := intake.HandoffComplete{Generation: root.Generation, Issue: root.Key, Role: claim.RoleImplementer,
			Claim: agentClaim(t, root.Key, "k"), Summary: "done", Commit: "head", HandoffRecord: "k-m", HandoffVersion: 1}

		mustTake(t, "k's completion", complete(t, pool, engine, "k-implemented", completed))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "m", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	})
}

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

	if owners := bootOwners(t, pool, engine); len(owners) != 1 || owners[0].token != k || owners[0].scope.standsAt() != phase.Implementing {
		t.Fatalf("the boot's owners of %s = %+v, want k's stored run claim once, at implementing", root.Key, owners)
	}
}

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

type moveBack struct {
	second string
	at     phase.Phase
	report *record.PhaseRow
	move   func(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string)
}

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

func TestAMoveBackWhoseAgentIsBusyKeepsItsMarkThroughTheWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		back     moveBack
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

func TestAReviewAppReviewDecidesNothingForAStepThatWaitsForItsAgent(t *testing.T) {
	t.Parallel()
	raised := stepClock.Add(-time.Hour)
	for _, shape := range []struct {
		name     string
		steps    []string
		reviewer int
	}{
		{name: "a step of its own", steps: []string{"implementer", "reviewer:k"}, reviewer: 2},
	} {
		for _, tc := range []struct {
			name    string
			review  intake.PullRequestReview
			decides string
		}{
			{name: "a late review-App review of the round before", review: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 44, ID: 1,
				State: "changes_requested", CommitID: headOne, Author: testReviewApp, Body: "rename the widget", SubmittedAt: raised.Add(time.Minute)}},
			{name: "a person's approval", review: intake.PullRequestReview{Repo: "sjawhar/legion", Number: 44, ID: 2, State: "approved",
				CommitID: "head-c", Author: "a-writer", AuthorCanWrite: true, Body: "Approved on the owner's account.",
				SubmittedAt: raised.Add(2 * time.Hour)}, decides: "approved"},
		} {
			t.Run(shape.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				engine, _ := waitEngine()
				root := stepRoot(t, pool, phase.Implementing)
				seedKeyed(t, pool, root.Key, root.Generation,
					keyedTask{id: "b", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "c", steps: shape.steps, state: record.TaskRunning, place: stepPlace(1)},
					keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"b", "c"}, state: record.TaskWaiting})
				seedTaskPRs(t, pool, root.Key, "c")
				k := agentClaim(t, root.Key, "k")
				seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: k, StepTask: "c", StepPlace: shape.reviewer,
					HandoffRecord: "review-c", HandoffVersion: 1, Summary: "reviewed",
					Decision: &record.ReviewDecision{State: "changes_requested", Body: "rename the widget", Head: headOne}})
				seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "c", Kind: record.PlaceStep, Place: shape.reviewer}, k,
					record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: c. Phase: reviewing. Pull request: #44."}, raised, false)
				seedClaimSession(t, pool, k, "ses-reviewer")
				assertRound := func(when string, entry int64) {
					t.Helper()
					row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "c", shape.reviewer)
					switch run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"c", shape.reviewer}]; {
					case run.Entry.Entry != entry:
						t.Fatalf("c's reviewer's run %s stands at entry %d, want %d", when, run.Entry.Entry, entry)
					case tc.decides == "" && row.Decision != nil:
						t.Fatalf("c's reviewer's row %s holds %+v, want no decision and no refusal: a review-App review decides nothing for a step that waits for its agent",
							when, *row.Decision)
					case tc.decides != "" && (row.Decision == nil || row.Decision.State != tc.decides || !row.Decision.Person):
						t.Fatalf("c's reviewer's row %s holds %+v, want the person's decision %s", when, row.Decision, tc.decides)
					}
				}

				taskMoves(t, pool, engine, root.Key, "c", TriggerImplementationReady, "")
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)

				review := tc.review
				if review.Author == testReviewApp {
					review.Submitted = submittedAt(k, headOne, 1)
				}
				mustTake(t, tc.name, applyFacts(t, pool, engine)("review-in-the-wait", review))
				assertWaits(t, tasksOf(t, pool, engine, root.Key), "c", stepPlace(2), record.StepWaitAgent)
				assertRound("during the wait", 1)

				taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
				tasks := tasksOf(t, pool, engine, root.Key)
				assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
				assertWaits(t, tasks, "c", stepPlace(2), record.StepWaitNone)
				assertRound("in the round the hand-on started", 2)
			})
		}
	}
}

func TestAPersonsReviewBeforeAKeyedReviewersEntryLeavesItsStepToThatAgent(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, _ := waitEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(2)},
		keyedTask{id: "b", steps: []string{"implementer", "reviewer:k"}, state: record.TaskRunning, place: stepPlace(1)},
		keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	seedTaskPRs(t, pool, root.Key, "b")
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, StepTask: "a", StepPlace: 2})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "a", Kind: record.PlaceStep, Place: 2}, k,
		record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: a. Phase: reviewing."}, stepClock, true)
	seedClaimSession(t, pool, k, "ses-k")
	assertRow := func(when string, entry int64) {
		t.Helper()
		row, found := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "b", 2)
		run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"b", 2}]
		wantWorker := claim.Token("")
		if entry != 0 {
			wantWorker = k
		}
		switch {
		case found != record.RowOfTheStep || run.Entry.Entry != entry:
			t.Fatalf("b's reviewer's run %s is %+v (row found %d), want entry %d", when, run, found, entry)
		case run.Claim != wantWorker:
			t.Fatalf("b's reviewer's run %s names claim %s, want %s", when, run.Claim, wantWorker)
		case row.Decision == nil || row.Decision.State != "approved" || !row.Decision.Person:
			t.Fatalf("b's reviewer's row %s holds %+v, want the person's approval", when, row.Decision)
		}
		var worker claim.Token
		onTask(t, pool, engine, root.Key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) (err error) {
			worker, err = entryWorker(s, claim.RoleReviewer, run)
			return err
		})
		if worker != k {
			t.Fatalf("the worker of b's reviewer's step %s is %s, want its planned claim %s before the start and its stored claim after it", when, worker, k)
		}
	}

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitAgent)
	if _, found := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "b", 2); found != record.NoRowOfTheStep {
		t.Fatalf("b's reviewer's step waits for k with its row found %d, want none: the step has not been entered", found)
	}

	mustTake(t, "a person's approval", applyFacts(t, pool, engine)("review-in-the-wait", intake.PullRequestReview{Repo: "sjawhar/legion",
		Number: 44, ID: 1, State: "approved", CommitID: "head-b", Author: "a-writer", AuthorCanWrite: true,
		Body: "Approved on the owner's account.", SubmittedAt: stepClock.Add(time.Hour)}))
	assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitAgent)
	assertRow("during the wait", 0)

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertWaits(t, tasks, "b", stepPlace(2), record.StepWaitNone)
	assertRow("in the round the hand-on started", 2)
}

func TestAReviewAppReviewOfTheRoundBeforeDecidesNoLaterRoundWhileALaterStepWaitsForItsAgent(t *testing.T) {
	t.Parallel()
	raised := stepClock.Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		entry int64
	}{
		{name: "a record that names the entry", entry: 1},
		{name: "a record that names no entry"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine, _ := waitEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedKeyed(t, pool, root.Key, root.Generation,
				keyedTask{id: "a", steps: []string{"implementer:k"}, state: record.TaskRunning, place: stepPlace(1)},
				keyedTask{id: "b", steps: []string{"implementer", "reviewer:r", "tester:k"}, state: record.TaskRunning, place: stepPlace(2)},
				keyedTask{id: "z", steps: []string{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
			seedTaskPRs(t, pool, root.Key, "b")
			reviewer := agentClaim(t, root.Key, "r")
			review := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 44, ID: 1, State: "approved", CommitID: "head-b",
				Author: testReviewApp, Body: "ship it", Submitted: submittedAt(reviewer, "head-b", tc.entry), SubmittedAt: raised.Add(time.Minute)}
			seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 2,
				HandoffRecord: "review-b", HandoffVersion: 1, Summary: "reviewed"})
			seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, reviewer,
				record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Task: b. Phase: reviewing. Pull request: #44."}, raised, true)
			seedClaimSession(t, pool, reviewer, "ses-reviewer")
			assertRow := func(when string, entry int64) {
				t.Helper()
				row, _ := record.StepRowOf(issuePhases(t, pool, root.Key), claim.RoleReviewer, "b", 2)
				switch run := roleEntryRuns(t, pool, root.Key, claim.RoleReviewer)[rowStep{"b", 2}]; {
				case run.Entry.Entry != entry:
					t.Fatalf("b's reviewer's run %s stands at entry %d, want %d", when, run.Entry.Entry, entry)
				case row.Decision != nil:
					t.Fatalf("b's reviewer's row %s holds %+v, want no decision and no refusal: a review of the round before decides nothing of this round",
						when, *row.Decision)
				}
			}
			assertSeen := func(when string) {
				t.Helper()
				got := pullRequestsOf(t, pool, root.Key)[44].ReviewSeen
				if got.ID != review.ID || !got.SubmittedAt.Equal(review.SubmittedAt) {
					t.Fatalf("b's pull request %s has seen %+v, want the review %d of %s: a review of the round before is recorded as the newest deciding review, so that no round after the wait takes it",
						when, got, review.ID, review.SubmittedAt)
				}
			}

			taskMoves(t, pool, engine, root.Key, "b", TriggerReviewApproved, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(3), record.StepWaitAgent)

			mustTake(t, tc.name, applyFacts(t, pool, engine)("review-in-the-wait", review))
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(3), record.StepWaitAgent)
			assertRow("during the wait", 1)
			assertSeen("during the wait")

			taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
			assertWaits(t, tasks, "b", stepPlace(3), record.StepWaitNone)
			taskMoves(t, pool, engine, root.Key, "b", TriggerTesterFailed, "")
			taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
			assertWaits(t, tasksOf(t, pool, engine, root.Key), "b", stepPlace(2), record.StepWaitNone)
			assertRow("in round 2", 2)
		})
	}
}
