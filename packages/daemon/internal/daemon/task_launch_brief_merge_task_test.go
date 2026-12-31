package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// In a plan that names its merge tasks, only the agent of a task that a merge task delivers is told to
// prepare or reuse its pull request, and only if its work changes the repository. A joined task gets
// the results it joins with that line. Its checker, the merge task, other tasks, a task that already
// has its pull request and a plan without named merge tasks get no such line.
func TestOnlyTheTaskAMergeTaskDeliversIsToldToPrepareItsPullRequest(t *testing.T) {
	t.Parallel()
	const issue, head = "ACME-7", "0123456789abcdef0123456789abcdef01234567"
	const told = "\n\nTask deliver-e delivers your work. If your work changes the repository, prepare or reuse its pull request before reporting."
	plan := func(mode string) *dispatch.WorkflowPlan {
		return &dispatch.WorkflowPlan{MergeMode: mode, Tasks: []dispatch.WorkflowTask{
			{ID: "d", Role: "implementer"},
			{ID: "f", Role: "implementer"},
			{ID: "e", Role: "implementer", Needs: []string{"d", "f"}},
			{ID: "e-review", Role: "reviewer", Attests: []string{"e"}},
			{ID: "deliver-e", Role: "merger", MergeOf: "e"},
		}}
	}
	joined := []dispatch.WorkflowDependencyInput{
		{Issue: issue, TaskKey: issue + "/plan-md#d@1", Revision: strings.Repeat("d", 40)},
		{Issue: issue, TaskKey: issue + "/plan-md#f@1", Revision: strings.Repeat("f", 40)},
	}
	for _, tc := range []struct {
		name, task, role, mode string
		pull                   int
		inputs                 []dispatch.WorkflowDependencyInput
		told                   bool
	}{
		{name: "the joined task its merge task delivers", task: "e", role: "implementer", mode: dispatch.ExplicitMerges, inputs: joined, told: true},
		{name: "a task no merge task delivers", task: "f", role: "implementer", mode: dispatch.ExplicitMerges},
		{name: "the checker of the delivered task", task: "e-review", role: "reviewer", mode: dispatch.ExplicitMerges},
		{name: "the merge task", task: "deliver-e", role: "merger", mode: dispatch.ExplicitMerges},
		{name: "the delivered task with its pull request", task: "e", role: "implementer", mode: dispatch.ExplicitMerges, pull: 17, inputs: joined},
		{name: "the delivered task without named merge tasks", task: "e", role: "implementer", inputs: joined},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key := issue + "/plan-md#" + tc.task + "@1"
			got, err := renderTaskLaunchBrief(dispatch.WorkflowSnapshot{Issue: issue, Plan: plan(tc.mode)},
				dispatch.WorkflowAttempt{ID: "a1", TaskKey: key, Definition: dispatch.WorkflowTask{ID: tc.task, Role: tc.role, DependencyInputs: tc.inputs}},
				store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: issue, Task: key, Attempt: "a1", Launch: 1}},
				report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: head, PullRequest: tc.pull}}, taskTextOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := 0
			if tc.told {
				want = 1
			}
			if strings.Count(got, told) != want || strings.Count(got, "pull request before reporting") != want {
				t.Fatalf("the brief says %d times that deliver-e delivers the work and %d times to prepare a pull request, want %d of each:\n%s",
					strings.Count(got, told), strings.Count(got, "pull request before reporting"), want, got)
			}
			for _, input := range tc.inputs {
				if want := "\n\nRequired result from " + issue + " (" + input.TaskKey + ") at " + input.Revision + "."; !strings.Contains(got, want) {
					t.Errorf("the brief omits the joined result %q:\n%s", want, got)
				}
			}
		})
	}
}
