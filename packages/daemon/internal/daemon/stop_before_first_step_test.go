package daemon

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestAnArchitectStopsTheSelectedDispatchTaskBeforeLaunch(t *testing.T) {
	t.Parallel()
	r, client := newTypedPlanRig(t)
	const task = "document"
	artifact := r.document("plan.md", ":::plan_task{#document role=\"implementer\" merges=\"false\"}\nDocument the widget.\n:::\n")
	if status, body := r.registerPlan(artifact, 1); status != http.StatusOK {
		t.Fatalf("register the typed plan = %d %s, want 200", status, body)
	}
	view := func() dispatch.WorkflowSnapshot { return readTypedPlan(t, client, r.key) }
	// Dispatch keeps the slots of the plan this one replaced, cancelled; the plan selects the rest.
	selected := func(snapshot dispatch.WorkflowSnapshot) (live, cancelled []dispatch.WorkflowTaskSlot) {
		for _, slot := range snapshot.Tasks {
			if slot.Cancelled {
				cancelled = append(cancelled, slot)
			} else {
				live = append(live, slot)
			}
		}
		return live, cancelled
	}
	before := view()
	tasks, replaced := selected(before)
	if before.Plan == nil || before.Plan.ArtifactID == nil || *before.Plan.ArtifactID != artifact ||
		before.Plan.Version == nil || *before.Plan.Version != 1 || len(tasks) != 1 ||
		tasks[0].ID != task || tasks[0].Attempt != "" {
		t.Fatalf("the selected workflow = %+v, want the document task selected with no attempt", before)
	}
	stop := func(id string) (int, []byte) {
		t.Helper()
		return r.d.request(http.MethodPost, "/legion/v1/tasks/stop", api.TaskStopRequest{
			GrantID: r.worker(claim.RoleArchitect).grant(), Issue: r.key, Task: id,
		}, false)
	}
	status, body := stop("obsolete")
	var refusal api.Failure
	if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusNotFound || refusal.Code != "TASK_NOT_FOUND" {
		t.Fatalf("stop of absent task = %d %s, %v, want TASK_NOT_FOUND", status, body, err)
	}
	after := view()
	if !reflect.DeepEqual(before.Plan, after.Plan) || !reflect.DeepEqual(before.Tasks, after.Tasks) {
		t.Fatalf("the refused stop changed the selected plan or its unstarted task: before %+v, after %+v", before, after)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("stop of selected Dispatch task %s (key %s, plan %s, no attempt) = %d %s, want 200",
			task, tasks[0].Key, before.Plan.ID, status, body)
	}
	stopped := view()
	muted, retained := selected(stopped)
	if !reflect.DeepEqual(stopped.Plan, before.Plan) || len(muted) != 1 || !reflect.DeepEqual(retained, replaced) {
		t.Fatalf("stopping the selected task changed its plan: %+v", stopped)
	}
	slot := muted[0]
	if slot.Key != tasks[0].Key || slot.Attempt != "" || slot.ClosedAt == nil || slot.ReleaseID == "" || slot.Ready || slot.LaunchReady {
		t.Fatalf("stop did not mute exactly the selected unstarted task: %+v", slot)
	}
	if status, body := stop(task); status != http.StatusOK {
		t.Fatalf("repeat stop = %d %s, want 200", status, body)
	}
	if again := view(); !reflect.DeepEqual(stopped.Tasks, again.Tasks) {
		t.Fatalf("repeat stop changed custody: before %+v, after %+v", stopped.Tasks, again.Tasks)
	}
}
