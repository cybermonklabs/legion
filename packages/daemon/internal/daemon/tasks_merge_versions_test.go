package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A later version that would make a done task that never merged the task that merges is refused
// through register_plan, naming the task, its done standing and both ways to keep its decision,
// keeping a task that needs it or adding one, and writes nothing: of a and b, which needs a, a is
// done at its last step, and version 2 holds a alone. The twin, where version 2 replaces b with
// c, which needs a too, keeps a's decision and is taken, with a still done.
//
// The fault it catches is a refusal that does not tell the owner that the task is done or that a
// new needer keeps its decision (its control: today's refusal of a passed task made to merge,
// whose remedy names only keeping a needer), and a refusal of a version that keeps the decision
// (the twin).
func TestPlanVersionPreservesTheMergeDecisionOfADoneTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order []string
		keep  bool
	}{
		{"removing the last needer changes the merge decision", []string{"a"}, false},
		{"a different needer keeps the decision", []string{"a", "c"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			start := tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"b": {"a"}},
				steps: map[string]string{"a": "implementer reviewer acceptance:owner", "b": "implementer reviewer acceptance:owner"}}
			artifact := r.document("plan.md", r.planText(start))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("accepted plan with a non-merging a: %d %s", status, body)
			}
			standPlanVersionTask(t, r, "a", record.TaskDone, record.PlaceStep, 3)
			before := r.taskRows()
			next := tasksPlan{order: tc.order, steps: map[string]string{"a": start.steps["a"], "c": start.steps["b"]},
				needs: map[string][]string{"c": {"a"}}}
			r.document("plan.md", r.planText(next))
			status, body := r.registerPlan(artifact, 2)
			if tc.keep {
				if status != http.StatusOK {
					t.Fatalf("version 2 keeps a non-merging by adding a needer: %d %s, want 200", status, body)
				}
				if after := r.taskRows(); after["a"].state != record.TaskDone || planVersionInForce(t, r) != 2 {
					t.Fatalf("version 2 must stand with a still done: %+v", after)
				}
				return
			}
			if status != http.StatusConflict {
				t.Fatalf("version 2 makes done a merge: %d %s, want 409", status, body)
			}
			var refusal api.PlanRefusal
			if err := json.Unmarshal([]byte(body), &refusal); err != nil {
				t.Fatal(err)
			}
			var rightReason bool
			for _, item := range refusal.Reasons {
				reason := strings.ToLower(item.Reason)
				rightReason = rightReason || item.Task == "a" && strings.Contains(reason, "done") && strings.Contains(reason, "keep") &&
					strings.Contains(reason, "add") && strings.Contains(reason, "needs") && !strings.Contains(reason, `merges="false"`)
			}
			if refusal.Code != "PLAN_REFUSED" || !rightReason {
				t.Fatalf("want a refusal naming done a and the two real ways to keep a needer, got %s", body)
			}
			if version := planVersionInForce(t, r); version != 1 || !reflect.DeepEqual(r.taskRows(), before) {
				t.Fatalf("the refused version changed the selected plan or its tasks: version=%d tasks=%+v", version, r.taskRows())
			}
		})
	}
}

// A later version that would move the merge away from a done task that merged is refused through
// register_plan, naming the task, its done standing and that it is to keep merging, and writes
// nothing: a, the one task of version 1 and so its implicit merger, is done at its merge, and
// version 2 adds b, which needs a, so a would merge no more.
//
// The fault it catches is a taken version that changes the merge decision of a done task, a change
// no version can make to a done task (its control: today's comparison, which refuses a moved merge
// of a running, held or passed task alone and takes this version).
func TestPlanVersionCannotMoveTheMergeAwayFromADoneImplicitMerger(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	const steps = "implementer reviewer acceptance:owner"
	before := tasksPlan{order: []string{"a"}, steps: map[string]string{"a": steps}}
	artifact := r.document("plan.md", r.planText(before))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("version 1 with a as the only task: %d %s, want 200", status, body)
	}
	standPlanVersionTask(t, r, "a", record.TaskDone, record.PlaceMerge, 0)
	rows := r.taskRows()
	after := tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": steps, "b": steps}, needs: map[string][]string{"b": {"a"}}}
	r.document("plan.md", r.planText(after))
	status, body := r.registerPlan(artifact, 2)
	if status != http.StatusConflict {
		t.Fatalf("version 2 removes the merge from done a: %d %s, want 409", status, body)
	}
	var refusal api.PlanRefusal
	if err := json.Unmarshal([]byte(body), &refusal); err != nil {
		t.Fatal(err)
	}
	var reason string
	if len(refusal.Reasons) == 1 {
		reason = strings.ToLower(refusal.Reasons[0].Reason)
	}
	if refusal.Code != "PLAN_REFUSED" || len(refusal.Reasons) != 1 || refusal.Reasons[0].Task != "a" ||
		!strings.Contains(reason, "done") || !strings.Contains(reason, "keep") || !strings.Contains(reason, "merg") {
		t.Fatalf("want a refusal naming the done task and saying how to keep it merging, got %s", body)
	}
	if version := planVersionInForce(t, r); version != 1 || !reflect.DeepEqual(r.taskRows(), rows) {
		t.Fatalf("the refused version changed the selected plan or its tasks: version=%d tasks=%+v", version, r.taskRows())
	}
}

// A later version that moves the merge away from a task that has not finished is taken through
// register_plan, and leaves the task where it stands: a, the one task of version 1 and so its
// implicit merger, stands at its first step, at its retro, running or held at its merge, or passed
// its steps, and version 2 adds b, which needs a. Version 2 is taken, and a's row is as it was:
// its state, its wait, its open run and its place, so no step of a starts again and a stays at the
// retro or the merge it stands at.
//
// The fault it catches is a refusal of a version because it changes whether a task that has not
// finished merges (its control: today's comparison, which refuses a moved merge of a running, held
// or passed task), and a taken version that moves a from where it stands.
func TestAPlanVersionCanChangeTheMergeDecisionOfAnUnfinishedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		state    record.TaskState
		place    string
		position int
	}{
		{"working at its first step", record.TaskRunning, record.PlaceStep, 1},
		{"running at the retro", record.TaskRunning, record.PlaceRetro, 0},
		{"running at the merge", record.TaskRunning, record.PlaceMerge, 0},
		{"held at the merge", record.TaskHeld, record.PlaceMerge, 0},
		{"passed its steps", record.TaskPassed, record.PlaceStep, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newTasksRig(t, false)
			const steps = "implementer reviewer acceptance:owner"
			before := tasksPlan{order: []string{"a"}, steps: map[string]string{"a": steps}}
			artifact := r.document("plan.md", r.planText(before))
			if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
				t.Fatalf("accepted one merging task: %d %s", status, body)
			}
			standPlanVersionTask(t, r, "a", tc.state, tc.place, tc.position)
			start := r.taskRows()["a"]
			after := tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": steps, "b": steps}, needs: map[string][]string{"b": {"a"}}}
			r.document("plan.md", r.planText(after))
			if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
				t.Fatalf("a stands %s and a new task needs it: %d %s, want version 2 taken", tc.name, status, body)
			}
			if version, row := planVersionInForce(t, r), r.taskRows()["a"]; version != 2 || !reflect.DeepEqual(row, start) {
				t.Fatalf("version 2 switched a's standing: before=%+v after=%+v version=%d", start, row, version)
			}
			var place string
			var position int
			if err := r.st.Pool().QueryRow(t.Context(), `select running_kind, position from plan_tasks where issue = $1 and generation = 1 and task = 'a'`,
				r.key).Scan(&place, &position); err != nil {
				t.Fatal(err)
			}
			if place != tc.place || position != tc.position {
				t.Fatalf("version 2 moved a from %s %d to %s %d", tc.place, tc.position, place, position)
			}
		})
	}
}

// standPlanVersionTask stands task id of r's issue, at generation 1, in state at place and
// position, as the walk would have left it, for a version to be judged against.
func standPlanVersionTask(t *testing.T, r *tasksRig, id string, state record.TaskState, place string, position int) {
	t.Helper()
	tag, err := r.st.Pool().Exec(t.Context(), `update plan_tasks set state = $1, running_kind = $2, position = $3
		where issue = $4 and generation = 1 and task = $5`, state, place, position, r.key, id)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("stand %s: %v, %v; want one changed row", id, tag, err)
	}
}

// planVersionInForce is the newest version of the plan r's issue holds at generation 1.
func planVersionInForce(t *testing.T, r *tasksRig) int {
	t.Helper()
	var version int
	if err := r.st.Pool().QueryRow(t.Context(), `select max(version) from issue_plans where issue = $1 and generation = 1`, r.key).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}
