package daemon

import (
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL, env: createsStaged}), 1, config.Project{})
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's task-form plan = %d %s, want 200", root, status, body)
	}
	r.openTaskGate()
	implementer := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	implementer.take()
	held := r.taskSlotOf(root, "a")
	if held.Attempt == "" {
		t.Fatalf("premise: %s's task a must be held by its implementer's attempt: %+v", root, held)
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	testwait.Eventually(t, "the release of "+string(implementer.token), func() bool {
		_, releases := processEnds(r.rt, implementer.token)
		return releases > 0
	})
	r.waitPhaseOf(root, phase.Done)
	// The stop closes the task, and the task opens again while parked once its implementer ended (R57).
	testwait.Eventually(t, "Dispatch's release of "+root+"'s task a at its stop", func() bool {
		got := r.taskSlotOf(root, "a")
		return got.ClosedAt != nil || got.Attempt != held.Attempt
	})
	stopped := held
	from := len(r.rt.Calls())
	if restart {
		r.d.stop()
		r.reboot()
		from = 0
	}

	r.person(http.MethodPatch, "/api/v1/issues/"+root, map[string]any{"status": "todo"}, http.StatusOK, nil)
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
