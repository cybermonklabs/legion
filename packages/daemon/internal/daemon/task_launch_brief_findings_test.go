package daemon

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
)

// The tester and the reviewer of A both failed it in one round. The attempt that returns A names each
// finding of that round once, as a report of the issue, with the report's task and summary.
func TestAReturnedTaskBriefNamesEachRoundFindingOnce(t *testing.T) {
	t.Parallel()
	snapshot := briefFindingsReturned(briefFindingsFailed())
	attempt, found := taskAttemptOf(snapshot, briefFindingsRepaired)
	if !found {
		t.Fatalf("the workflow lacks the returned attempt: %+v", snapshot.Attempts)
	}
	brief, err := renderTaskLaunchBrief(snapshot, attempt,
		store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: "a", Attempt: attempt.ID, Launch: 1}},
		report.Confirmation{Placement: &report.Placement{Repository: "acme/widgets", Revision: "1111111111111111111111111111111111111111"}},
		taskTextOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, once := range []string{
		"### Failure round findings",
		"Report t-report from task t.", "/api/v2/issues/" + snapshot.Issue + "/runs/" + briefFindingsTester + "/reports/t-report",
		"Test found that A fails the joined-input check.",
		"Report r-report from task r.", "/api/v2/issues/" + snapshot.Issue + "/runs/" + briefFindingsReviewer + "/reports/r-report",
		"Review found that A omits the required input validation.",
	} {
		if n := strings.Count(brief, once); n != 1 {
			t.Errorf("the returned brief carries %q %d times, want once:\n%s", once, n, brief)
		}
	}
	_, encoded, _ := strings.Cut(brief, "\n\nTask report identity: ")
	var identity reportTaskIdentity
	if err := json.Unmarshal([]byte(encoded), &identity); err != nil || identity.Run != briefFindingsRepaired {
		t.Fatalf("the returned brief names identity %q: %v", encoded, err)
	}
}

const (
	briefFindingsFailedRun = "1d9c2f43-6c53-4a59-9d61-3c1f0b8e2a01"
	briefFindingsTester    = "2e0d3a54-7d64-4b6a-8e72-4d2a1c9f3b12"
	briefFindingsReviewer  = "3f1e4b65-8e75-4c7b-9f83-5e3b2d0a4c23"
	briefFindingsRepaired  = "5b3a6d87-a097-4e9d-9ba5-7a5d4f2c6e45"
	briefFindingsTeamRun   = "7d5c8fa9-c2b9-4a0f-9dc7-9c7f6b4e8a67"
	briefFindingsRound     = "round-joined-head"
)

// briefFindingsFailed is the workflow after the tester and the reviewer of A both failed it: one
// settled failure round names A, and A's attempt holds its own report.
func briefFindingsFailed() dispatch.WorkflowSnapshot {
	const issue = custodyTestIssue
	checker := func(id, task, role, receipt, summary string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, Task: task, TaskKey: task, TeamRun: briefFindingsTeamRun, TeamProject: "LEGION",
			Definition: dispatch.WorkflowTask{ID: task, Role: role, Needs: []string{"a"}, Attests: []string{"a"}},
			Inputs:     []dispatch.WorkflowInput{{Attempt: briefFindingsFailedRun, Attests: true}},
			Report:     &report.Receipt{ID: receipt, Issue: issue, Run: id, Launch: 1, Facts: report.Facts{Summary: summary}},
			Decision:   "fail", Current: true}
	}
	return dispatch.WorkflowSnapshot{Issue: issue, Project: "LEGION", Revision: 12, Open: true, Status: "in_progress", Labeled: true,
		Admission: dispatch.WorkflowAdmission{Eligible: true},
		Plan: &dispatch.WorkflowPlan{ID: "plan", Generation: 1, Source: "plan", Tasks: []dispatch.WorkflowTask{
			{ID: "a", Role: "implementer", Needs: []string{}},
			{ID: "t", Role: "tester", Needs: []string{"a"}, Attests: []string{"a"}},
			{ID: "r", Role: "reviewer", Needs: []string{"a"}, Attests: []string{"a"}},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{
			{ID: "a", Key: "a", Role: "implementer", ReadinessRevision: 4, Attempt: briefFindingsFailedRun, TeamRun: briefFindingsTeamRun},
			{ID: "t", Key: "t", Role: "tester", ReadinessRevision: 5, Attempt: briefFindingsTester, TeamRun: briefFindingsTeamRun},
			{ID: "r", Key: "r", Role: "reviewer", ReadinessRevision: 5, Attempt: briefFindingsReviewer, TeamRun: briefFindingsTeamRun},
		},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: briefFindingsFailedRun, Task: "a", TaskKey: "a", TeamRun: briefFindingsTeamRun, TeamProject: "LEGION",
				Definition: dispatch.WorkflowTask{ID: "a", Role: "implementer", Needs: []string{}}, Inputs: []dispatch.WorkflowInput{},
				Report:  &report.Receipt{ID: "a-report", Issue: issue, Run: briefFindingsFailedRun, Launch: 1, Facts: report.Facts{Summary: "Implemented A."}},
				Current: true},
			checker(briefFindingsTester, "t", "tester", "t-report", "Test found that A fails the joined-input check."),
			checker(briefFindingsReviewer, "r", "reviewer", "r-report", "Review found that A omits the required input validation."),
		},
		FailureRounds: []dispatch.WorkflowFailureRound{{ID: briefFindingsRound, Inputs: []string{briefFindingsFailedRun},
			Members: []string{briefFindingsTester, briefFindingsReviewer}, Failed: []string{briefFindingsFailedRun},
			Reports: []string{"r-report", "t-report"}, Released: []string{}}},
	}
}

// briefFindingsReturned is the workflow after A returned: A's next attempt, in the same custody, holds
// both findings, and the failed attempt is history.
func briefFindingsReturned(source dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	returned := source
	returned.Revision++
	returned.Tasks, returned.Attempts = slices.Clone(source.Tasks), slices.Clone(source.Attempts)
	failed := &returned.Attempts[0]
	failed.Current = false
	returned.Attempts = append(returned.Attempts, dispatch.WorkflowAttempt{ID: briefFindingsRepaired, Task: "a", TaskKey: "a",
		TeamRun: failed.TeamRun, TeamProject: failed.TeamProject, Definition: failed.Definition,
		Previous: briefFindingsFailedRun, Inputs: []dispatch.WorkflowInput{},
		Findings: []string{"r-report", "t-report"}, Current: true})
	returned.Tasks[0].Attempt, returned.Tasks[0].ReadinessRevision = briefFindingsRepaired, 6
	return returned
}
