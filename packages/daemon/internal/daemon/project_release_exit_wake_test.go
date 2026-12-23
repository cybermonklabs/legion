package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestAnExitWakeStillStartsTheRootArchitectTheProjectReleaseStopped(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		runs    bool
		started bool
	}{
		{"its tree runs", true, true},
		{"its tree does not run", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stored := stoppedByRelease(t, claim.RoleArchitect)
			rig := newReleaseDeliveryRig(t, stored)
			if tc.runs {
				openTree(t, rig.pool, "LEGION", "LEGION-208")
			}
			machine := rig.supervise(t, stored)
			rig.sup.deps.Conns.(*fake.Conns).Register(stored.Token, fake.NewConn())
			root := readIssue(t, rig.pool, "LEGION-208")
			if root == nil {
				t.Fatal("the premise: LEGION-208 is recorded")
			}
			rig.enqueue(t, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
				Generation: root.GenerationOf("start", claim.RoleArchitect), WakeKind: pods.WakeRoleMessage, WakeDetail: string(stored.Token),
				Task: workflow.WakeTask(pods.WakeRoleMessage, string(stored.Token), workflow.StoppedByExit), ExitWake: true})

			rig.run(t)
			if left := outboxRows(t, rig.pool); left != 0 {
				t.Fatalf("outbox rows left = %d, want the exit wake's start finished", left)
			}
			held := machine.Claim()
			if !tc.started {
				if held.State != supervise.StateSuspended || held.SuspendedBy != supervise.SuspendedByProjectRelease {
					t.Fatalf("the architect is %s by %q, want it left suspended by the project release: the start finishes in a tree that does not run",
						held.State, held.SuspendedBy)
				}
				return
			}
			if held.State != supervise.StateLaunching {
				t.Fatalf("the architect is %s by %q, want it started and launching: the exit wake's start was its one start after the release",
					held.State, held.SuspendedBy)
			}
			if held.Pending != nil {
				t.Fatalf("the started architect holds the task %q, want none: the start put in place of the exit wake's carries no task",
					held.Pending.Task)
			}
		})
	}
}
