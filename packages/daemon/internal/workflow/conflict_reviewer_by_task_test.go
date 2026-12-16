package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A read of GitHub's answer for a pull request at its conflicting head weighs the reviewer of the
// pull request's own task (ConflictReviewer, which the daemon's conflictReadsHeadChecks reads): where
// claims go by task, the reviewer's row where the task whose branch the pull request is on stands,
// gated on the phase that task stands in; never the reviewer's row now, which is the row of
// whichever task's reviewer entered last, nor the phase the issue stands in, which is the phase of
// whichever running task comes first in today's order. On roundKey's plan (roundIssue), b's
// reviewer-2 handed off at the conflicting head at entry 1, and a's reviewer at another head at
// entry 2. Each pull request is on the branch its task's start gave it. With both tasks at their
// reviewer's step, b's pull request needs the whole answer and a's does not. With a back at its
// tester's step, the issue stands in testing, and b's pull request still needs it, while a's is of
// a round that stands in no review. A plan of one task reads its running step's own row too
// (taskReviewer, record.RoleRowAt): here a's step at place 3, whose reviewer reviewed another head,
// not the reviewer's row now, which is the row of a step a later version took off a's line and
// holds the conflicting head. A run with no plan rows weighs the reviewer's row now at the issue's
// phase, as before.
//
// The fault it catches is the head weighed against another task's or removed step's report.
// The control is taskReviewer selecting the reviewer row with the highest Entry in rows instead
// of phaseRowIn(rows, s.issue, s.walk, claim.RoleReviewer), leaving s.at() unchanged.
// b's pull request then needs no whole answer while a's reviewer entered last, and a's one task
// needs it when the removed step's row holds the higher entry.
func TestAConflictingHeadIsWeighedAgainstTheReviewerOfItsOwnTask(t *testing.T) {
	t.Parallel()
	reviewed := func(task string, place int, entry int64, head string) record.PhaseRow {
		return record.PhaseRow{Issue: roundKey, Role: claim.RoleReviewer, StepTask: task, StepPlace: place, Entry: entry,
			HandoffRecord: "review", HandoffVersion: 1, HandoffCommit: head}
	}
	pull := func(branch string) record.PullRequest {
		return record.PullRequest{Issue: roundKey, Repo: "acme/widgets", Number: 86, Branch: branch, State: record.PullRequestOpen,
			HeadSHA: "conflicting", ConflictingHead: "conflicting"}
	}
	weigh := func(t *testing.T, records taskRecords, pr record.PullRequest) (bool, bool) {
		t.Helper()
		reviewer, reviewing, err := ConflictReviewer(context.Background(), records, nil, pr)
		if err != nil {
			t.Fatalf("ConflictReviewer: %v", err)
		}
		return reviewing, reviewing && classify.ReviewedConflictingHead(&reviewer, &pr)
	}
	rows := []record.PhaseRow{reviewed("b", 3, 1, "conflicting"), reviewed("a", 3, 2, "earlier")}
	for _, tc := range []struct {
		name      string
		aAt, bAt  int
		task      string
		reviewing bool
		needed    bool
	}{
		{"b's pull request while a's reviewer entered last", 3, 3, "b", true, true},
		{"a's pull request, whose reviewer reviewed another head", 3, 3, "a", true, false},
		{"b's pull request while a's tester stands first", 2, 3, "b", true, true},
		{"a's pull request while a stands at its tester's step", 2, 3, "a", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue, stored := roundIssue(t, tc.aAt, tc.bAt)
			records := taskRecordsAt(t, issue, stored, rows)
			task, found := records.plan.TaskOf(tc.task)
			if !found {
				t.Fatalf("%s's plan holds no task %s", roundKey, tc.task)
			}
			reviewing, needed := weigh(t, records, pull(task.BranchOf(roundKey)))
			if reviewing != tc.reviewing || needed != tc.needed {
				t.Errorf("%s standing in %s: the round of task %s's pull request reviews %t and needs the whole answer %t, want %t and %t",
					roundKey, issue.Phase, tc.task, reviewing, needed, tc.reviewing, tc.needed)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		stored *record.StoredPlan
		rows   []record.PhaseRow
		needed bool
	}{
		{"a plan of one task", &record.StoredPlan{
			Tasks: []record.PlanTask{{Task: "a", State: record.TaskRunning, Place: stepPlace(3)}},
			Steps: map[string][]record.PlanStep{"a": roundSteps("a", 1)},
		}, []record.PhaseRow{reviewed("a", 3, 1, "earlier"), reviewed("a", 4, 2, "conflicting")}, false},
		{"a run with no plan rows", nil, []record.PhaseRow{reviewed(defaultTask, 5, 1, "earlier"), reviewed(defaultTask, 5, 2, "conflicting")}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			issue := record.Issue{Key: roundKey, Project: "legion", Phase: phase.Reviewing, Generation: 1}
			reviewing, needed := weigh(t, taskRecordsAt(t, issue, tc.stored, tc.rows), pull("legion/"+roundKey))
			if !reviewing || needed != tc.needed {
				t.Errorf("the round of %s's pull request reviews %t and needs the whole answer %t, want true and %t", roundKey, reviewing, needed, tc.needed)
			}
		})
	}
}
