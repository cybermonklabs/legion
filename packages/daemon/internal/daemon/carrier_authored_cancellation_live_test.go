package daemon

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestCarrierAuthoredPlanCancellationStoresItsReasonInDispatch(t *testing.T) {
	rig := newPersonHandoverRig(t, 1)
	for _, setting := range sharedScratchBroker().withDaemonIdentity(nil) {
		name, value, _ := strings.Cut(setting, "=")
		t.Setenv(name, value)
	}
	rig.scratch.acceptProofsAt(rig.baseURL)
	rig.cfg.DispatchTokenBroker = true
	rig.cfg.Projects[rig.cfg.Project] = config.Project{Experiments: []config.Experiment{planningExperiment(config.ExperimentOn, "a")}}
	rig.boot()
	issue := rig.create(asSession, "Carry an authored cancellation disposition", map[string]any{"labels": []string{"legion"}})
	rig.admit(issue.Key)
	rig.ready(issue.Key)
	artifact := rig.uploadDocument(issue.Key, "plan.md", ":::plan_task{#keep role=\"implementer\" merges=\"false\"}\nKeep the implementation.\n:::\n\n"+
		":::plan_task{#drop role=\"implementer\" merges=\"false\"}\nBuild the duplicate fixture.\n:::\n")
	if answer := rig.givePlan(issue.Key, artifact); answer.status != http.StatusOK {
		t.Fatalf("select the original plan: %d %+v", answer.status, answer.failure)
	}
	revision := rig.editDocument(artifact, map[string]string{"op": "delete", "block": "drop"})
	const reason = "Retire the duplicate check. Keep its previous report."
	put := func(task, why string) (int, []byte) {
		return writeOwnerPlan(t, rig.scratch, issue.Key, artifact, revision, report.PlanTaskCancellation{Task: task, Reason: why})
	}
	if status, body := put("drop", reason); status != http.StatusOK {
		t.Fatalf("the authored cancellation returned %d %s", status, body)
	}
	if status, body := put("drop", reason); status != http.StatusOK {
		t.Fatalf("identical replay returned %d %s", status, body)
	}
	status, body := put("drop", "Different reason.")
	if status != http.StatusConflict || !strings.Contains(string(body), "different disposition write") {
		t.Fatalf("changed replay returned %d %s, want 409 for the different disposition write", status, body)
	}
	var snapshot dispatch.WorkflowSnapshot
	dispatchCallAs(t, rig.baseURL, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", nil, &snapshot, asPerson)
	for _, task := range snapshot.Tasks {
		if task.ID == "drop" && task.Cancelled && task.CancelReason != nil && *task.CancelReason == reason {
			t.Logf("Dispatch stored the authored reason on cancelled task %s: %q", task.Key, reason)
			return
		}
	}
	t.Fatalf("Dispatch tasks = %+v, want the cancelled task and its exact authored reason", snapshot.Tasks)
}
