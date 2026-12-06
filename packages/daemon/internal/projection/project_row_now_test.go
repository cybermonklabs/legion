package projection

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Rows that hold several of one role, of an issue whose run has no plan rows, are served from the
// role's one row, of several the one with the highest entry (record.NoPlanRowsRowOf): the served
// entry is that row's, and so is the served worker's handoff record, whichever of the rows comes
// first or last. Here the implementer's row of step 3 is its latest row, with no report yet, and
// then its row of step 1, whose entry stands above step 3's, which holds a report. The rows are
// handed to the state as the store's AllPhases would answer them.
func TestTheStateServesARolesRowNow(t *testing.T) {
	t.Parallel()
	implementer := claim.Token("legion-legion-legion-208-implementer")
	at := func(minute int) time.Time { return time.Date(2026, 11, 22, 7, minute, 0, 0, time.UTC) }
	for _, tc := range []struct {
		name  string
		rows  []record.PhaseRow
		entry int64
	}{
		{"step 3's row is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 1, EntryRaisedAt: at(1),
				HandoffRecord: "implement-1", HandoffVersion: 1},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3, Entry: 3, EntryRaisedAt: at(3)},
		}, 3},
		{"step 1's row is the highest", []record.PhaseRow{
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 4, EntryRaisedAt: at(4)},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 3, Entry: 3, EntryRaisedAt: at(3),
				HandoffRecord: "implement-2", HandoffVersion: 2},
		}, 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := projectionStore{
				issues: []record.Issue{{Key: "LEGION-208", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main",
					GitHubRepo: "acme/widgets", Tree: "LEGION-208", Status: "in_progress", Phase: phase.Implementing, Generation: 1}},
				phases: map[string][]record.PhaseRow{"LEGION-208": tc.rows},
			}
			got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Claims: []supervise.Claim{
				{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_implementer"},
			}, Now: projectedAt})
			if err != nil {
				t.Fatalf("Project: %v", err)
			}
			issue := got.Issues["LEGION-208"]
			if issue.PhaseEntry != tc.entry {
				t.Errorf("the served phase entry = %d, want %d, the entry of the implementer's latest row", issue.PhaseEntry, tc.entry)
			}
			worker, served := issue.Workers[claim.RoleImplementer]
			if !served {
				t.Fatal("the implementer is served no worker")
			}
			if worker.HandoffRecord != nil {
				t.Errorf("the served implementer's handoff record = %+v, want none, as its latest row holds none", worker.HandoffRecord)
			}
		})
	}
}

// A plan of two tasks, a and then b, which needs a and so is the one task that merges
// (record.StoredPlan.MergingTask): the issue's view is of b, whose pull request it shows, so the
// implementer is shown with the handoff record of its row of b's step and the pull request with
// the decision of the reviewer's row of b's step, though each role's row of a's step stands above
// its row of b's at a later entry. The rows are handed to the state as the store's AllPhases would
// answer them.
//
// The faults it catches are a view that reads a role's latest row whatever task it is of, through
// the row of each role (stateTask.row), through the row a worker is shown with (listIssues) or
// through the reviewer's row the decision is read from (each shows a's handoff record or a's
// decision), and a view of no task for a plan of several tasks whose one task merges (it shows no
// row's handoff record and no decision).
func TestAPlanOfTwoTasksShowsTheRowsOfTheTaskThatMerges(t *testing.T) {
	t.Parallel()
	implementer := claim.Token("legion-legion-legion-208-implementer")
	reviewer := claim.Token("legion-legion-legion-208-reviewer")
	step := func(position int) record.TaskPlace {
		return record.TaskPlace{Kind: record.PlaceStep, Position: position}
	}
	store := projectionStore{
		issues: []record.Issue{{Key: "LEGION-208", Project: "LEGION", Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: "LEGION-208", Status: "needs_review", Phase: phase.Reviewing, Generation: 1}},
		phases: map[string][]record.PhaseRow{"LEGION-208": {
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "a", StepPlace: 1, Entry: 6,
				HandoffRecord: "implement-a", HandoffVersion: 3},
			{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, StepTask: "b", StepPlace: 1, Entry: 4,
				HandoffRecord: "implement-b", HandoffVersion: 2},
			{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewer, StepTask: "a", StepPlace: 3, Entry: 5,
				Decision: &record.ReviewDecision{State: "changes_requested", Head: "head-a"}},
			{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: reviewer, StepTask: "b", StepPlace: 3, Entry: 3,
				Decision: &record.ReviewDecision{State: "approved", Head: "head-b"}},
		}},
		planTasks: []record.PlanTask{
			{Issue: "LEGION-208", Generation: 1, Task: "a", State: record.TaskRunning, Place: step(1)},
			{Issue: "LEGION-208", Generation: 1, Task: "b", Needs: []string{"a"}, State: record.TaskRunning, Place: step(3)},
		},
		pullRequests: map[string]*record.PullRequest{"LEGION-208": {Issue: "LEGION-208", Task: "b", Number: 42, HeadSHA: "head-b"}},
	}
	got, err := Project(context.Background(), Inputs{Store: store, Project: "LEGION", Claims: []supervise.Claim{
		{Token: implementer, Issue: "LEGION-208", Role: claim.RoleImplementer, State: supervise.StateIdle, Session: "ses_implementer"},
	}, Now: projectedAt})
	if err != nil {
		t.Fatalf("Project: %v", err)
	}
	issue := got.Issues["LEGION-208"]
	worker, served := issue.Workers[claim.RoleImplementer]
	if !served {
		t.Fatal("the implementer is served no worker")
	}
	if handoff := worker.HandoffRecord; handoff == nil || handoff.ID != "implement-b" || handoff.Version != 2 {
		t.Errorf("the served implementer's handoff record = %+v, want implement-b at version 2, its row's of b's step", handoff)
	}
	if pr := issue.PullRequest; pr == nil || pr.ReviewDecision != "approved" {
		t.Errorf("the served pull request = %+v, want the decision approved, the reviewer's row's of b's step", pr)
	}
}
