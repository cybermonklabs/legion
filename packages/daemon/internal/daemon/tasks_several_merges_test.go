// The whole-daemon tests of a plan of several merges (R12, R22): each test boots the daemon under
// the Kubernetes runtime's fake with a real git repository behind the fake GitHub, has the issue's
// owner give the plan through register_plan, and walks it (tasksRig, tasks_rig_test.go).
package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Tasks a and b each run `implementer reviewer`, and neither needs the other, so each merges by
// itself (R12): each walks to its own retro and its own merge on its own pull request, the first
// merge ends its task and not the issue, and the issue reaches done at the second (R22, mergeOf).
// Each task's pull request is merged into main, and main then holds the work of both.
//
// Its control: the plan check of the release before (plan.Supported with manySinks and
// manyMerges), under which register_plan refuses the plan.
func TestAPlanOfTwoMergingTasksMergesBoth(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b"}, steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"}})
	if r.merging != 2 {
		t.Fatalf("the rig counts %d tasks that merge, want a and b", r.merging)
	}
	r.openGate(phase.Implementing)
	r.walkFromGate()

	for _, task := range []string{"a", "b"} {
		if got := r.took(task, phase.Retro); got != 1 {
			t.Errorf("the walk took %d retros of task %s, want its own one", got, task)
		}
		if got := r.took(task, phase.Merging); got != 1 {
			t.Errorf("the walk took %d merges of task %s, want its own one", got, task)
		}
	}
	branches := map[string]string{"a": claim.IssueBranch(r.key), "b": claim.TaskBranch(r.key, "b")}
	var numbers []int
	for task, branch := range branches {
		number := 0
		for _, pull := range r.repo.PullRequests() {
			if pull.Head == branch {
				number = pull.Number
			}
		}
		if number == 0 {
			t.Fatalf("task %s has no pull request on %s", task, branch)
		}
		r.githubMu.Lock()
		_, merged := r.merged[number]
		r.githubMu.Unlock()
		if !merged {
			t.Errorf("task %s's pull request #%d on %s was not merged", task, number, branch)
		}
		numbers = append(numbers, number)
	}
	if numbers[0] == numbers[1] {
		t.Fatalf("tasks a and b share the pull request #%d, want one each", numbers[0])
	}
	main := r.repo.Head(t, "main")
	for _, task := range []string{"a", "b"} {
		if !r.ancestor(r.lasts[task], main) {
			t.Errorf("main at %s lacks the last commit %s of task %s", main, r.lasts[task], task)
		}
	}
	if states := r.taskStates(); states["a"] != record.TaskDone || states["b"] != record.TaskDone {
		t.Fatalf("the tasks stand %v once the issue is done, want both done", states)
	}
}

// An attester's failure that names only an input whose own pull request a person merged is refused
// (R7, R24): a says it merges, b does not, and c, which needs both, runs `tester` alone, so it
// attests both and merges as the task no task needs. Once a and b passed their steps, a waits at its
// merge's gate for c, and a person merges a's own pull request outside Legion's merge. C's test then
// fails a alone: the daemon refuses it, 409 FAILED_INPUTS_ON_MAIN with the reason that the failure
// is main's, and a does not go back to its implementer.
//
// The order is a person's merge and not a's own: a task that merges by itself merges only once
// each tester that reads it, and each tester of the inputs they read with it, passed (the core's
// taskAttested), so no tester's failure can name it after Legion's own merge of it at the same
// read. Its controls: the plan check of the release before, under which register_plan refuses the
// plan; and the core's rule 14c taken out (onMainFailure answering false), under which the failure
// is taken and a returns to its implementation step.
func TestAnAttestersFailureOfAnInputAPersonMergedIsRefused(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(tasksPlan{order: []string{"a", "b", "c"}, needs: map[string][]string{"c": {"a", "b"}},
		steps: map[string]string{"a": "implementer", "b": "implementer", "c": "tester"}, merges: map[string]bool{"a": true}})
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	steps := map[string]taskStep{}
	for _, id := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[id].prompt)
		steps[id] = step
		r.workStep(starts[id].agent, step)
	}
	tester, tested := r.nextStep("c's test")
	if tested.task != "c" || tested.phase != string(phase.Testing) {
		t.Fatalf("the step after a's and b's implementations is %+v, want c's test", tested)
	}
	r.personMerges(steps["a"].branch)
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool {
		var merged bool
		err := r.st.Pool().QueryRow(context.Background(), `select exists (select 1 from pull_requests
			where issue = $1 and branch = $2 and state = 'merged')`, r.key, steps["a"].branch).Scan(&merged)
		return err == nil && merged
	}) {
		t.Fatalf("the record never held a's pull request on %s merged after the person's merge", steps["a"].branch)
	}
	failsA := api.HandoffCompleteRequest{Summary: "a fails; b passes.", Commit: r.repo.Head(t, tested.branch), Verdict: "fail",
		FailedTasks: []string{"a"}, Report: r.report(tester.session, "test")}
	const words = "task c fails only implementation inputs [a], and the own pull request of each is merged, so its work is already on main: " +
		"the failure is main's, and no return can take that work back. Pass this step, and tell the architect what fails on main. Nothing was recorded."
	if status, body := r.complete(tester, failsA); status != http.StatusConflict || !strings.Contains(body, "FAILED_INPUTS_ON_MAIN") || !strings.Contains(body, words) {
		t.Fatalf("c's test failing a alone, whose own pull request a person merged = %d %s, want 409 FAILED_INPUTS_ON_MAIN saying %q", status, body, words)
	}
	if got, state := r.took("a", phase.Implementing), r.taskStates()["a"]; got != 1 || state != record.TaskRunning {
		t.Fatalf("task a after the refused failure took %d implementations and stands %q, want 1 and running at its gate: a's failure on main returns nothing", got, state)
	}
}

// personMerges merges the open pull request on branch as a person does on GitHub, outside Legion's
// merge: GitHub merges it into main and closes it, and Envoy relays its merge.
func (r *tasksRig) personMerges(branch string) {
	t := r.t
	t.Helper()
	number := r.openPullOf(branch)
	if number == 0 {
		t.Fatalf("a person merges the pull request on %s, which has none open", branch)
	}
	head := r.repo.Head(t, branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub("a person", http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, branch)}, http.StatusCreated, &merge)
	r.hub("a person", http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": head, "base_ref": "main", "head_ref": branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
}
