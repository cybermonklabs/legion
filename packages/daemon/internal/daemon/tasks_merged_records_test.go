package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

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
	pulls := make(map[string]int, len(twoMergesPlan.order))
	for _, task := range twoMergesPlan.order {
		reviewer, review := r.earlyMergeStep(task, phase.Reviewing)
		r.review(reviewer, review)
		retro, rating := r.earlyMergeStep(task, phase.Retro)
		r.retroOf(retro, rating)
		merger, merge := r.earlyMergeStep(task, phase.Merging)
		pulls[task], _ = r.completeAndPublishEarlyMerge(merger, merge)
		merger.endTurn()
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
