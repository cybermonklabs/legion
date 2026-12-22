package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// twoMergesPlan is an owner's plan of two tasks that each merge by itself: a and b need nothing and
// no task needs them, each runs `implementer reviewer`.
var twoMergesPlan = tasksPlan{order: []string{"a", "b"}, needs: map[string][]string{"a": nil, "b": nil},
	steps: map[string]string{"a": "implementer reviewer", "b": "implementer reviewer"}}

// The records of an issue whose plan merges twice, as `dispatch steps` (GET
// /api/v1/issues/{key}/steps) and `dispatch plans` (GET /api/v1/projects/{key}/plans) read them,
// through the whole daemon over the real Dispatch of this package's tests: a and b each merge by
// itself, each through its own pull request, and each retro rates the plan. The read of the issue's
// steps holds, for each task, one retro and one merge, each naming its own task and the pull request
// its implementer opened; the read of the project lists the issue with two ratings. The single merge
// of an owner's plan and the default steps' merge are read the same way by the v-records test
// (TestTheTwoReadsHoldEachStepAndEachGivenRating), which counts one rating for each.
//
// The fault it catches is a record that names another task's pull request, as a lookup of the
// issue's pull requests by their sorted branches rather than by the run's own task names a's for b
// (its control: that lookup, run as an overlay, under which b's records name a's pull request). The
// control here deletes b's merge record from Dispatch's store, and the same assertion must then fail
// naming it.
func TestTheRecordsOfTwoMergesNameEachTasksRetroMergerAndPullRequest(t *testing.T) {
	t.Parallel()
	r := newTasksRig(t, false)
	r.giveTasksPlan(twoMergesPlan)
	r.openGate(phase.Implementing)
	starts := r.takeStarts("a", "b")
	for _, task := range []string{"a", "b"} {
		step, _ := taskStepOf(starts[task].prompt)
		r.workStep(starts[task].agent, step)
	}
	pulls := map[string]int{}
	for len(pulls) < 2 {
		c, step := r.nextStep("the next step of " + r.key)
		if phase.Phase(step.phase) != phase.Merging {
			r.workStep(c, step)
			continue
		}
		pulls[step.task] = r.mergeTaskOf(step)
	}
	r.waitPhase(phase.Done)
	r.done = true
	if pulls["a"] == pulls["b"] {
		t.Fatalf("a and b merged one pull request, #%d; want one of each", pulls["a"])
	}

	var last error
	if !testwait.Holds(stepRecordsWait, time.Second, func() bool {
		read, err := r.readStepsOf(r.key)
		if last = err; err == nil {
			last = twoMergesHold(read, pulls)
		}
		if last == nil {
			last = r.twoRatingsHold()
		}
		return last == nil
	}) {
		t.Fatalf("within %s the reads of %s do not hold: %v\n%s", stepRecordsWait, r.key, last, r.diagnose())
	}

	t.Run("control", func(t *testing.T) {
		read, err := r.readStepsOf(r.key)
		if err != nil {
			t.Fatalf("read %s's steps before the delete: %v", r.key, err)
		}
		at := slices.IndexFunc(read.records(), func(rec stepRecordRead) bool { return rec.Task == "b" && rec.Kind == "merge" })
		if at < 0 {
			t.Fatalf("the read of %s holds no merge record of task b, so the control deletes nothing", r.key)
		}
		r.deleteNode(read.records()[at].ID)
		if read, err = r.readStepsOf(r.key); err != nil {
			t.Fatalf("read %s's steps after the delete: %v", r.key, err)
		}
		err = twoMergesHold(read, pulls)
		if want := "no merge record of task b"; err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("the assertion over a read without b's merge record = %v, want an error saying %q", err, want)
		}
	})
}

// twoMergesHold says whether read, the read of an issue's steps, holds for each of a and b one retro
// and one merge, each naming its task and its own pull request, pulls[task] of the rig's
// repository; the error names the first record that is missing or wrong.
func twoMergesHold(read stepRecordsRead, pulls map[string]int) error {
	records := read.records()
	for _, task := range []string{"a", "b"} {
		for _, kind := range []string{"retro", "merge"} {
			var of []stepRecordRead
			for _, rec := range records {
				if rec.Task == task && rec.Kind == kind {
					of = append(of, rec)
				}
			}
			switch {
			case len(of) == 0:
				return fmt.Errorf("the read holds no %s record of task %s", kind, task)
			case len(of) > 1:
				return fmt.Errorf("the read holds %d %s records of task %s, want one", len(of), kind, task)
			}
			rec := of[0]
			if rec.Repo == nil || !strings.EqualFold(*rec.Repo, liveRepo) || rec.PullRequest == nil || *rec.PullRequest != pulls[task] {
				return fmt.Errorf("the %s record of task %s names the pull request %s, want %s#%d", kind, task, rec.pullRequestName(), liveRepo, pulls[task])
			}
		}
	}
	return nil
}

// twoRatingsHold says whether the read of the project's finished issues lists the rig's issue with
// the two ratings its two retros gave.
func (r *tasksRig) twoRatingsHold() error {
	read, err := r.readPlans()
	if err != nil {
		return err
	}
	at := slices.IndexFunc(read.Issues, func(issue finishedIssueRead) bool { return issue.Issue == r.key })
	switch {
	case at < 0:
		return fmt.Errorf("the read of %s lists no finished issue %s", r.cfg.Project, r.key)
	case len(read.Issues[at].Ratings) != 2:
		return fmt.Errorf("%s lists %d ratings, want 2: %+v", r.key, len(read.Issues[at].Ratings), read.Issues[at].Ratings)
	}
	return nil
}

// mergeTaskOf is the merge of the pull request of step's task, one of the plan's tasks that merge,
// as mergeOf makes it, without waiting for the issue to end, which an earlier merge does not end;
// it answers the pull request's number.
func (r *tasksRig) mergeTaskOf(step taskStep) int {
	t := r.t
	t.Helper()
	number := r.openPullOf(step.branch)
	if number == 0 {
		t.Fatalf("the merger of task %s is given its merge with no pull request open on %s", step.task, step.branch)
	}
	head := r.repo.Head(t, step.branch)
	var merge struct {
		SHA string `json:"sha"`
	}
	r.hub(step.task, http.MethodPost, "/repos/"+liveRepo+"/merges", map[string]string{"base": "main", "head": step.branch,
		"commit_message": fmt.Sprintf("Merge pull request #%d from %s", number, step.branch)}, http.StatusCreated, &merge)
	r.hub(step.task, http.MethodPatch, fmt.Sprintf("/repos/%s/pulls/%d", liveRepo, number), map[string]string{"state": "closed"}, http.StatusOK, nil)
	r.githubMu.Lock()
	r.merged[number] = merge.SHA
	r.githubMu.Unlock()
	payload, err := json.Marshal(map[string]string{
		"action": "closed", "kind": "pr", "repo": liveRepo, "number": strconv.Itoa(number), "merged": "true",
		"merge_commit_sha": merge.SHA, "head_sha": head, "base_ref": "main", "head_ref": step.branch, "head_repo": liveRepo,
		"updated_at": time.Now().UTC().Format(time.RFC3339),
	})
	if err != nil {
		t.Fatal(err)
	}
	r.publish(fmt.Sprintf("%s.pr.%d", intake.GitHubRepositoryPrefix(r.issueRepo()), number), "github", fmt.Sprintf("pr-%d-merged", number), string(payload))
	return number
}
