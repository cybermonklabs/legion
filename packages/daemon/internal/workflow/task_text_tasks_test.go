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

// The texts of task a in the tests of this file: the one its first step is told (seedTasks), and
// the one a later version gives it.
const (
	aWas = "Do a."
	aNow = "Do a. Write its manual too."
)

// twoRunning starts the plan of root, standing at admitted with its admission slot, of three
// tasks, each step its own agent's: a, `implementer reviewer`, and b, `planner implementer:b`,
// need nothing, and c, `tester`, needs both, so c is the task that merges. The first step starts a
// at its implementer's step and b at its planner's, each told its own text, "Do a." and "Do b.",
// and c waits. Each step keeps a phases row of its own, so a's implementer and b's planner each
// have the row their start raised (heldTaskOf reads it on its task's scope).
func twoRunning(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"planner", "implementer:b"}, agents: []claim.Agent{"planner", "impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
}

// twoTasks is a version of the plan twoRunning writes: a with aText, b with bText and bSteps (its
// steps as words), and c with cText.
func twoTasks(t *testing.T, root record.Issue, version int, aText, bText string, bSteps []string, cText string) intake.PlanGiven {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(bSteps, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", bSteps, err)
	}
	return laterVersion(t, root.Key, root.Generation, version,
		plan.Task{ID: "a", Text: aText, Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}}},
		plan.Task{ID: "b", Text: bText, Steps: steps},
		plan.Task{ID: "c", Text: cText, Needs: []string{"a", "b"}, Steps: []plan.Step{{Role: "tester"}}})
}

// bSteps are b's steps as twoRunning writes them.
var bSteps = []string{"planner", "implementer:b"}

// retextA applies version of the plan twoRunning writes that changes only a's text, to aNow, while
// a and b run, and fails unless Legion takes it.
func retextA(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, version int) {
	t.Helper()
	mustTake(t, "the version that changes a's text alone", applyFacts(t, pool, engine)("version-a-text",
		twoTasks(t, root, version, aNow, "Do b.", bSteps, "Do c.")))
}

// holdsText fails unless task holds want as the text of its task's block, a line of its own inside
// the owner's fence, and holds no line other.
func holdsText(t *testing.T, who, task, want, other string) {
	t.Helper()
	if !strings.Contains(task, "\n"+want+"\n") || strings.Contains(task, "\n"+other+"\n") {
		t.Fatalf("the %s's task = %q,\nwant it to hold the text %q and not %q", who, task, want, other)
	}
}

// heldTaskOf is the task role's agent was given at the start of its step of task, of key's plan,
// and holds until its send: the stored start task (record.RunEntry.Task) of the run of role's
// step where task stands, read on task's own scope (onTask, Engine.entryRunOn). Each step a role
// runs keeps a run of its own, and the task that stands where the issue stands, whose scope
// Engine.phaseRow reads, need not be task: while a and b run (twoRunning), the issue stands in b's
// planning, so the implementer's run read there is the run of b's second step, which no start has
// raised. A send passes the held task through the send-time read of a held task (SentTask) as
// every held task does.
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

// sentAt is held, the task role's agent was given at its step's start, as its send gives it on the
// plan in force of key now (SentTask), for the plan task that start named: the plan task of the
// role's newest queued start whose task is held (record.SuperviseRequest.PlanTask), which the
// daemon carries onto the claim's pending task (supervise.Delivery.PlanTask) for its send.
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

// Check v-text-change, the half of a plan of several tasks. Tasks a and b both run, each at a step
// of its own agent, and c, which needs both, waits (twoRunning). A version that changes only a's
// text is taken: a goes on at its step on its steps with its counts, and only its text is the
// version's; b and c stand as they stood, b with its text and steps; the issue does not move; no
// step of a or b ends or starts, the one row queued is the run's plan node, so no agent is sent
// anything, and the stored start task of each running step is as its start wrote it. The version
// records the grammar of the text b and c hold, which twoRunning's plan rows leave unknown: false,
// as their text holds no dollar. The log of the version names a as a task whose text alone it
// changed. a's next step's task then holds the new text, and b's next step's task holds b's own
// text and none of a's.
//
// The fault it catches is a refusal of a change of a running task's text while another task runs
// (its control: compareVersion refusing every change of a running task, under which the version is
// refused naming a), and a version that ends, starts or tells a step of either task.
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
		if task.Math == nil || *task.Math {
			t.Fatalf("task %s after version 2 = %+v, want its grammar known and false: the version records the grammar of the text it holds", id, task)
		}
		task.PlanVersion, task.Math = was[id].PlanVersion, was[id].Math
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

// tasksIn is each task of stored by its id.
func tasksIn(stored *record.StoredPlan) map[string]record.PlanTask {
	tasks := make(map[string]record.PlanTask, len(stored.Tasks))
	for _, task := range stored.Tasks {
		tasks[task.Task] = task
	}
	return tasks
}

// The new text of one of two running tasks reaches that task's next step: while a and b run
// (twoRunning), a version changes only a's text, and a's implementation then moves a to its review,
// whose reviewer is told the new text and not the old.
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the reviewer is told "Do a.").
func TestTheNewTextOfOneOfTwoTasksReachesItsNextStep(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	retextA(t, pool, engine, root, 2)

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	assertTask(t, tasksOf(t, pool, engine, root.Key), "a", record.TaskRunning, stepPlace(2))
	holdsText(t, "reviewer of a", lastStart(t, pool, root.Key, claim.RoleReviewer), aNow, aWas)
}

// The new text of one of two running tasks reaches the retry of that task's failed claim: while a
// and b run (twoRunning), a version changes only a's text; the claim of a's implementer then fails,
// which holds a at its step and leaves b running, and the operator's retry of that claim releases a
// and starts its implementer again, told the new text and not the old.
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the retry is told "Do a.").
func TestTheNewTextOfOneOfTwoTasksReachesTheRetryOfItsFailedClaim(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	twoRunning(t, pool, engine, root)
	retextA(t, pool, engine, root, 2)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the failure of a's implementer", apply("implementer-failed", failedClaimOf(t, root.Key, claim.RoleImplementer, "implementer")))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertHeld(t, tasks, "a", stepPlace(1), "")
	assertRuns(t, tasks, "b", stepPlace(1))

	mustTake(t, "the operator's retry of a's implementer", apply("retry-implementer",
		intake.RetryOrEscalate{Issue: root.Key, Decision: intake.RetryDecision, Claim: agentClaim(t, root.Key, "implementer"), Reason: "try a again"}))

	assertRuns(t, tasksOf(t, pool, engine, root.Key), "a", stepPlace(1))
	starts := startsIn(t, pool, root.Key, claim.RoleImplementer, phase.Implementing)
	at := slices.IndexFunc(starts, func(start record.SuperviseRequest) bool { return start.ResendEntry })
	if at < 0 {
		t.Fatalf("the implementer's starts of %s in implementing = %+v, want the retry's", root.Key, starts)
	}
	holdsText(t, "retried implementer of a", starts[at].Task, aNow, aWas)
}

// The new text of one of two running tasks reaches a resume of that task's claim: while a and b run
// (twoRunning), a version changes only a's text, and the resume task of a's implementer, the one
// place every resume the engine sends is composed (ResumeTask), holds the new text and not the old,
// while b's planner's resume holds b's own text.
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the resume holds "Do a.").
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

// The new text of one of two running tasks reaches a fresh agent after a lost session: while a and
// b run (twoRunning), a version changes only a's text. The session of a's implementer is lost, and
// the relaunch sends the fresh agent the task its claim holds, its start's task, which still holds
// the old text as its start wrote it: the send-time read of a held task (SentTask, the daemon's
// supervise.Deps.TaskText) gives it the new text of a and nothing of b's, and leaves the daemon's
// lines of a's step as they were. The relaunch's own path is tested through the whole daemon for a
// plan of one task (internal/daemon's running_task_text_test.go, the fresh implementer).
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the fresh agent is sent "Do a.").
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

// The send of a held task reads which task it is of from the plan task its start recorded
// (SentTask), never from its text, which holds the issue's Dispatch title, words a person wrote.
// LEGION-208's title holds the words the lines of a step's task name task b with: ". Issue:
// LEGION-208. Phase: planning. Task: b.". While a and b run (twoRunning), a version changes only
// a's text, and the send of the task a's implementer holds gives it a's new text and no text of b.
//
// The fault it catches is a send that reads its task off the held task's text (its control:
// SentTask taking the first ` Task: <id>.` after the first place the continue line's ending
// stands, which is inside the title, under which a's implementer is sent "Do b.").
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

// The new text of one of two running tasks reaches the move back of that task: while b runs at its
// planner's step (twoRunning), a's implementation moves a to its review, a version changes only a's
// text, and the review's request for changes takes a back to its implementer, which is told the new
// text and not the old.
//
// The fault it catches is a later start that reads the text of the version its task started with
// (its control: the version keeping the stored text of a running task whose text alone it changes,
// under which the implementer is told "Do a." again).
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

// A version that changes the text of one running task and the steps of another is refused whole
// and writes nothing: while a and b run (twoRunning), a version that changes a's text and adds a
// review to b's steps is refused with the one reason of b, and the plan, its versions, the issue
// and the outbox stand as they stood, so the task a's implementer holds is sent with a's old text.
//
// The fault it catches is a refusal that writes part of the version (its control: planGiven writing
// a's new text before it refuses the change of b's steps, under which a holds "Do a. Write its
// manual too." after the refusal).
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

// A delivery queued for one task before a version, and sent after it, holds the text its step was
// composed with: while a and b run (twoRunning), a's implementer holds the task of a's step, its
// start's task, composed with a's text "Do a.". A version that changes the text of b, which runs,
// and of c, which waits, and leaves a's, is taken; the send of a's held task after it (SentTask,
// the daemon's supervise.Deps.TaskText) is that task as it was composed, whole, with no text of b
// or of c.
//
// The fault it catches is a send that makes the held task's text again from the newest version
// without reading which task the held task names (its control: SentTask taking the text of the
// newest version's task that merges, c, as the plan's one task was read, under which a's task is
// sent holding "Do c. Test both.").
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
