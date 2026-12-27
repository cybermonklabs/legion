package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// The three cases below read closesDelivered alone, on the package's shared deliveredSnapshot
// (task_close_test.go): an open issue whose pull request is a protected merge and whose one current
// check passed. Each case changes only the tasks and their attempts, so the task term alone decides.

// TestADeliveredTaskAsksTheClose is the control: closesDelivered must be able to say yes, or the two
// refusals below prove nothing.
func TestADeliveredTaskAsksTheClose(t *testing.T) {
	t.Parallel()
	if !closesDelivered(deliveredSnapshot("LEGION-802", nil)) {
		t.Fatalf("closesDelivered of an issue whose implementation is delivered and whose review pass stands = false, want true")
	}
}

// TestAnIssueWithNoTaskAsksNoClose is the first shape INFRA-9633's change 4 can take after the
// workflow import: the import drops a plan with no tasks (task_workflow_import.go, input.Plan = nil),
// so the snapshot has none.
func TestAnIssueWithNoTaskAsksNoClose(t *testing.T) {
	t.Parallel()
	snapshot := deliveredSnapshot("LEGION-802", func(s *dispatch.WorkflowSnapshot) {
		s.Plan, s.Tasks, s.Attempts = nil, nil, nil
	})
	if closesDelivered(snapshot) {
		t.Fatalf("closesDelivered of an issue with no task = true, want false")
	}
}

// TestAnIssueWhoseEveryTaskIsCancelledAsksNoClose is the second shape. Cancelling every task does
// not make the issue deliver: closesDelivered starts delivered=false, skips every cancelled slot, and
// returns that false. A plan version that drops the last task therefore asks no close.
func TestAnIssueWhoseEveryTaskIsCancelledAsksNoClose(t *testing.T) {
	t.Parallel()
	reason := "change 4 has nothing to build"
	snapshot := deliveredSnapshot("LEGION-802", func(s *dispatch.WorkflowSnapshot) {
		for i := range s.Tasks {
			s.Tasks[i].Cancelled, s.Tasks[i].CancelReason, s.Tasks[i].Attempt = true, &reason, ""
		}
		s.Attempts = nil
	})
	if closesDelivered(snapshot) {
		t.Fatalf("closesDelivered of an issue whose every task is cancelled = true, want false")
	}
}
