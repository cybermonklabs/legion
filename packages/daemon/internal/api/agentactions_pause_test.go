package api

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// While the project is paused, the agent door's retry is refused PROJECT_PAUSED for the
// controller, with the pause that stands and a sentence that names the controller's resume
// operation as what lifts the pause, and nothing of the claim changes: no agent action undoes the
// pause (retryAgent). The door's stop starts nothing and still runs. The controller's pod update
// is refused PROJECT_PAUSED as well, before the daemon is asked anything (issuePodUpdate,
// refusedForPause).
//
// The negative control is the pause check undone (retryAgent's refusedWhilePaused call, and
// issuePodUpdate's refusedForPause): the retry reaches the agent, and the pod update is answered
// 404 NO_POD by this daemon, which runs no pod update rounds.
func TestWhilePausedTheAgentDoorRefusesRetryAndStillStops(t *testing.T) {
	h := newPauseHarness(t)
	grant := h.controllerSession()
	// The tester its stop left queued, which its retry would start.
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
		!strings.Contains(failure.Error, "the controller's resume operation of its legion tool") {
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
