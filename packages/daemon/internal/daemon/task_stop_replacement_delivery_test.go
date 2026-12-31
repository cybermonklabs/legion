package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
)

// The stop property of the retired stale_task_after_stop_test.go, on the native task route: a
// stopped task's pending delivery never reaches its worker, and the replacement's does. The old test
// gave plans through intake.PlanGiven, whose engine case TREE a9bb9389f18 and 4106d478523 removed
// (workflow.Engine.apply now drops it at its default case); no production code builds a PlanGiven,
// and its lines 120-137 asserted a local plan version that owner plans no longer have.
func TestAStoppedTasksPendingDeliveryIsNotDeliveredAfterItsReplacement(t *testing.T) {
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "unstopped", true: "stopped"}[stopped], func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store, r.sup.deps.Specs = st, st, stopReplacementSpecs{}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil || st.RecordTaskTake(ctx, take, custodyTestAttempt) != nil {
				t.Fatalf("take the task: %v", err)
			}
			client := &stopReplacementClient{taskReleaseTestClient{store: st, runtime: r.rt,
				taskConfirmationTestClient: taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			if err := w.launchSelectedTask(ctx, stopReplacementSnapshot(take.TeamRun, false), slot); err != nil {
				t.Fatal(err)
			}
			// The daemon binds a task's delivery only to a worker that has said ready (task_launch.go:494-573),
			// so ready the spawned worker, with no connection yet, and reconcile once more to bind its delivery.
			spawned, _, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			held, spawnedHeld := r.sup.Machine(spawned.Claim)
			if err != nil || !spawnedHeld {
				t.Fatalf("the launch %+v has no worker: %v", spawned, err)
			}
			r.sayReady(spawned.Claim, held)
			if err := w.launchSelectedTask(ctx, stopReplacementSnapshot(take.TeamRun, false), slot); err != nil {
				t.Fatalf("bind the ready worker's delivery: %v", err)
			}
			old, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			m, exists := r.sup.Machine(old.Claim)
			if err != nil || !found || old.ProcessGeneration == 0 || !exists || m.Claim().Pending == nil ||
				m.Claim().Pending.TaskLaunch == nil || *m.Claim().Pending.TaskLaunch != old.TaskLaunch {
				t.Fatalf("launch %+v (found %t, %v) has no pending delivery on its claim", old, found, err)
			}
			conn := fake.NewConn()
			r.conns.Register(old.Claim, conn)
			if !stopped {
				checkStopReplacementControl(t, w, r, m, conn, old)
				return
			}
			checkStopReplacementStopped(t, w, r, m, conn, old, slot)
		})
	}
}
