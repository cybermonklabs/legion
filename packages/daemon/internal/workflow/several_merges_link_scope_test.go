package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A pull request on no task's branch, as a pull request the issue links is, of a plan of three
// tasks two of which merge (a by itself, and c, which needs a and b and which no task needs) is read
// on the task that stands where the issue stands (standingScopeOn), here a, the one started task.
// The read is not refused because the plan holds no one task that merges. Before that fix every
// fact of such a link (its read, merge or close) failed in pullRequestScopeIn, so a link that held
// the close could not reach the recheck of the tasks' own merges (S5's single-node control,
// 2026-12-22 11:43-11:52Z: "its plan of 3 tasks holds no one task that merges"). A pull request on
// a task's own branch is still read on that task. The control is the plan with one merging task
// (a does not merge by itself), where the same pull request is read on the task that merges, c.
func TestALinkedPullRequestOfAPlanOfSeveralMergesIsReadOnTheStandingTask(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Generation: 1}
	steps := func(task string) []record.PlanStep {
		return []record.PlanStep{
			{Task: task, Position: 1, Role: "implementer", Type: "implementation"},
			{Task: task, Position: 2, Role: "tester", Type: "testing"},
		}
	}
	planOf := func(aMerges bool) *record.StoredPlan {
		return &record.StoredPlan{
			Tasks: []record.PlanTask{
				{Task: "a", Merges: aMerges, State: record.TaskRunning, Place: stepPlace(1), Branch: "legion/LEGION-208"},
				{Task: "b", State: record.TaskWaiting},
				{Task: "c", Needs: []string{"a", "b"}, State: record.TaskWaiting},
			},
			Steps: map[string][]record.PlanStep{"a": steps("a"), "b": steps("b"), "c": steps("c")},
		}
	}
	link := record.PullRequest{Branch: "feature/linked-elsewhere", Number: 77}

	several := planOf(true)
	if got := several.MergingTasks(); len(got) != 2 {
		t.Fatalf("merging tasks of the plan = %v, want two (a and c)", got)
	}
	s, err := pullRequestScopeIn(issue, several, link)
	if err != nil {
		t.Fatalf("the linked pull request's scope on a plan of several merges: %v", err)
	}
	if s.walk.Task != "a" {
		t.Fatalf("the linked pull request is read on task %q, want a, the task that stands where the issue stands", s.walk.Task)
	}
	own := record.PullRequest{Branch: "legion/LEGION-208", Number: 41}
	if s, err := pullRequestScopeIn(issue, several, own); err != nil || s.walk.Task != "a" {
		t.Fatalf("a's own pull request is read on %q (%v), want a", s.walk.Task, err)
	}

	one := planOf(false)
	if got := one.MergingTasks(); len(got) != 1 || got[0] != "c" {
		t.Fatalf("merging tasks of the control plan = %v, want [c]", got)
	}
	if s, err := pullRequestScopeIn(issue, one, link); err != nil || s.walk.Task != "c" {
		t.Fatalf("on a plan of one merging task the linked pull request is read on %q (%v), want c, the task that merges", s.walk.Task, err)
	}
	if _, err := mergingScopeOn(issue, several); err == nil || !strings.Contains(err.Error(), "holds no one task that merges") {
		t.Fatalf("mergingScopeOn on a plan of several merges = %v, want its refusal (this test's premise)", err)
	}
}
