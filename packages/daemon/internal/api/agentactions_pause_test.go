package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestWhilePausedTheAgentDoorRefusesRetryAndStillStops(t *testing.T) {
	t.Parallel()
	h := newPauseHarness(t)
	grant := h.controllerSession()
	tester, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RoleTester)
	h.ready(tester, "ses_tester", 1)
	wantAgentActionAnswer(t, askAgentAction(t, h.harness, "/legion/v1/agents/stop", "LEGION-209", claim.RoleTester),
		http.StatusOK, AgentActionResponse{State: "queued", Claim: string(tester)})
	planner, _ := h.launchIn("LEGION-208", "LEGION-209", claim.RolePlanner)
	h.ready(planner, "ses_planner", 1)

	began := beganPause(t, h.pauseOK(operatorPauseRoute, OperatorPauseRequest{Reason: "a provider outage"}, bearer))
	before, err := snapshotClaims(h.ctx, h.store, testProject)
	if err != nil {
		t.Fatal(err)
	}
	calls := len(h.runtime.Calls())

	failure := h.pauseRefused("/legion/v1/agents/retry", ClaimRequest{GrantID: grant, Issue: "LEGION-209", Role: string(claim.RoleTester)},
		nil, http.StatusConflict, projectPaused)
	if failure.Pause == nil || failure.Pause.ID != began.ID || !strings.Contains(failure.Error, "the project is paused") ||
		!strings.Contains(failure.Error, "the controller's resume operation of its legion tool") || !strings.Contains(failure.Error, "legion controller resume") {
		t.Fatalf("the controller's retry of the tester refused %+v, want it to name pause %d and the controller's resume operation",
			failure, began.ID)
	}
	podUpdate := h.pauseRefused("/legion/v1/issues/pod-update", PodUpdateRequest{GrantID: grant, Issue: "LEGION-209"}, nil,
		http.StatusConflict, projectPaused)
	if podUpdate.Pause == nil || podUpdate.Pause.ID != began.ID || !strings.Contains(podUpdate.Error, "the controller's resume operation") {
		t.Fatalf("the pod update refused %+v, want it to name pause %d and the controller's resume operation", podUpdate, began.ID)
	}
	after, err := snapshotClaims(h.ctx, h.store, testProject)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("the refused requests changed the claims:\nbefore %+v\nafter  %+v", before, after)
	}
	if got := len(h.runtime.Calls()); got != calls {
		t.Fatalf("the refused requests reached the runtime: %v", h.runtime.Methods()[calls:])
	}

	wantAgentActionAnswer(t, askAgentAction(t, h.harness, "/legion/v1/agents/stop", "LEGION-209", claim.RolePlanner),
		http.StatusOK, AgentActionResponse{State: "queued", Claim: string(planner)})
	if _, open := h.svc.Paused(); !open {
		t.Fatal("the pause ended under the requests")
	}
}
