package daemon

import (
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/taskbranch"
)

func TestTheVerificationNoticeNamesTheBranchTheTaskRecorded(t *testing.T) {
	t.Parallel()
	const key = "LEGION-214"
	snapshot := dispatch.WorkflowSnapshot{Issue: key,
		Plan:  &dispatch.WorkflowPlan{ID: "plan", Generation: 1, Tasks: []dispatch.WorkflowTask{{ID: "renamed", Role: "implementer", Merges: new(false)}}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "renamed", Key: "default/source", Role: "implementer", Attempt: "attempt"}},
		Attempts: []dispatch.WorkflowAttempt{{ID: "attempt", Task: "renamed", TaskKey: "default/source", PlanID: "plan",
			Definition: report.AttemptPlanTask{ID: "renamed", Role: "implementer"}}}}
	if got := nonmergingIssueBranches(snapshot, nil); len(got) != 1 || got[0].branch != taskbranch.Of(key, "renamed", 1) {
		t.Fatalf("the branches of a task with no recorded launch = %+v, want the branch of its id", got)
	}
	branch := taskbranch.Of(key, "source", 1)
	recorded := []taskbranch.Launch{{TaskKey: "default/source", Attempt: "attempt", Branch: &branch}}
	if got := nonmergingIssueBranches(snapshot, recorded); len(got) != 1 || got[0].branch != branch {
		t.Errorf("the branches of a renamed task = %+v, want the branch its launch recorded, %s", got, branch)
	}
}
