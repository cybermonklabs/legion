package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// A later version that makes a done task that never merged a task that merges by itself is taken
// through register_plan, and that task's merge is owed: of a and b, which needs a, a is done at its
// last step, and version 2 holds a alone, so a merges by itself. Version 2 is taken, and a's merger
// starts on a's recorded head, a run of a open. The twin, where version 2 replaces b with c, which
// needs a too, keeps a's decision: it is taken, with a still done and no run of a open.
//
// The fault it catches is a refusal of the version because it changes whether a done task merges
// (its control: the release before's mergeMovedToPassed, which refuses it), and a taken version that
// leaves a done with its work never merged and no merger owed.
func TestPlanVersionPreservesTheMergeDecisionOfADoneTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		order []string
		keep  bool
	}{
		{"removing the last needer makes a merge, and its merge is owed", []string{"a"}, false},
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
			next := tasksPlan{order: tc.order, steps: map[string]string{"a": start.steps["a"], "c": start.steps["b"]},
				needs: map[string][]string{"c": {"a"}}}
			r.document("plan.md", r.planText(next))
			if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
				t.Fatalf("version 2 = %d %s, want 200: a version that changes whether a done task merges is taken", status, body)
			}
			if version := planVersionInForce(t, r); version != 2 {
				t.Fatalf("the plan in force is version %d after version 2 was taken, want 2", version)
			}
			after := r.taskRows()
			if tc.keep {
				if after["a"].state != record.TaskDone || after["a"].open {
					t.Fatalf("version 2 keeps a's decision, so a stands done with no run open: %+v", after["a"])
				}
				return
			}
			if !after["a"].open {
				t.Fatalf("version 2 made a merge by itself, so its merger owes its merge on a run of a; a stands %+v", after["a"])
			}
		})
	}
}

// A later version that adds a task needing a done task whose merge is on main is taken through
// register_plan, and keeps that merge: of a and x, which need nothing and so each merge by
// themselves, a is done at its merge, its own pull request merged into main, while x works. Version
// 2 adds b, which needs a. It is taken as version 2; a stands as it stood, its pull request stays
// merged at the merge commit it records, and no merge of a is owed or run again.
//
// The fault it catches is a refusal of that version, or a taken version that undoes or owes again
// the merge of a done task (its controls: B2's refusal of a changed decision of a done task applied
// in this direction too, under which the version is refused; and a version whose new decision
// makes a owe its merge, under which a merge run of a opens). Version 1 holds two tasks that
// merge, so the count of merges it would make refuses it until several merges are taken.
func TestAPlanVersionKeepsTheMergeOfADoneTaskANewTaskNeeds(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	const steps = "implementer reviewer acceptance:owner"
	before := tasksPlan{order: []string{"a", "x"}, steps: map[string]string{"a": steps, "x": steps}}
	artifact := r.document("plan.md", r.planText(before))
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("version 1 with a and x, each merging by itself: %d %s, want 200", status, body)
	}
	standPlanVersionTask(t, r, "a", record.TaskDone, record.PlaceMerge, 0)
	merged := record.PullRequest{State: record.PullRequestMerged, Issue: r.key, Repo: liveRepo, Number: 901, Base: "main",
		HeadSHA: strings.Repeat("a", 40), MergeSHA: strings.Repeat("e", 40), MergedAt: time.Now().UTC().Truncate(time.Microsecond), Failing: []string{}}
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `select branch from plan_tasks where issue = $1 and generation = 1 and task = 'a'`, r.key).Scan(&merged.Branch); err != nil {
			return err
		}
		return record.NewStore().PutPullRequest(ctx, tx, merged)
	}); err != nil {
		t.Fatalf("record a's pull request merged: %v", err)
	}
	rows := r.taskRows()
	after := tasksPlan{order: []string{"a", "x", "b"}, steps: map[string]string{"a": steps, "x": steps, "b": steps},
		needs: map[string][]string{"b": {"a"}}}
	r.document("plan.md", r.planText(after))
	if status, body := r.registerPlan(artifact, 2); status != http.StatusOK {
		t.Fatalf("version 2 adds b, which needs done and merged a: %d %s, want 200", status, body)
	}
	if version, row := planVersionInForce(t, r), r.taskRows()["a"]; version != 2 || !reflect.DeepEqual(row, rows["a"]) {
		t.Fatalf("version 2 changed a's standing: before=%+v after=%+v version=%d", rows["a"], row, version)
	}
	var pr *record.PullRequest
	var mergeRuns int
	if err := store.Transact(t.Context(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if pr, err = record.NewStore().PullRequestByNumber(ctx, tx, liveRepo, merged.Number); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `select count(*) from step_starts where issue = $1 and task = 'a' and kind = $2`, r.key, record.PlaceMerge).Scan(&mergeRuns)
	}); err != nil {
		t.Fatal(err)
	}
	if pr == nil || pr.State != record.PullRequestMerged || pr.MergeSHA != merged.MergeSHA || pr.HeadSHA != merged.HeadSHA {
		t.Fatalf("a's pull request after version 2 is %+v, want it merged at %s as it was recorded", pr, merged.MergeSHA)
	}
	if mergeRuns != 0 {
		t.Fatalf("version 2 opened %d merge runs of done a, want none: its merge is on main", mergeRuns)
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
