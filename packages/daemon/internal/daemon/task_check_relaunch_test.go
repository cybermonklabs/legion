package daemon

import (
	"context"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// checkerSnapshotClient answers the workflow read of the checker rig's issue with one snapshot.
type checkerSnapshotClient struct {
	dispatch.TaskWorkflowClient
	snapshot dispatch.WorkflowSnapshot
}

func (c checkerSnapshotClient) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return c.snapshot, nil
}

// TestADoneIssuesCheckerLaunchIsOwedWhileItsCheckIsOpen holds the daemon's own read of whether a launch it sent
// still stands (taskLaunchOwed) to Main's ruling on INFRA-10393 (option B): while a done issue's production check
// is open, the launch of the slot whose claim works that check stands, as a retro's does after the close, so a
// refused confirm of it waits for the next read and is not dropped. Once the check closes, once the issue is
// stopped, once a person removed the legion label of the done root (a stop, R36), and for every other task of
// the done issue, no launch is owed. Each attempt here is current and unreported, as the generated production
// check's attempt is until the check reports.
func TestADoneIssuesCheckerLaunchIsOwedWhileItsCheckIsOpen(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		task   string
		change func(*testing.T, *checkerRig, record.ProductionCheck)
		owed   bool
	}{
		{name: "the launch of the open check's worker stands", task: checkerTask.key, owed: true},
		{name: "the check's close owes no launch", task: checkerTask.key, change: func(_ *testing.T, rig *checkerRig, check record.ProductionCheck) {
			rig.closeCheck(check, record.CheckRecorded)
		}},
		{name: "a stop owes no launch", task: checkerTask.key, change: func(t *testing.T, rig *checkerRig, _ record.ProductionCheck) {
			if _, err := rig.st.Pool().Exec(t.Context(), `update issues set stopped_by = key where key = $1`, custodyTestIssue); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a label removal owes no launch", task: checkerTask.key, change: func(_ *testing.T, rig *checkerRig, _ record.ProductionCheck) {
			rig.snapshot.Labeled = false
		}},
		{name: "a task the check's worker does not hold owes no launch", task: builderTask.key},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newCheckerRig(t, checkerTask, builderTask)
			check := rig.openCheck(checkerTask.role)
			if tc.change != nil {
				tc.change(t, rig, check)
			}
			snapshot := rig.snapshot
			snapshot.Attempts = append([]dispatch.WorkflowAttempt(nil), rig.snapshot.Attempts...)
			for i := range snapshot.Attempts {
				snapshot.Attempts[i].Report = nil
			}
			var sent dispatch.WorkflowTaskSlot
			for _, slot := range snapshot.Tasks {
				if slot.Key == tc.task {
					sent = slot
				}
			}
			launched := rig.launched[tc.task]
			owed, err := rig.w.taskLaunchOwed(t.Context(), checkerSnapshotClient{TaskWorkflowClient: rig.client, snapshot: snapshot}, sent, launched.launch)
			if err != nil || owed != tc.owed {
				t.Fatalf("the done issue's launch %d of task %s is owed %t, %v; want %t", launched.launch.Launch, tc.task, owed, err, tc.owed)
			}
		})
	}
}
