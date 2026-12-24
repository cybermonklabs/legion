package workflow

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
			reviewing, needed := weigh(t, taskRecordsAt(t, issue, stored, rows), pull("legion/"+roundKey+"."+tc.task))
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
