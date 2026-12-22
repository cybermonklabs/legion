package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const joinTextKey = "LEGION-208"

// textTask is a task of the plans the text of a first step is read from: its id, the tasks it needs,
// the role of each of its steps (an implementer's step is of the type implementation, a reviewer's
// of the type review), the needs whose join GitHub refused as a conflict and whether its join
// branch did not merge into its branch.
type textTask struct {
	id        string
	needs     []string
	roles     []string
	conflicts []string
	unmerged  bool
}

// textPlan is the plan of joinTextKey that holds tasks: the first holds the issue's own branch and
// each other legion/<joinTextKey>.<id>.
func textPlan(tasks ...textTask) *record.StoredPlan {
	stored := &record.StoredPlan{Version: record.PlanVersion{Issue: joinTextKey, Generation: 1, Version: 1}, Steps: map[string][]record.PlanStep{}}
	for i, task := range tasks {
		branch := "legion/" + joinTextKey
		if i > 0 {
			branch += "." + task.id
		}
		stored.Tasks = append(stored.Tasks, record.PlanTask{Issue: joinTextKey, Generation: 1, Task: task.id, Needs: task.needs, Branch: branch,
			JoinConflicts: task.conflicts, JoinUnmerged: task.unmerged, State: record.TaskRunning})
		for place, role := range task.roles {
			typ := plan.TypeImplementation
			if role == "reviewer" {
				typ = plan.TypeReview
			}
			stored.Steps[task.id] = append(stored.Steps[task.id], record.PlanStep{Issue: joinTextKey, Generation: 1, Task: task.id, Position: place + 1,
				Role: role, Type: typ, AgentKey: task.id})
		}
	}
	return stored
}

// stepText is the daemon's lines of the task of the worker of step place of task id of stored
// (placeText).
func stepText(t *testing.T, stored *record.StoredPlan, id string, place int) string {
	t.Helper()
	return placeText(t, stored, id, stepPlace(place))
}

// placeText is the daemon's lines of the task of the worker of place of task id of stored, as the
// engine composes them (standingText, over what the plan tells the task, planToldOf), with the
// task's working copy under /work: the walk of the task as the engine reads it from the plan
// (walkOfTask, with the task that merges, record.StoredPlan.MergingTask), at place, in the phase
// place derives (record.PhaseAt).
func placeText(t *testing.T, stored *record.StoredPlan, id string, place record.TaskPlace) string {
	t.Helper()
	issue := record.Issue{Key: joinTextKey, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Phase: phase.Implementing}
	row, ok := stored.TaskOf(id)
	if !ok {
		t.Fatalf("the plan holds no task %s", id)
	}
	merging, _ := stored.MergingTask()
	w := walkOfTask(joinTextKey, stored, row, merging)
	w.Place = place
	issue.Phase = record.PhaseAt(w.Line, w.Place, record.TaskRunning)
	told, err := planToldOf(issue, stored, id)
	if err != nil {
		t.Fatal(err)
	}
	dir := func(name string, _ ghrepo.Repository) string { return "/work/" + name }
	at, err := standingText(issue, dir, w, nil, told, nil)
	if err != nil {
		t.Fatal(err)
	}
	return at.lines
}

// holds fails the test unless text holds want.
func holds(t *testing.T, who, text, want string) {
	t.Helper()
	if !strings.Contains(text, want) {
		t.Fatalf("the %s's task = %q,\nwant it to hold %q", who, text, want)
	}
}
