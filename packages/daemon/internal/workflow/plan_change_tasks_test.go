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

// The owner's stop of one task of a plan of several stops that task alone, and the other task
// goes on: tasks a, `implementer:a tester:a`, and b, `implementer reviewer`, need nothing, and c,
// which needs both, waits, so c is the task that merges.
// The first step starts a and b, each under its own agent, so the implementer's phases row runs
// b's step, whose entry came after a's, and names the claim of neither agent, since no completion
// wrote one. The owner stops a: a stands stopped at its step with its owner's reason, the record
// of a's step ends stopped, and the process of a's agent impl-a is stopped with its session kept
// (one step_stop, under impl-a's claim, and no suspend). b
// runs on at its step, the issue stands in implementing with no hold, and the owner is told that c
// needs a and waits. b's implementation then passes, on b's own pull request on the branch its
// first start gave it (a took the issue's): b moves to its review, whose reviewer starts, and the
// issue stands in reviewing, where b runs. A later version that changes a's text starts a again
// at its first step, under impl-a's claim, its pass raised and its stop's reason gone, and leaves
// b as it stood: no row of b changes and no agent of b starts. No delivery runs here, so each start
// stays queued until a later start of its task takes its place (record.Postgres.EnqueueStart): b's
// review's start takes b's first start's, and a's start again takes a's first start's, so a's
// start again is read as the one start the version queues (startsSince).
//
// The fault it catches is a stop that halts every task of the issue (its control: the stop of a
// task holding the whole issue, as the stop of a plan of one task does, so b stops too), and a
// stop that stops the claim the role's phases row names, the implementer's own, rather than the
// stopped task's own agent.
func TestAStoppedTaskLeavesTheOtherTasksRunning(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "tester:a"}, agents: []claim.Agent{"impl-a", "impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	firsts := []claim.Token{agentClaim(t, root.Key, "impl-a"), agentClaim(t, root.Key, "impl-b")}
	if got := startClaims(t, pool, root.Key, claim.RoleImplementer); !slices.Equal(got, firsts) {
		t.Fatalf("the implementer's starts of %s after the first step name the claims %v, want %v: a's and b's first starts", root.Key, got, firsts)
	}
	apply := applyFacts(t, pool, engine)
	written := len(stepWrites(t, pool, root.Key))

	stop := ownersStop(t, root, "a")
	mustTake(t, "the owner's stop of a", apply("stop-a", stop))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
	if got := tasks["a"].StoppedReason; got != stopsBy {
		t.Fatalf("task a is stopped for %q, want %q", got, stopsBy)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after a's stop stands in %s (hold %+v), want implementing, where b runs, and no hold", root.Key, issue.Phase, issue.Hold)
	}
	if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != claim.RoleImplementer ||
		stops[0].Claim != agentClaim(t, root.Key, "impl-a") || stops[0].Reason != stopsBy {
		t.Fatalf("the step stops of %s = %+v, want the one of a's agent impl-a, naming why", root.Key, stops)
	}
	if suspends := superviseRowsOf(t, pool, root.Key, "suspend"); len(suspends) != 0 {
		t.Fatalf("the stop wrote the suspends %+v, want none: the stopped agent keeps its session", suspends)
	}
	var ends []record.StepRecord
	for _, write := range stepWrites(t, pool, root.Key)[written:] {
		if isEnd(write) {
			ends = append(ends, write)
		}
	}
	if len(ends) != 1 || ends[0].Task != "a" || ends[0].Role != "implementer" || resultOf(ends[0]) != "stopped" {
		t.Fatalf("the step ends the stop wrote on %s = %+v, want the one of a's step, stopped", root.Key, ends)
	}
	notices := noticesOf(t, pool, root.Key, "task-stopped")
	if len(notices) != 1 || notices[0].Role != claim.RoleImplementer || notices[0].Phase != phase.Implementing ||
		!strings.HasSuffix(notices[0].Reason, ". Task c needs it and waits; each other task goes on.") {
		t.Fatalf("the task-stopped notices of %s = %+v, want the one of a's stop naming c, which waits on it", root.Key, notices)
	}

	seedTaskPRs(t, pool, root.Key, "b")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after b's implementation passed stands in %s (hold %+v), want reviewing, where b runs, and no hold", root.Key, issue.Phase, issue.Hold)
	}
	reviews := startClaims(t, pool, root.Key, claim.RoleReviewer)
	if want := []claim.Token{agentClaim(t, root.Key, "reviewer")}; !slices.Equal(reviews, want) {
		t.Fatalf("the reviewer's starts of %s name the claims %v, want %v: the one of b's review", root.Key, reviews, want)
	}
	b, mark := tasks["b"], lastOutboxID(t, pool)

	bBlock := plan.Task{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer", Key: "b"}, {Role: "reviewer"}}}
	aBlock := keyed(t, "a", " Again.", []string{"implementer:a", "tester:a"})
	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, aBlock, bBlock, block("c", "", "a", "b"))))

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	if a := tasks["a"]; a.Counts.Pass != 1 || a.StoppedReason != "" {
		t.Fatalf("task a after version 2 counts pass %d and is stopped for %q, want pass 1 and no stop's reason", a.Counts.Pass, a.StoppedReason)
	}
	after := tasks["b"]
	after.PlanVersion = b.PlanVersion
	if !reflect.DeepEqual(after, b) {
		t.Fatalf("task b after version 2 is %+v, want it as it stood, %+v", after, b)
	}
	if starts := startsSince(t, pool, root.Key, mark); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		starts[0].Claim != agentClaim(t, root.Key, "impl-a") || starts[0].PlanTask != "a" {
		t.Fatalf("version 2 queued the starts %+v on %s, want the one of a's first step, under a's agent impl-a's claim, and none of b's", starts, root.Key)
	}
	if got := startClaims(t, pool, root.Key, claim.RoleReviewer); !slices.Equal(got, reviews) {
		t.Fatalf("the reviewer's starts of %s after version 2 name the claims %v, want %v: no agent of b starts", root.Key, got, reviews)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after version 2 stands in %s (hold %+v), want implementing, where a runs again, and no hold", root.Key, issue.Phase, issue.Hold)
	}
}

// startsSince is every start of key's outbox newer than mark (lastOutboxID), oldest first: the
// starts a write after mark queued. A start written over its task's start that no delivery ran is
// among them, since it is a row of its own (record.Postgres.EnqueueStart), while the starts of its
// role (roleStartsOf) name its agent no more often than before.
func startsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, request := range supervisesSince(t, pool, key, mark) {
		if request.Op == "start" {
			starts = append(starts, request)
		}
	}
	return starts
}

// seedAToE writes the plan of root, standing at admitted with its admission slot: tasks a to e of
// one step each, each step its own agent's, but c, whose implementer is followed by its own tester,
// which attests it, where c needs b, d needs a and c, and e needs d, so e is the task that merges,
// each waiting. Its first step then starts a and b.
func seedAToE(t *testing.T, pool *pgxpool.Pool, root record.Issue) {
	t.Helper()
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c", "tester:c"}, agents: []claim.Agent{"impl-c", "impl-c"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"d"}, state: record.TaskWaiting})
}

// A stop holds only the tasks that need the stopped task: tasks a to e, each step its own agent's,
// of one step each but c, which has its own tester after its implementer, where c needs b, d needs
// a and c, and e needs d, so e is the task that merges (seedAToE). The first step starts a and b, and b's implementation, on b's own pull request,
// leaves b done and starts c. The owner's stop of c while a runs stops c and the step of c's
// agent, a goes on, d and e, which need c, stay waiting, and the issue is not held, since a runs.
// The owner is told the stop, and which tasks wait on it: `Tasks d, e need it and wait; each other
// task goes on.` Once a is done, on its own pull request on legion/LEGION-208.a, nothing
// runs, and the issue is held from c's phase for the stopped task.
//
// The fault it catches is a stop that halts every task of the issue (its control: the stop of a
// task of a plan of several holding the issue, as a plan of one task's stop does, which leaves the
// issue held while a runs).
func TestAStoppedTaskHoldsOnlyTheTasksThatNeedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAToE(t, pool, root)
	firstStep(t, pool, engine, root.Key)
	seedTaskPRs(t, pool, root.Key, "b", "a")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	stop := ownersStop(t, root, "c")
	mustTake(t, "the owner's stop of c", applyFacts(t, pool, engine)("stop-c", stop))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "c", record.TaskStopped, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "e", record.TaskWaiting, record.TaskPlace{})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after c's stop stands in %s (hold %+v), want implementing, where a runs, and no hold", root.Key, issue.Phase, issue.Hold)
	}
	if stops := superviseRowsOf(t, pool, root.Key, "step_stop"); len(stops) != 1 || stops[0].Role != claim.RoleImplementer ||
		stops[0].Claim != agentClaim(t, root.Key, "impl-c") {
		t.Fatalf("the step stops of %s = %+v, want the one of c's agent impl-c", root.Key, stops)
	}
	notices := noticesOf(t, pool, root.Key, "task-stopped")
	if len(notices) != 1 || !strings.HasSuffix(notices[0].Reason, ". Tasks d, e need it and wait; each other task goes on.") ||
		!strings.HasPrefix(notices[0].Reason, "task c of LEGION-208 was stopped by its owner") || notices[0].Role != claim.RoleImplementer {
		t.Fatalf("the task-stopped notices of %s = %+v, want the one of c's stop naming d and e, which wait on it", root.Key, notices)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil || issue.Hold.From != phase.Implementing ||
		issue.Hold.Reason != record.HoldTaskStopped {
		t.Fatalf("%s once a is done stands in %s (hold %+v), want held from implementing, c's phase, for the stopped task", root.Key, issue.Phase, issue.Hold)
	}
}

// keyed is the plan_task block of task id as a version gives it: "Do <id>." with text added, its
// steps as words, `role` or `role:key`, and needs.
func keyed(t *testing.T, id, text string, words []string, needs ...string) plan.Task {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", words, err)
	}
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: steps}
}

// stepWords is the stored steps of task of key's plan at its generation, each `role:key`.
func stepWords(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) []string {
	t.Helper()
	stored := planStandingOf(t, pool, engine, key, issueOf(t, pool, engine, key).Generation).plan
	var words []string
	for _, step := range stored.Steps[task] {
		words = append(words, step.Role+":"+step.AgentKey)
	}
	return words
}

// A later version adds, changes and removes tasks by the state of each. Of tasks a (`implementer
// reviewer`, running at its implementer's step), g (`implementer`, needing a), k (`tester`,
// needing a) and z (`implementer tester`, needing g and k, the task that merges), each step its
// own agent's, version 2 adds f (`implementer tester`, needing nothing, which z now needs in place
// of k), changes g's steps to `implementer reviewer` and removes k, neither of which has started:
// Legion takes it, f runs in the same transaction, g waits
// with its two steps, and k is gone, never started. Version 3 changes the steps of the running a
// and is refused with the one reason that names a, and a keeps the steps it started with: its
// implementation passes, on stepRoot's #42 on the issue's branch, which a holds, and its review
// approved, a is done at step 2, its last. g, whose need is done, starts on a branch of its own and
// runs its changed steps, its implementation, on g's own pull request, moving it to its new review
// under its own reviewer; no tester ever starts.
//
// The fault it catches is a version that changes what runs, or that loses a task it adds or
// changes (its control: version 3 changing only the waiting g again, which Legion takes, so the
// assertion of the refusal fails).
func TestALaterVersionAddsChangesAndRemovesTasks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a", "reviewer:ar"}, agents: []claim.Agent{"impl-a", "rev-x"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "g", steps: []string{"implementer:g"}, agents: []claim.Agent{"impl-b"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "k", steps: []string{"tester:k"}, agents: []claim.Agent{"test-c"}, needs: []string{"a"}, state: record.TaskWaiting},
		planTask{id: "z", steps: []string{"implementer:z", "tester:zt"}, agents: []claim.Agent{"impl-c", "test-z"}, needs: []string{"g", "k"}, state: record.TaskWaiting})
	apply := applyFacts(t, pool, engine)
	aBlock := keyed(t, "a", "", []string{"implementer:a", "reviewer:ar"})
	fBlock := keyed(t, "f", "", []string{"implementer:f", "tester:f"})
	gChanged := keyed(t, "g", "", []string{"implementer:g", "reviewer:gr"}, "a")
	zBlock := keyed(t, "z", "", []string{"implementer:z", "tester:zt"}, "f", "g")

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, aBlock, fBlock, gChanged, zBlock)))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "f", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "g", record.TaskWaiting, record.TaskPlace{})
	assertTask(t, tasks, "z", record.TaskWaiting, record.TaskPlace{})
	if _, ok := tasks["k"]; ok {
		t.Fatalf("the plan of %s holds k after version 2 removed it", root.Key)
	}
	if got := stepWords(t, pool, engine, root.Key, "g"); !slices.Equal(got, []string{"implementer:g", "reviewer:gr"}) {
		t.Fatalf("task g's steps after version 2 = %v, want implementer:g reviewer:gr", got)
	}

	result := apply("version-3", laterVersion(t, root.Key, root.Generation, 3,
		keyed(t, "a", "", []string{"implementer:a", "tester:at"}), fBlock, gChanged, zBlock))

	if want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")}); !reflect.DeepEqual(result.Refusal, want) {
		t.Fatalf("version 3, which changes the steps of the running a, = %+v, want refused with the one reason of a, %+v", result.Refusal, want)
	}
	if got := stepWords(t, pool, engine, root.Key, "a"); !slices.Equal(got, []string{"implementer:a", "reviewer:ar"}) {
		t.Fatalf("task a's steps after version 3 was refused = %v, want the steps it started with", got)
	}

	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	taskMoves(t, pool, engine, root.Key, "a", TriggerReviewApproved, "")
	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, stepPlace(2))
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(1))
	seedTaskPRs(t, pool, root.Key, "g")
	taskMoves(t, pool, engine, root.Key, "g", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "g", record.TaskRunning, stepPlace(2))
	if _, ok := tasks["k"]; ok {
		t.Fatalf("the plan of %s holds k once a is done", root.Key)
	}
	want := []claim.Token{agentClaim(t, root.Key, "rev-x"), agentClaim(t, root.Key, "reviewer")}
	if got := startClaims(t, pool, root.Key, claim.RoleReviewer); !slices.Equal(got, want) {
		t.Fatalf("the reviewer's starts of %s name the claims %v, want %v: a's review, then g's on its changed steps", root.Key, got, want)
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 0 {
		t.Fatalf("the tester's starts of %s = %+v, want none: k never started", root.Key, starts)
	}
}

func TestALaterVersionKeepsALegacyTaskMergeWhileItRuns(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	key, gen := root.Key, root.Generation
	// The old release stored both explicit opt-outs as omission.
	seedTasks(t, pool, key, gen,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, needs: []string{"c"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, merges: true, state: record.TaskRunning, place: stepPlace(1)})
	a := keyed(t, "a", "", []string{"implementer:a"})
	b := keyed(t, "b", "", []string{"implementer:b"}, "c")
	c := keyed(t, "c", "", []string{"implementer:c"})
	a.SkipsMerge, b.SkipsMerge, c.Merges = true, true, true
	first := laterVersion(t, key, gen, 1, a, b, c).Plan

	c.Text += " Update its instructions."
	second := laterVersion(t, key, gen, 2, a, b, c)
	second.Held = intake.HeldPlanOf(first)
	apply := applyFacts(t, pool, engine)
	mustTake(t, "version 2, which changes only c's text", apply(planID(key, gen, 2), second))

	after := planStandingOf(t, pool, engine, key, gen)
	if after.plan.Version.Version != 2 {
		t.Fatalf("plan version = %d, want 2", after.plan.Version.Version)
	}
	tasks := tasksIn(after.plan)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskWaiting, record.TaskPlace{})
	if tasks["a"].SkipsMerge || !after.plan.MergesTask("a") {
		t.Fatal("running task a lost the merge it started with")
	}
	if !tasks["b"].SkipsMerge || after.plan.MergesTask("b") {
		t.Fatal("waiting task b did not take its explicit opt-out")
	}
	if tasks["c"].BlockText != c.Text || !tasks["c"].Merges || tasks["c"].SkipsMerge {
		t.Fatalf("task c = %+v, want the updated text and its explicit merge", tasks["c"])
	}

	for _, merges := range []bool{false, true} {
		changed := a
		changed.SkipsMerge, changed.Merges = false, merges
		third := laterVersion(t, key, gen, 3, changed, b, c)
		third.Held = intake.HeldPlanOf(second.Plan)
		id := planID(key, gen, 3)
		want := intake.PlanRefused([]plan.Refusal{plan.RunningTaskChanged("a")})
		assertPlanRefusal(t, pool, engine, key, gen, id, apply(id, third), want, after)
	}
}

func TestALaterVersionKeepsASelectedMergeOptOut(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	key, gen := root.Key, root.Generation
	apply := applyFacts(t, pool, engine)
	a := keyed(t, "a", "", []string{"implementer:a"})
	a.SkipsMerge = true
	mustTake(t, "version 1, which selects the opt-out", apply(planID(key, gen, 1), laterVersion(t, key, gen, 1, a)))
	move(t, pool, engine, key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})

	a.Text += " Update its instructions."
	mustTake(t, "version 2, which changes only a's text", apply(planID(key, gen, 2), laterVersion(t, key, gen, 2, a)))

	stored := planStandingOf(t, pool, engine, key, gen).plan
	tasks := tasksIn(stored)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	if stored.Version.Version != 2 || !tasks["a"].SkipsMerge || stored.MergesTask("a") {
		t.Fatalf("task a in version %d = %+v, want version 2 to retain its opt-out", stored.Version.Version, tasks["a"])
	}
}

// A version that changes the stopped task of a held issue starts that task again at its first
// step, where its needs are done, and the issue's hold goes: of the plan a to e (seedAToE), b done,
// on its own pull request, and c stopped by its owner, a's implementation, on its pull request on
// legion/LEGION-208.a, leaves a done and nothing running, so the issue is held from
// implementing for the stopped task. A version that changes c's text starts c again at its step,
// under its own agent, d waits for it, and the issue stands in implementing with no hold. c's start
// again is the one start the version queues (startsSince), written over c's first start, which no
// delivery ran (record.Postgres.EnqueueStart).
//
// The fault it catches is a held issue that a change of its stopped task leaves held (its control:
// afterVersion ending no stop of a held issue, under which c stays stopped and the issue held).
func TestAVersionThatChangesTheStoppedTaskStartsItAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAToE(t, pool, root)
	firstStep(t, pool, engine, root.Key)
	seedTaskPRs(t, pool, root.Key, "b", "a")
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")
	apply := applyFacts(t, pool, engine)
	mustTake(t, "the owner's stop of c", apply("stop-c", ownersStop(t, root, "c")))
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil {
		t.Fatalf("premise: %s once a is done stands in %s (hold %+v), want held for the stopped c", root.Key, issue.Phase, issue.Hold)
	}
	mark := lastOutboxID(t, pool)

	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2,
		block("a", ""), block("b", ""), keyed(t, "c", " Again.", []string{"implementer:c", "tester:c"}, "b"), block("d", "", "a", "c"), keyed(t, "e", "", []string{"tester"}, "d"))))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "c", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after version 2 changed the stopped c stands in %s (hold %+v), want implementing with no hold", root.Key, issue.Phase, issue.Hold)
	}
	if starts := startsSince(t, pool, root.Key, mark); len(starts) != 1 || starts[0].Role != claim.RoleImplementer ||
		starts[0].Claim != agentClaim(t, root.Key, "impl-c") || starts[0].PlanTask != "c" {
		t.Fatalf("version 2 queued the starts %+v on %s, want the one of c's step, under c's agent impl-c's claim", starts, root.Key)
	}
}

// A version that moves the merge away from a running task is taken, and leaves that task as it
// stood: of tasks a, done, and c, which needs a and so is the task that merges, running at its
// implementer's step on its own pull request onto main, a version that adds d, which needs c,
// makes d the task that merges. It is taken as version 2, c stands as it stood, its pull request
// keeps the base it records, main, though c merges no more, c keeps main as the base it started on
// (record.PlanTask.StartedBase), which its completion is held to, though the plan now gives it a's
// branch, and d waits for c. The same holds while c is held at its step, which is read as a running
// task. The twin: while a runs and c waits, the same version is taken, d waits for c, and c, which
// has not started, keeps no started base.
//
// The fault it catches is a refusal of a version because it changes whether a running or held
// task merges (its controls: compareVersion appending mergeMovedFromRunning's reason, and
// startedTasksMoved comparing the base c would be computed on now, a's branch, with main, under
// either of which both rows are refused), a taken version that moves c from where it stood or
// moves its pull request's base, and a started c left with no started base (its control:
// planGiven without keepStartedBases).
func TestAVersionThatMovesTheMergeAwayFromARunningTaskIsTaken(t *testing.T) {
	t.Parallel()
	blocks := []plan.Task{keyed(t, "a", "", []string{"implementer:a"}), keyed(t, "c", "", []string{"implementer:c"}, "a"),
		keyed(t, "d", "", []string{"tester:d"}, "c")}
	for _, held := range []bool{false, true} {
		t.Run(map[bool]string{false: "c runs", true: "c is held"}[held], func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedTasks(t, pool, root.Key, root.Generation,
				planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskDone, place: stepPlace(1)},
				planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskRunning, place: stepPlace(1)})
			if held {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					records := record.NewStore()
					return records.HoldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"), "")
				})
			}
			var branch string
			seedRecord(t, pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				var err error
				branch, err = records.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"))
				return err
			})
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 44,
				Branch: branch, Base: "main", HeadSHA: "head-c", Failing: []string{}})
			c := tasksOf(t, pool, engine, root.Key)["c"]

			mustTake(t, "the version that adds d, needing c", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...)))

			if version := planStandingOf(t, pool, engine, root.Key, root.Generation).plan.Version.Version; version != 2 {
				t.Fatalf("the plan of %s stands at version %d after the version that adds d, want 2", root.Key, version)
			}
			tasks := tasksOf(t, pool, engine, root.Key)
			assertTask(t, tasks, "a", record.TaskDone, stepPlace(1))
			assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
			after := tasks["c"]
			if after.StartedBase != "main" {
				t.Fatalf("task c after version 2 keeps the started base %q, want main, the base it started on", after.StartedBase)
			}
			after.PlanVersion, after.StartedBase = c.PlanVersion, c.StartedBase
			if !reflect.DeepEqual(after, c) {
				t.Fatalf("task c after version 2 is %+v, want it as it stood, %+v", after, c)
			}
			var pr *record.PullRequest
			seedRecord(t, pool, func(tx pgx.Tx) error {
				var err error
				pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, "sjawhar/legion", 44)
				return err
			})
			if pr == nil || pr.State != record.PullRequestOpen || pr.Base != "main" || pr.Branch != branch {
				t.Fatalf("c's pull request after version 2 is %+v, want it open on %s onto main, the base it recorded", pr, branch)
			}
		})
	}
	t.Run("the twin: c waits", func(t *testing.T) {
		pool := migratedPool(t)
		engine := returnEngine()
		root := stepRoot(t, pool, phase.Implementing)
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskRunning, place: stepPlace(1)},
			planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a"}, state: record.TaskWaiting})

		mustTake(t, "the version that adds d while c waits", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...)))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
		if base := tasks["c"].StartedBase; base != "" {
			t.Fatalf("waiting task c keeps the started base %q after version 2, want none", base)
		}
	})
}

func TestAVersionThatMakesAStartedTaskMergeIsTaken(t *testing.T) {
	t.Parallel()
	t.Run(string(record.TaskHeld), func(t *testing.T) { planBaseChange(t, record.TaskHeld) })
}

func TestAVersionMovesTheBaseOfAWaitingTaskAndNotOfAStartedOne(t *testing.T) {
	t.Parallel()
	planBaseChange(t, record.TaskWaiting)
	planBaseChange(t, record.TaskRunning)
}

// Removing the only task that needs c makes c merge by itself, so its base as the plan reads it
// moves from its join branch to main, though its own block is unchanged. The version is taken
// whatever c's standing: a task that waits takes main as its base, and a started task keeps the
// base it started on, since a version that changes whether a task merges moves no started task.
// c's own tester attests its work, so removing d, whose tester attested it too, leaves it attested.
// The control is startedTasksMoved comparing the base of a task whose merge decision changes, under
// which the held and running rows are refused.
func planBaseChange(t *testing.T, state record.TaskState) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	place := stepPlace(1)
	if state == record.TaskWaiting {
		place = record.TaskPlace{}
	}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"reviewer:a"}, agents: []claim.Agent{"rev-a"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"tester:b"}, agents: []claim.Agent{"test-b"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"implementer:c", "tester:c"}, agents: []claim.Agent{"impl-c", "impl-c"}, needs: []string{"a", "b"}, state: state, place: place},
		planTask{id: "d", steps: []string{"tester:d"}, agents: []claim.Agent{"test-d"}, needs: []string{"c"}, state: record.TaskWaiting})
	if state.RunningOrHeld() {
		seedRecord(t, pool, func(tx pgx.Tx) error {
			_, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), root.Key, root.Generation, "c"))
			return err
		})
	}
	result := applyFacts(t, pool, engine)("new-base", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "a", "", []string{"reviewer:a"}),
		keyed(t, "b", "", []string{"tester:b"}),
		keyed(t, "c", "", []string{"implementer:c", "tester:c"}, "a", "b")))
	mustTake(t, "the version that makes c merge by itself", result)
	if _, kept := tasksOf(t, pool, engine, root.Key)["d"]; kept {
		t.Error("the taken version kept removed task d")
	}
	if state == record.TaskWaiting {
		stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
		if base, err := stored.BaseOf(root, "c"); err != nil || base != "main" {
			t.Errorf("base of task c = %q (error: %v), want main", base, err)
		}
	}
}

// A version that makes a task standing at its retro merge no more is taken: c, the plan's one task,
// runs its retro, and a version adds d, which needs c. The version is taken, d waits for c, and c
// stays at its retro, running, so its attempt there goes on (the new decision applies from its next
// attempt). The fault it catches is a refusal of the version because it changes whether a task that
// started its retro merges (its control: the release before's mergeMovedFromRunning, under which it
// is refused naming c and d).
func TestAVersionThatNeedsTheMergingTaskAtItsRetroIsTaken(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
	mustTake(t, "the version that adds d, needing c", applyFacts(t, pool, engine)("new-dependent", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "c", "Do c.", []string{"implementer:c"}),
		keyed(t, "d", "", []string{"tester:d"}, "c"))))
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "c", record.TaskRunning, record.TaskPlace{Kind: record.PlaceRetro})
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
}

// keyedTesterStep seeds the root standing in testing at generation 1, whose plan holds tasks a,
// `implementer reviewer:k`, which needs b and so is the task that merges, and b, `implementer
// tester:k`, the agent of key k named k (seedKeyed): a waits and b runs at its tester's step,
// step 2. The fixture explicitly starts that stored run under k's claim at entry 1, and writes
// its step report under the same claim. It answers the engine the test drives, the root and k's claim.
func keyedTesterStep(t *testing.T, pool *pgxpool.Pool) (*Engine, record.Issue, claim.Token) {
	t.Helper()
	root := stepRoot(t, pool, phase.Testing)
	seedKeyed(t, pool, root.Key, root.Generation,
		keyedTask{id: "a", steps: []string{"implementer", "reviewer:k"}, needs: []string{"b"}, state: record.TaskWaiting},
		keyedTask{id: "b", steps: []string{"implementer", "tester:k"}, state: record.TaskRunning, place: stepPlace(2)})
	k := agentClaim(t, root.Key, "k")
	seedPhase(t, pool, record.PhaseRow{Issue: root.Key, Role: claim.RoleTester, Claim: k, StepTask: "b", StepPlace: 2, Entry: 1})
	seedRunAt(t, pool, root.Key, root.Generation, record.StepPlace{Task: "b", Kind: record.PlaceStep, Place: 2}, k,
		record.RunEntry{Entry: 1}, stepClock, true)
	return returnEngine(), root, k
}

// assertStepAndClaimAgree reads both directions from stored runs: the worker of b's tester
// step and the current run owned by that claim must identify b's step 2.
func assertStepAndClaimAgree(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string, k claim.Token, when string) {
	t.Helper()
	var worker claim.Token
	var step record.RunningStep
	var found bool
	onTask(t, pool, engine, key, "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) (err error) {
		if worker, err = engine.taskWorkerOf(ctx, tx, s, claim.RoleTester); err != nil {
			return err
		}
		run, ran, err := claimRun(ctx, engine.store, tx, s.issue, worker)
		if err != nil {
			return err
		}
		for _, candidate := range s.issue.Running {
			if _, matches := record.RunOfStep([]record.Run{run}, key, candidate); ran && matches && run.Mark == record.RunOpen {
				step, found = candidate, true
			}
		}
		return nil
	})
	if worker != k || !found || step.Task != "b" || step.Place != stepPlace(2) {
		t.Fatalf("%s b's tester step reads the claim %s, whose running step is %+v (found %t), want k's claim %s, whose running step is b's step 2",
			when, worker, step, found, k)
	}
}

// A changed task count keeps the running step on its stored claim. Removing an unstarted task
// leaves b's tester on k, with the same run identity. Adding a task does the same.
func TestAVersionChangingTaskCountKeepsARunningStepsStoredClaim(t *testing.T) {
	t.Parallel()
	t.Run("version 2 removes a while b runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, root, k := keyedTesterStep(t, pool)
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "before version 2,")
		before := openRunOfScope(t, pool, engine, root.Key, "b", stepPlace(2))
		apply := applyFacts(t, pool, engine)
		bAlone := laterVersion(t, root.Key, root.Generation, 2, keyed(t, "b", "", []string{"implementer", "tester:k"}))

		mustTake(t, "version 2", apply("version-2", bAlone))
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "after version 2,")
		if after := openRunOfScope(t, pool, engine, root.Key, "b", stepPlace(2)); after != before {
			t.Fatalf("version 2 changed b's stored run from %+v to %+v", before, after)
		}
		tasks := tasksOf(t, pool, engine, root.Key)
		if b, ok := tasks["b"]; len(tasks) != 1 || !ok || b.State != record.TaskRunning {
			t.Fatalf("the plan after version 2 holds %+v, want b alone, still running", tasks)
		}
	})
	t.Run("a version that keeps several tasks is taken while b runs", func(t *testing.T) {
		t.Parallel()
		pool := migratedPool(t)
		engine, root, k := keyedTesterStep(t, pool)

		mustTake(t, "the version that adds c", applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2,
			keyed(t, "a", "", []string{"implementer", "reviewer:k"}, "b"), keyed(t, "b", "", []string{"implementer", "tester:k"}),
			keyed(t, "c", "", []string{"implementer", "tester"}, "a"))))

		tasks := tasksOf(t, pool, engine, root.Key)
		assertTask(t, tasks, "b", record.TaskRunning, stepPlace(2))
		assertTask(t, tasks, "c", record.TaskWaiting, record.TaskPlace{})
		assertStepAndClaimAgree(t, pool, engine, root.Key, k, "after the version that adds c,")
	})
}
