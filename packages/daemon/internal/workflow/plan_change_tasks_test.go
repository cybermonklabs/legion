package workflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The owner's stop of one task of a plan of several stops that task alone, and the other task
// goes on: tasks a, `implementer`, and b, `implementer reviewer`, need nothing, and c, which needs
// both, waits, so c is the task that merges. The first step starts a and b, each under its own
// agent, so the implementer's phases row names b's agent impl-b, whose entry came after a's. The
// owner stops a: a stands stopped at its step with its owner's reason, the record of a's step ends
// stopped, and the process of a's agent impl-a is stopped with its session kept (one step_stop,
// under impl-a's claim, and no suspend). b runs on at its step, the issue stands in implementing
// with no hold, and the owner is told that c needs a and waits. b's implementation then passes:
// b moves to its review, whose reviewer starts, and the issue stands in reviewing, where b runs.
// A later version that changes a's text starts a again at its first step, under impl-a's claim,
// its pass raised and its stop's reason gone, and leaves b as it stood: no row of b changes and
// no agent of b starts.
//
// The fault it catches is a stop that halts every task of the issue (its control: the stop of a
// task holding the whole issue, as the stop of a plan of one task does, so b stops too), and a
// stop that stops the agent the role's phases row names, b's, rather than the stopped task's own.
func TestAStoppedTaskLeavesTheOtherTasksRunning(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b", "reviewer"}, agents: []claim.Agent{"impl-b", "reviewer"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"a", "b"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	apply := applyFacts(t, pool, engine)
	written := len(stepWrites(t, pool, root.Key))

	stop := ownersStop(t, root, "a")
	mustSpend(t, "the owner's stop of a", apply("stop-a", stop))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, atStep(1))
	assertTask(t, tasks, "b", record.TaskRunning, atStep(1))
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

	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskStopped, atStep(1))
	assertTask(t, tasks, "b", record.TaskRunning, atStep(2))
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Reviewing || issue.Hold != nil {
		t.Fatalf("%s after b's implementation passed stands in %s (hold %+v), want reviewing, where b runs, and no hold", root.Key, issue.Phase, issue.Hold)
	}
	reviews := startClaims(t, pool, root.Key, claim.RoleReviewer)
	if want := []claim.Token{agentClaim(t, root.Key, "reviewer")}; !slices.Equal(reviews, want) {
		t.Fatalf("the reviewer's starts of %s name the claims %v, want %v: the one of b's review", root.Key, reviews, want)
	}
	b := tasks["b"]

	bBlock := plan.Task{ID: "b", Text: "Do b.", Steps: []plan.Step{{Role: "implementer", Key: "b"}, {Role: "reviewer"}}}
	mustTake(t, "version 2", apply("version-2", laterVersion(t, root.Key, root.Generation, 2, block("a", " Again."), bBlock, block("c", "", "a", "b"))))

	tasks = tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, atStep(1))
	if a := tasks["a"]; a.Counts.Pass != 1 || a.StoppedReason != "" {
		t.Fatalf("task a after version 2 counts pass %d and is stopped for %q, want pass 1 and no stop's reason", a.Counts.Pass, a.StoppedReason)
	}
	after := tasks["b"]
	after.PlanVersion = b.PlanVersion
	if !reflect.DeepEqual(after, b) {
		t.Fatalf("task b after version 2 is %+v, want it as it stood, %+v", after, b)
	}
	want := []claim.Token{agentClaim(t, root.Key, "impl-a"), agentClaim(t, root.Key, "impl-b"), agentClaim(t, root.Key, "impl-a")}
	if got := startClaims(t, pool, root.Key, claim.RoleImplementer); !slices.Equal(got, want) {
		t.Fatalf("the implementer's starts of %s name the claims %v, want %v: a's and b's first starts, then a's again", root.Key, got, want)
	}
	if got := startClaims(t, pool, root.Key, claim.RoleReviewer); !slices.Equal(got, reviews) {
		t.Fatalf("the reviewer's starts of %s after version 2 name the claims %v, want %v: no agent of b starts", root.Key, got, reviews)
	}
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Implementing || issue.Hold != nil {
		t.Fatalf("%s after version 2 stands in %s (hold %+v), want implementing, where a runs again, and no hold", root.Key, issue.Phase, issue.Hold)
	}
}

// A stop holds only the tasks that need the stopped task: tasks a to e of one step each, each step
// its own agent's, where c needs b, d needs a and c, and e needs d, so e is the task that merges.
// The first step starts a and b, and b's implementation leaves b done and starts c. The owner's
// stop of c while a runs stops c and the step of c's agent, a goes on, d and e, which need c, stay
// waiting, and the issue is not held, since a runs. The owner is told the stop, and which tasks
// wait on it: `Tasks d, e need it and wait; each other task goes on.` Once a is done nothing runs,
// and the issue is held from c's phase for the stopped task.
//
// The fault it catches is a stop that halts every task of the issue (its control: the stop of a
// task of a plan of several holding the issue, as a plan of one task's stop does, which leaves the
// issue held while a runs).
func TestAStoppedTaskHoldsOnlyTheTasksThatNeedIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := definingAgents(returnEngine())
	root := stepRoot(t, pool, phase.Admitted)
	seedSlot(t, pool, record.Slot{Issue: root.Key, Index: 0})
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer:a"}, agents: []claim.Agent{"impl-a"}, state: record.TaskWaiting},
		planTask{id: "b", steps: []string{"implementer:b"}, agents: []claim.Agent{"impl-b"}, state: record.TaskWaiting},
		planTask{id: "c", steps: []string{"implementer:c"}, agents: []claim.Agent{"impl-c"}, needs: []string{"b"}, state: record.TaskWaiting},
		planTask{id: "d", steps: []string{"implementer:d"}, agents: []claim.Agent{"impl-d"}, needs: []string{"a", "c"}, state: record.TaskWaiting},
		planTask{id: "e", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"d"}, state: record.TaskWaiting})
	firstStep(t, pool, engine, root.Key)
	taskMoves(t, pool, engine, root.Key, "b", TriggerImplementationReady, "")

	stop := ownersStop(t, root, "c")
	mustSpend(t, "the owner's stop of c", applyFacts(t, pool, engine)("stop-c", stop))

	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskRunning, atStep(1))
	assertTask(t, tasks, "b", record.TaskDone, atStep(1))
	assertTask(t, tasks, "c", record.TaskStopped, atStep(1))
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
	assertTask(t, tasks, "a", record.TaskDone, atStep(1))
	assertTask(t, tasks, "d", record.TaskWaiting, record.TaskPlace{})
	if issue := issueOf(t, pool, engine, root.Key); issue.Phase != phase.Held || issue.Hold == nil ||
		*issue.Hold != (record.Hold{From: phase.Implementing, Reason: record.HoldTaskStopped}) {
		t.Fatalf("%s once a is done stands in %s (hold %+v), want held from implementing, c's phase, for the stopped task", root.Key, issue.Phase, issue.Hold)
	}
}
