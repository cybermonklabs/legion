package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A V34 process the task import captured keeps its task on its claim through a later project release. The import
// records each captured launch with the claim's token as its agent (legacyTaskWorkflow.launches). A project release
// closes and reopens the task (projectReleaser.stopClaims), so the roster takes it again in an attempt linked to the
// imported one, and it names that attempt's worker from the linked attempt's last launch (taskAgentKey). That worker
// must be the claim that ran the task, not a claim named after its token.
func TestATaskTheImportCapturedStaysOnItsClaimAfterALaterProjectRelease(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	for _, tc := range []struct {
		name  string
		role  claim.Role
		agent string
		want  string
	}{
		{name: "root architect of a task its owner runs", role: claim.RoleArchitect, agent: "owner", want: string(claim.RoleArchitect)},
		{name: "implementer", role: claim.RoleImplementer, agent: string(claim.RoleImplementer), want: string(claim.RoleImplementer)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			captured := mustClaimToken(t, issue, tc.role)
			task := dispatch.WorkflowTask{ID: "build", Role: string(claim.RoleImplementer), Agent: tc.agent}
			// The imported attempt, as the import wrote it for the captured process, and as the release's reopen left it.
			imported := dispatch.WorkflowAttempt{ID: "imported", TaskKey: "build", PlanID: "plan", Definition: task,
				Launches: []dispatch.WorkflowLaunch{{Number: 1, Agent: string(captured), Retired: true}}}
			reopened := dispatch.WorkflowAttempt{ID: "reopened", TaskKey: "build", PlanID: "plan", Definition: task,
				Previous: imported.ID, Current: true}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Plan: &dispatch.WorkflowPlan{ID: "plan", Tasks: []dispatch.WorkflowTask{task}},
				Attempts: []dispatch.WorkflowAttempt{imported, reopened}}
			if got := taskAgentKey(snapshot, imported); got != tc.want {
				t.Fatalf("the premise: the imported attempt names agent %q, want %q", got, tc.want)
			}
			if got := taskAgentKey(snapshot, reopened); got != tc.want {
				t.Errorf("after a later project release the roster names agent %q for the task, want %q, the agent of claim %s whose process the import captured",
					got, tc.want, captured)
			}
		})
	}
}
