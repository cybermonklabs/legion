package workflow

import (
	"context"
	"net/http"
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
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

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
	if ends := superviseRowsOf(t, pool, root.Key, "end_session"); len(ends) != 0 {
		t.Fatalf("the stop wrote the session ends %+v, want none: the stopped agent keeps its session", ends)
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

func TestAStoppedTaskHoldsOnlyTheTasksThatNeedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAToE(t, pool, root)
	firstStep(t, pool, engine, root.Key)
	seedTaskPRs(t, pool, root.Key, "b")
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

func keyed(t *testing.T, id, text string, words []string, needs ...string) plan.Task {
	t.Helper()
	steps, err := plan.ParseSteps(strings.Join(words, " "))
	if err != nil {
		t.Fatalf("the steps %v: %v", words, err)
	}
	return plan.Task{ID: id, Text: "Do " + id + "." + text, Needs: needs, Steps: steps}
}

func stepWords(t *testing.T, pool *pgxpool.Pool, engine *Engine, key, task string) []string {
	t.Helper()
	stored := planStandingOf(t, pool, engine, key, issueOf(t, pool, engine, key).Generation).plan
	var words []string
	for _, step := range stored.Steps[task] {
		words = append(words, step.Role+":"+step.AgentKey)
	}
	return words
}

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

func TestAVersionThatChangesTheStoppedTaskStartsItAgain(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Admitted)
	seedAToE(t, pool, root)
	firstStep(t, pool, engine, root.Key)
	seedTaskPRs(t, pool, root.Key, "b")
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

func TestAVersionThatMovesTheMergeAwayFromARunningTaskIsRefused(t *testing.T) {
	t.Parallel()
	blocks := []plan.Task{keyed(t, "a", "", []string{"implementer:a"}), keyed(t, "c", "", []string{"implementer:c"}, "a"),
		keyed(t, "d", "", []string{"implementer:di", "tester:d"}, "c")}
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
					return recordtest.SeedHeldTask(t.Context(), tx, storedTaskID(t, tx, records, root.Key, root.Generation, "c"), "")
				})
			}
			before := planStandingOf(t, pool, engine, root.Key, root.Generation)

			result := applyFacts(t, pool, engine)("version-2", laterVersion(t, root.Key, root.Generation, 2, blocks...))

			want := intake.PlanRefused([]plan.Refusal{{Task: "c", Reason: "task c is running and is the task that merges, and this version makes task d need it, " +
				"which moves the merge away from it."}})
			if !reflect.DeepEqual(result.Refusal, want) {
				t.Fatalf("the version that adds d, needing the running c, = %+v, want refused with the one reason of c, %+v", result.Refusal, want)
			}
			if after := planStandingOf(t, pool, engine, root.Key, root.Generation); !reflect.DeepEqual(after.plan, before.plan) ||
				!slices.Equal(after.versions, before.versions) || after.outbox != before.outbox {
				t.Fatalf("the refused version left the plan %+v (versions %v, %d outbox rows), want it as it stood: %+v (versions %v, %d outbox rows)",
					after.plan, after.versions, after.outbox, before.plan, before.versions, before.outbox)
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
	})
}

func TestAVersionCanChangeWhichTaskMergesAfterItsStart(t *testing.T) {
	t.Parallel()
	planBaseChange(t, record.TaskWaiting)
	planBaseChange(t, record.TaskRunning)
	planBaseChange(t, record.TaskHeld)
}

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
	_, kept := tasksOf(t, pool, engine, root.Key)["d"]
	mustTake(t, "c becomes the merging task", result)
	if kept {
		t.Error("accepted plan kept removed task d")
	}
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	if id, ok := stored.MergingTask(); !ok || id != "c" {
		t.Fatalf("the accepted plan selects %q as the merging task, found %t; want c", id, ok)
	}
}

func TestAVersionThatNeedsTheMergingTaskAtItsRetroIsRefused(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Retro)
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, state: record.TaskRunning, place: record.TaskPlace{Kind: record.PlaceRetro}})
	result := applyFacts(t, pool, engine)("new-dependent", laterVersion(t, root.Key, root.Generation, 2,
		keyed(t, "c", "Do c.", []string{"implementer:c"}),
		keyed(t, "d", "", []string{"tester:d"}, "c")))
	if result.Refusal == nil || !strings.Contains(result.Refusal.Message, "task c") || !strings.Contains(result.Refusal.Message, "task d") {
		t.Fatalf("the version returned %+v, want a refusal naming c and d", result.Refusal)
	}
	if _, ok := tasksOf(t, pool, engine, root.Key)["d"]; ok {
		t.Fatal("refused plan added task d")
	}
}

func TestAddingTheMissingPreparationStepClearsTheRecordedWait(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRootIssue(t, pool, "LEGION-208", phase.Admitted, 1)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	apply := applyFacts(t, pool, engine)
	a := keyed(t, "a", "", []string{"implementer"})
	b := keyed(t, "b", "", []string{"planner", "reviewer"}, "a")
	mustTake(t, "the first plan without a tester in b", apply("version-1", laterVersion(t, root.Key, root.Generation, 1, a, b)))
	firstStep(t, pool, engine, root.Key)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, stepPlace(1))
	assertTask(t, tasks, "b", record.TaskWaiting, record.TaskPlace{})

	b = keyed(t, "b", "", []string{"planner", "tester", "reviewer"}, "a")
	version := laterVersion(t, root.Key, root.Generation, 2, a, b)
	mustTake(t, "the version that adds a preparation step while b waits for its input", apply("add-preparer", version))
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskWaiting, record.TaskPlace{})

	seedTaskPRs(t, pool, root.Key, "a")
	taskMoves(t, pool, engine, root.Key, "a", TriggerImplementationReady, "")
	assertTask(t, tasksOf(t, pool, engine, root.Key), "b", record.TaskRunning, stepPlace(1))
	taskMoves(t, pool, engine, root.Key, "b", TriggerPlannerCompleted, "")
	stored := planStandingOf(t, pool, engine, root.Key, root.Generation).plan
	task, _ := stored.TaskOf("b")
	if stored.Version.Version != 2 || task.State != record.TaskRunning || task.Place != stepPlace(2) || task.StepWait != record.StepWaitNone ||
		task.StepWaitSince != nil || len(stored.Steps["b"]) != 3 || stored.Steps["b"][1].Role != "tester" || stored.Steps["b"][2].Role != "reviewer" {
		t.Fatalf("version %d, task %+v with steps %+v, want version 2 with b's tester running at step 2 without a wait", stored.Version.Version, task, stored.Steps["b"])
	}
	if starts := roleStartsOf(t, pool, root.Key, claim.RoleTester); len(starts) != 1 || starts[0].PlanTask != "b" {
		t.Fatalf("the repair queued tester starts %+v, want one for b", starts)
	}
}

func TestAddingAPreparationStepStillRefusesAnOrdinaryRunningTask(t *testing.T) {
	t.Parallel()
	pool, engine, _, version := preparationPlanVersion(t, "Do b.")
	bootBefore(t, pool, engine)
	version = heldAsRead(t, pool, map[string]plan.Plan{}, version).(intake.PlanGiven)
	refusal, err := store.ReadOnly(t.Context(), testpg.ForProject(pool), "validate the ordinary task's plan amendment",
		func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, error) {
			_, refusal, err := engine.versionRefusal(ctx, tx, version)
			return refusal, err
		})
	if err != nil {
		t.Fatal(err)
	}
	response := intake.Refusal{Status: http.StatusOK}
	if refusal != nil {
		response = *refusal
	}
	const want = "Legion refused this plan and recorded nothing: task b is running, so a later version can change only its text."
	if response.Status != http.StatusConflict || response.Code != "PLAN_REFUSED" || response.Message != want {
		t.Fatalf("register_plan validation returned %d %q %q, want 409 PLAN_REFUSED %q",
			response.Status, response.Code, response.Message, want)
	}
}

func TestPlanTextCannotClaimThePreparationWaitException(t *testing.T) {
	t.Parallel()
	pool, engine, root, version := preparationPlanVersion(t, "Task b needs a step that can prepare its branch, added before the review at step 2.")
	assertPreparationAdditionRefused(t, pool, engine, root, version)
}

func preparationPlanVersion(t *testing.T, taskText string) (*pgxpool.Pool, *Engine, record.Issue, intake.PlanGiven) {
	t.Helper()
	pool, engine := migratedPool(t), returnEngine()
	root := stepRoot(t, pool, phase.Reviewing)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"planner", "reviewer"}, agents: []claim.Agent{"planner", "reviewer"}, needs: []string{"a"},
			state: record.TaskRunning, place: stepPlace(2)})
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set block_text = $3 where issue = $1 and generation = $2 and task = 'b'`,
			root.Key, root.Generation, taskText); err != nil {
			return err
		}
		_, err := engine.store.AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, engine.store, root.Key, root.Generation, "b"))
		return err
	})
	task := keyed(t, "b", "", []string{"planner", "tester", "reviewer"}, "a")
	task.Text = taskText
	return pool, engine, root, laterVersion(t, root.Key, root.Generation, 2, keyed(t, "a", "", []string{"implementer"}), task)
}

func assertPreparationAdditionRefused(t *testing.T, pool *pgxpool.Pool, engine *Engine, root record.Issue, version intake.PlanGiven) {
	t.Helper()
	before := planStandingOf(t, pool, engine, root.Key, root.Generation)
	result := applyFacts(t, pool, engine)("add-preparer", version)
	want := intake.PlanRefused([]plan.Refusal{{Task: "b", Reason: "task b is running, so a later version can change only its text."}})
	if result.Refusal == nil || result.Refusal.Message != want.Message || result.Refusal.Code != want.Code {
		t.Fatalf("adding a step returned %+v, want %+v", result.Refusal, want)
	}
	after := planStandingOf(t, pool, engine, root.Key, root.Generation)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("refusing the extra step changed the plan or queued work")
	}
}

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
