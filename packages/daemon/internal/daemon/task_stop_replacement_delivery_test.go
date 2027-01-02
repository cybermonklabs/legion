package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// The stop property of a selected task: the launch of a stopped task ends before its replacement starts, and the
// replacement's launch is bound to its own ready worker.
func TestAStoppedTasksLaunchEndsBeforeItsReplacementIsBound(t *testing.T) {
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
			// The daemon binds a launch only to a worker that has said ready (task_launch.go:494-573),
			// so ready the spawned worker, with no connection yet, and reconcile once more to bind its launch.
			spawned, _, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			held, spawnedHeld := r.sup.Machine(spawned.Claim)
			if err != nil || !spawnedHeld {
				t.Fatalf("the launch %+v has no worker: %v", spawned, err)
			}
			r.sayReady(spawned.Claim, held)
			if err := w.launchSelectedTask(ctx, stopReplacementSnapshot(take.TeamRun, false), slot); err != nil {
				t.Fatalf("bind the ready worker's launch: %v", err)
			}
			old, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			m, exists := r.sup.Machine(old.Claim)
			if err != nil || !found || old.ProcessGeneration == 0 || old.Session == "" || !exists {
				t.Fatalf("launch %+v (found %t, %v) is bound to no ready worker", old, found, err)
			}
			r.conns.Register(old.Claim, fake.NewConn())
			if !stopped {
				checkStopReplacementControl(t, w, r, m, old)
				return
			}
			checkStopReplacementStopped(t, w, r, m, old, slot)
		})
	}
}
