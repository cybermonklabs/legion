package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestTakeWhoseTurnEndedHoldsTheControllersStopForItsReport(t *testing.T) {
	h := freshSessionHarness(t, &phaseRestarter{})
	enableTake(h)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.takesTurnEndsWithItsReportToCome(c)
	wantAgentActionAnswer(t, askAgentAction(t, h, "/legion/v1/agents/stop", "LEGION-209", claim.RoleImplementer), http.StatusAccepted, AgentActionResponse{State: string(supervise.StateIdle)})
	if n := len(h.runtime.CallsOf("Release")); n != 0 {
		t.Fatalf("released %d processes before report, want none", n)
	}
	assertStopAfterReport(t, h, c, v)
}
