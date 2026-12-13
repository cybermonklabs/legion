package runtime

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestRelaunchStopPlanFreezesItsTargetAndPayload(t *testing.T) {
	t.Parallel()
	token := claim.ControllerToken("acme")
	loc := Locator{Runtime: RuntimeSandbox, Claim: token, Incarnation: "pod-1/7", Sandbox: &SandboxLocator{
		Namespace: "agents", Name: "controller", PodUID: "pod-1", Container: ControllerPodContainer, Generation: 7,
	}}
	data := RelaunchStopPlanData{AttemptID: "attempt-1", Target: loc, Role: claim.RoleController, Generation: 7,
		Backend: BackendOmp, StopGrace: 5 * time.Second, RequestWait: 25 * time.Second, SandboxUID: "sandbox-1", LauncherID: "launcher-1",
		LauncherStop: shimwire.LauncherStop{ID: "reach-attempt-1", Generation: 7, GraceMs: 5000}, MayReplacePod: true}
	plan, err := NewRelaunchStopPlan(data)
	if err != nil {
		t.Fatal(err)
	}
	loc.Sandbox.PodUID = "newer-pod"
	mutated := plan.Data()
	mutated.Target.Sandbox.Generation = 99
	if plan.Data().Target.Sandbox.Generation != 7 {
		t.Fatal("a copy returned by Data changed the frozen plan")
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	var restored RelaunchStopPlan
	if err := json.Unmarshal(encoded, &restored); err != nil {
		t.Fatal(err)
	}
	if got := restored.Data(); got.Target.Sandbox.PodUID != "pod-1" || got.Target.Sandbox.Generation != 7 || got.LauncherStop.ID != "reach-attempt-1" || got.LauncherStop.GraceMs != 5000 || got.Backend != BackendOmp {
		t.Fatalf("restored plan = %+v, want the original target, backend and stop payload", got)
	}
	armed, err := restored.WithPodSuspension()
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(armed.Data().LauncherStop, restored.Data().LauncherStop) || armed.Data().AttemptID != "attempt-1" || !armed.Data().PodSuspension {
		t.Fatalf("pod subaction changed the original command: %+v", armed.Data())
	}
	if _, err := armed.WithDispatch("", 2); err == nil {
		t.Fatal("an empty dispatch nonce authorized a stop")
	}
	if _, err := armed.WithDispatch("first", 1); err == nil {
		t.Fatal("a pod-suspension subaction reused the first dispatch")
	}
}

func TestRelaunchStopPlanRejectsAnUnboundOrChangedGeneration(t *testing.T) {
	t.Parallel()
	for _, data := range []RelaunchStopPlanData{
		{},
		{AttemptID: "attempt", Role: claim.RoleController, Generation: 7},
		{AttemptID: "attempt", Target: Locator{Runtime: RuntimeSandbox, Claim: claim.ControllerToken("acme"), Incarnation: "pod/7", Sandbox: &SandboxLocator{
			Namespace: "agents", Name: "controller", PodUID: "pod", Container: ControllerPodContainer, Generation: 7}},
			Role: claim.RoleController, Generation: 8, SandboxUID: "sandbox", StopGrace: time.Second, RequestWait: time.Second,
			LauncherStop: shimwire.LauncherStop{ID: "reach-attempt", Generation: 7, GraceMs: 1000}},
	} {
		if _, err := NewRelaunchStopPlan(data); err == nil {
			t.Fatalf("accepted invalid plan %+v", data)
		}
	}
}
