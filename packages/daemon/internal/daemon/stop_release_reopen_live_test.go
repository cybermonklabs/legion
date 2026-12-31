package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAStoppedRootsUnfinishedTaskReopensOnItsTodoAndItsImplementerLaunchesAgain(t *testing.T) {
	t.Parallel()
	checkStoppedTaskReopens(t, false)
}

func TestAStoppedRootsUnfinishedTaskReopensOnItsTodoAfterARestartBetweenTheStopAndTheTodo(t *testing.T) {
	t.Parallel()
	checkStoppedTaskReopens(t, true)
}

func checkStoppedTaskReopens(t *testing.T, restart bool) {
	t.Helper()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
	t.Cleanup(func() { r57LogDaemon(t, r) })
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	implementer := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	implementer.take()
	r57Task(r, root, "initial launch")

	r57Move(r, root, "backlog")
	testwait.Eventually(t, "the release of "+string(implementer.token), func() bool {
		_, releases := processEnds(r.rt, implementer.token)
		return releases > 0
	})
	r.waitPhaseOf(root, phase.Done)
	var stopped dispatch.WorkflowTaskSlot
	testwait.Eventually(t, "Dispatch's close of "+root+"'s task a at its stop", func() bool {
		stopped = r.taskSlotOf(root, "a")
		return stopped.ClosedAt != nil
	})
	r57Task(r, root, "after Backlog")
	stops, releases := processEnds(r.rt, implementer.token)
	t.Logf("launcher claim=%s stops=%d releases=%d", implementer.token, stops, releases)
	from := len(r.rt.Calls())
	if restart {
		r.d.stop()
		r.reboot()
		r57SameClose(t, stopped, r57Task(r, root, "after daemon restart, before Todo"))
		r57CountLaunches(r, root, 0, 0)
		from = 0
	}
	r57Move(r, root, "todo")
	testwait.Eventually(t, "the re-admission of "+root+" on its person's todo", func() bool {
		got, ok := r.d.state().Issues[root]
		return ok && got.Phase != phase.Done
	})
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the launch of "+string(architect.token)+" on its issue's todo", func() bool {
		return len(launchesSince(r.rt, architect.token, from)) > 0
	})
	architect.attach(lastLaunch(t, r.rt, architect.token))
	r.openTaskGate()
	r.taskLaunchOf(root, claim.RoleImplementer, from)
	if got := r.taskSlotOf(root, "a"); got.ClosedAt != nil || got.Attempt == "" || got.Attempt == stopped.Attempt {
		t.Fatalf("%s's task a after its todo and its implementer's launch = closed at %v, attempt %q; want it open again under a new attempt, not %q",
			root, got.ClosedAt, got.Attempt, stopped.Attempt)
	}
	r57Task(r, root, "after Todo")
	r.d.stop()
	r57CountLaunches(r, root, from, 1)
}

func (r *ownerStepsRig) taskSlotOf(issue, id string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	var workflow dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+issue+"/workflow", &workflow); err != nil {
		r.t.Fatalf("read Dispatch's workflow of %s: %v", issue, err)
	}
	for _, slot := range workflow.Tasks {
		if slot.ID == id {
			return slot
		}
	}
	r.t.Fatalf("Dispatch's workflow of %s has no task %s: %+v", issue, id, workflow.Tasks)
	return dispatch.WorkflowTaskSlot{}
}
