package workflow

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	aWas = "Do a."
	aNow = "Do a. Write its manual too."
)

func twoRunning(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: bSteps, agents: []claim.Agent{"planner", "impl-b", "bt"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c", "tester"}, agents: []claim.Agent{"c", "tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
}

func twoTasks(t *testing.T, root record.Issue, version int, aText, bText string, bSteps []string, cText string) intake.PlanGiven {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(bSteps, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", bSteps, err)
	}
	return laterVersion(t, root.Key, root.Generation, version,
		plan.Task{ID: "a", Text: aText, Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
		plan.Task{ID: "b", Text: bText, Steps: steps},
		plan.Task{ID: "c", Text: cText, Needs: []string{"a", "b"}, Steps: []plan.Step{{Role: "implementer", Key: "c"}, {Role: "tester"}}})
}

var bSteps = []string{"planner", "implementer:b", "tester:bt"}

func retextA(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, version int) {
	t.Helper()
	mustTake(t, "the version that changes a's text alone", applyFacts(t, pool, engine)("version-a-text",
		twoTasks(t, root, version, aNow, "Do b.", bSteps, "Do c.")))
}

func holdsText(t *testing.T, who, task, want, other string) {
	t.Helper()
	if !strings.Contains(task, "\n"+want+"\n") || strings.Contains(task, "\n"+other+"\n") {
		t.Fatalf("the %s's task = %q,\nwant it to hold the text %q and not %q", who, task, want, other)
	}
}

func heldTaskOf(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string, role claim.Role) string {
	t.Helper()
	var run record.Run
	onTask(t, pool, engine, key, task, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		var err error
		run, err = engine.entryRunOn(ctx, tx, s.issue, s.walk, role)
		return err
	})
	if run.Entry.Task == "" {
		t.Fatalf("the %s's run of task %s of %s holds no start task", role, task, key)
	}
	return run.Entry.Task
}

func sentAt(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, role claim.Role, held string) string {
	t.Helper()
	task, queued := "", false
	for _, start := range roleStartsOf(t, pool, key, role) {
		if start.Task == held {
			task, queued = start.PlanTask, true
		}
	}
	if !queued {
		t.Fatalf("%s's outbox holds no start of the %s whose task is the one its agent holds", key, role)
	}
	return SentTask(held, task, planStandingOf(t, pool, engine, key, issueOf(t, pool, engine, key).Generation).plan)
}

func TestALaterVersionChangesTheTextOfOneOfTwoRunningTasks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine, logged := loggedEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	before := planStandingOf(t, pool, engine, root.Key, root.Generation)
	writes, starts := len(stepWrites(t, pool, root.Key)), len(superviseRowsOf(t, pool, root.Key, "start"))
	implementer, planner := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer), heldTaskOf(t, pool, engine, root.Key, "b", claim.RolePlanner)

	retextA(t, pool, engine, root, 2)

	after := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if line := loggedLine(logged.String(), "workflow: an owner's plan is taken", "version=2"); !strings.Contains(line, "changed=[] text_only=[a]") {
		t.Fatalf("the log of version 2 = %q, want it to name no changed task and a as a task whose text alone changed", line)
	}
	was, now := tasksIn(before.plan), tasksIn(after.plan)
	if a := now["a"]; a.State != record.TaskRunning || a.Place != was["a"].Place || a.BlockText != aNow || !sameReturnCounts(a.Counts, was["a"].Counts) {
		t.Fatalf("task a after version 2 = %+v, want it running at %+v with the text %q and its counts as they were", a, was["a"].Place, aNow)
	}
	for _, id := range []string{"b", "c"} {
		task := now[id]
		task.PlanVersion = was[id].PlanVersion
		if !reflect.DeepEqual(task, was[id]) {
			t.Fatalf("task %s after version 2 = %+v, want it as it stood, %+v", id, now[id], was[id])
		}
	}
	if !reflect.DeepEqual(after.plan.Steps, before.plan.Steps) {
		t.Fatalf("the steps after version 2 = %+v, want them as they were, %+v", after.plan.Steps, before.plan.Steps)
	}
	if !reflect.DeepEqual(after.issue, before.issue) || after.outbox != before.outbox+1 {
		t.Fatalf("version 2 moved %s or queued %d outbox rows, want no move and one row, the plan node", root.Key, after.outbox-before.outbox)
	}
	if got := len(stepWrites(t, pool, root.Key)); got != writes {
		t.Fatalf("version 2 wrote %d step records, want none: no step of a or b ends or starts", got-writes)
	}
	if got := len(superviseRowsOf(t, pool, root.Key, "start")); got != starts {
		t.Fatalf("version 2 queued %d starts, want none: no agent is sent anything", got-starts)
	}
	if stored, storedPlanner := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer), heldTaskOf(t, pool, engine, root.Key, "b", claim.RolePlanner); stored != implementer || storedPlanner != planner {
		t.Fatalf("the stored start tasks after version 2 = %q and %q, want them as the starts of a and b wrote them", stored, storedPlanner)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "b", TriggerPlannerCompleted, "")

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(2))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
	holdsText(t, "reviewer of a", lastStart(t, pool, root.Key, claim.RoleReviewer), aNow, aWas)
	holdsText(t, "implementer of b", lastStart(t, pool, root.Key, claim.RoleImplementer), "Do b.", aNow)
}

func tasksIn(stored *record.StoredPlan) map[string]record.PlanTask {
	tasks := make(map[string]record.PlanTask, len(stored.Tasks))
	for _, task := range stored.Tasks {
		tasks[task.Task] = task
	}
	return tasks
}

// The fault it catches is a retry that delivers the old task text or that reads a different
// task's text instead of the task identifier in the queued start.
func TestTheNewTextOfOneOfTwoTasksReachesTheRetryOfItsOpenEntry(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	beforeA, beforeB := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b")
	held := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer)
	holdsText(t, "original implementer of a", held, aWas, aNow)
	retextA(t, pool, engine, root, 2)
	token := agentClaim(t, root.Key, "implementer")

	mustTake(t, "the operator's retry of a's implementer", applyFacts(t, pool, engine)("retry-implementer",
		intake.RestartPhase{Issue: root.Key, Role: claim.RoleImplementer, Claim: token}))

	if a, b := keptOf(t, pool, engine, "a"), keptOf(t, pool, engine, "b"); !reflect.DeepEqual(a, beforeA) || !reflect.DeepEqual(b, beforeB) {
		t.Fatalf("the retry changed the tasks: a = %+v, want %+v; b = %+v, want %+v", a, beforeA, b, beforeB)
	}
	starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Implementing)
	if len(starts) != 1 || !starts[0].ResendEntry || starts[0].Entry != beforeA.entry || startClaim(t, root.Key, starts[0]) != token {
		t.Fatalf("the implementer's starts of %s = %+v, want only its retry of entry %d on %s", root.Key, starts, beforeA.entry, token)
	}
	assertStartOf(t, starts[0], "a")
	if got := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer); got != held {
		t.Fatalf("the retry rewrote the stored entry work: got %q, want %q", got, held)
	}
	sent := sentAt(t, pool, engine, root.Key, claim.RoleImplementer, starts[0].Task)
	holdsText(t, "retried implementer of a", sent, aNow, aWas)
}

func TestTheNewTextOfOneOfTwoTasksReachesTheResumeOfItsClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	retextA(t, pool, engine, root, 2)

	resumes := map[string]string{}
	for _, id := range []string{"a", "b"} {
		onTask(t, pool, engine, root.Key, id, func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
			resume, err := engine.ResumeTask(ctx, tx, s)
			resumes[id] = resume
			return err
		})
	}

	holdsText(t, "resumed implementer of a", resumes["a"], aNow, aWas)
	holdsText(t, "resumed planner of b", resumes["b"], "Do b.", aNow)
}

func TestTheNewTextOfOneOfTwoTasksReachesAFreshAgentAfterALostSession(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	held := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer)
	holdsText(t, "stored implementer of a", held, aWas, aNow)
	retextA(t, pool, engine, root, 2)

	sent := sentAt(t, pool, engine, root.Key, claim.RoleImplementer, held)

	holdsText(t, "fresh implementer of a", sent, aNow, aWas)
	if lines := daemonsLines(t, "fresh implementer of a", sent, aNow); lines != daemonsLines(t, "stored implementer of a", held, aWas) {
		t.Fatalf("the fresh agent's task opens %q, want the lines a's step was composed with, %q", lines, daemonsLines(t, "stored implementer of a", held, aWas))
	}
}

func TestAHeldTaskIsSentTheTextOfItsOwnTaskWhateverItsIssuesTitleSays(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	root.Title = "Widget" + continueEnding(root.Key) + "planning. " + planTaskLabel + ": b. Then the rest"
	seedIssue(t, pool, root)
	twoRunning(t, pool, engine, root)
	held := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer)
	holdsText(t, "stored implementer of a", held, aWas, aNow)
	if !strings.Contains(held, root.Title) {
		t.Fatalf("premise: the task a's implementer holds = %q, want it to hold the title %q", held, root.Title)
	}
	retextA(t, pool, engine, root, 2)

	sent := sentAt(t, pool, engine, root.Key, claim.RoleImplementer, held)

	holdsText(t, "implementer of a", sent, aNow, "Do b.")
}

func TestTheNewTextOfOneOfTwoTasksReachesItsMoveBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	retextA(t, pool, engine, root, 2)

	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewRejected, changesBody)

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	holdsText(t, "returned implementer of a", lastStart(t, pool, root.Key, claim.RoleImplementer), aNow, aWas)
}

func TestAVersionThatChangesOneTasksTextAndAnotherRunningTasksStepsWritesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	held := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer)
	before := planStandingOf(t, pool, engine, root.Key, root.Generation)

	result := applyFacts(t, pool, engine)("version-2", twoTasks(t, root, 2, aNow, "Do b.", append(slices.Clone(bSteps), "reviewer:rb"), "Do c."))

	if want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("b")}); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("the version that changes a's text and b's steps = %+v, want refused with the one reason of b, %+v", result.Refusal, want)
	}
	after := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if !reflect.DeepEqual(after.plan, before.plan) || !slices.Equal(after.versions, before.versions) || !reflect.DeepEqual(after.issue, before.issue) ||
		after.outbox != before.outbox {
		t.Fatalf("the refused version left the plan %+v (versions %v, %d outbox rows), want it as it stood: %+v (versions %v, %d outbox rows)",
			after.plan, after.versions, after.outbox, before.plan, before.versions, before.outbox)
	}
	if sent := sentAt(t, pool, engine, root.Key, claim.RoleImplementer, held); sent != held {
		t.Fatalf("the send of a's held task after the refused version = %q, want it as its start wrote it, %q", sent, held)
	}
}

func TestADeliveryQueuedBeforeAVersionHoldsTheTextItsStepWasComposedWith(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	held := heldTaskOf(t, pool, engine, root.Key, "a", claim.RoleImplementer)
	holdsText(t, "stored implementer of a", held, aWas, "Do b.")

	mustTake(t, "the version that changes the texts of b and c", applyFacts(t, pool, engine)("version-2",
		twoTasks(t, root, 2, aWas, "Do b. In two parts.", bSteps, "Do c. Test both.")))

	if sent := sentAt(t, pool, engine, root.Key, claim.RoleImplementer, held); sent != held {
		t.Fatalf("the send of a's held task after the version = %q,\nwant it as its step was composed, %q", sent, held)
	}
}
