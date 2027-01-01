package daemon

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestTaskLaunchRevisionFromReportedNeeds(t *testing.T) {
	t.Parallel()
	aHead, bHead := strings.Repeat("a", 40), strings.Repeat("b", 40)
	a, b := dispatch.WorkflowInput{Attempt: "a"}, dispatch.WorkflowInput{Attempt: "b"}
	for _, tc := range []struct {
		name          string
		workspace     *string
		inputs        []dispatch.WorkflowInput
		bInputs       []dispatch.WorkflowInput
		launchedIn    string
		reportedIn    string
		delivered     bool
		priorRevision string
		want          string
	}{
		{name: "one commit", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a},
			launchedIn: "example/other", reportedIn: "Example/Project", want: aHead},
		{name: "different commits with no cover", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a, b}},
		{name: "one input contains the other", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a, b},
			bInputs: []dispatch.WorkflowInput{a}, want: bHead},
		{name: "delivered input", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a}, delivered: true},
		{name: "other repository", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a}, launchedIn: "example/other"},
		{name: "shared issue folder", inputs: []dispatch.WorkflowInput{a}},
		{name: "prior launch", workspace: new("worktree"), inputs: []dispatch.WorkflowInput{a}, priorRevision: bHead, want: bHead},
		{name: "attestation takes precedence", workspace: new("worktree"),
			inputs: []dispatch.WorkflowInput{a, {Attempt: "b", Attests: true}}, want: bHead},
	} {
		t.Run(tc.name, func(t *testing.T) {
			source := dispatch.WorkflowAttempt{
				ID: "a", Delivered: tc.delivered,
				Report: &report.Receipt{Launch: 1, Facts: report.Facts{Commit: aHead}},
			}
			if tc.launchedIn != "" {
				source.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{Repository: tc.launchedIn}}}
			}
			if tc.reportedIn != "" {
				source.Report.PullRequest = &report.ResultPullRequest{Repository: tc.reportedIn}
			}
			snapshot := dispatch.WorkflowSnapshot{Repository: new("example/project"), Attempts: []dispatch.WorkflowAttempt{
				source, {ID: "b", Inputs: tc.bInputs, Report: &report.Receipt{Facts: report.Facts{Commit: bHead}}},
			}}
			attempt := dispatch.WorkflowAttempt{
				Definition: dispatch.WorkflowTask{Role: "implementer", Workspace: tc.workspace}, Inputs: tc.inputs,
			}
			saved := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Launch: 1}}
			if tc.priorRevision != "" {
				attempt.Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &report.Placement{
					Workspace: "worktree", Repository: "example/project", Revision: tc.priorRevision,
				}}}
				saved.Launch = 2
			}
			binding, err := taskLaunchBinding(snapshot, attempt, dispatch.WorkflowTaskSlot{}, saved, "worker")
			if err != nil || binding.Revision != tc.want {
				t.Errorf("launch revision = %q with error %v, want %q", binding.Revision, err, tc.want)
			}
		})
	}
}
