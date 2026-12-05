package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (h *harness) stopRoute(token claim.Token) (int, OperatorClaim) {
	h.t.Helper()
	rr := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil)
	var got OperatorClaim
	if rr.Code/100 == 2 {
		decodeInto(h.t, rr, &got)
	}
	return rr.Code, got
}

func TestTheStopRouteAnswersAHeldStopOfATakeWhoseTurnEnded202(t *testing.T) {
	h := newTakeHarness(t)
	c := h.readyClaim("LEGION-209", claim.RoleImplementer)
	v := h.takesTurnEndsWithItsReportToCome(c)
	status, got := h.stopRoute(c.token)
	if status != http.StatusAccepted || got.State != string(supervise.StateIdle) || got.Locator == nil || got.Pending == nil || len(h.runtime.CallsOf("Release")) != 0 {
		t.Fatalf("stop = %d %+v, want 202 idle over the process holding the take, nothing released", status, got)
	}
	assertStopAfterReport(t, h, c, v)
}

func assertStopAfterReport(t *testing.T, h *harness, c takeClaim, v claim.TaskValue) {
	t.Helper()
	rr, _ := h.turnOutcome(claim.TurnOutcomeRequest{AgentCaller: c.agent(), Generation: c.generation, Sequence: 1, Outcome: claim.TurnClean, Task: v.Number})
	if rr.Code != http.StatusOK {
		t.Fatalf("report = %d: %s", rr.Code, rr.Body)
	}
	if got := h.stored(c.token); got.State != supervise.StateRetired || got.TaskFinished != v.Number || len(h.runtime.CallsOf("Release")) != 1 {
		t.Fatalf("after report: %s, task %d finished, %d releases; want retired, %d finished, one release", got.State, got.TaskFinished, len(h.runtime.CallsOf("Release")), v.Number)
	}
}

func TestTakeWhoseTurnEndedIsStoppedAtOnceByTheOperatorsCloseOfItsTree(t *testing.T) {
	h := newTakeHarness(t)
	other := h.readyClaim("LEGION-300", claim.RoleImplementer)
	h.takesTurnEndsWithItsReportToCome(other)
	if status, _ := h.stopRoute(other.token); status != http.StatusAccepted {
		t.Fatalf("single-claim stop = %d, want 202", status)
	}
	if rr := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawnBody()); rr.Code != http.StatusCreated {
		t.Fatalf("spawn architect = %d: %s", rr.Code, rr.Body)
	}
	spawn := SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer, Prompt: "Reply ready and wait."}
	if rr := h.operator(http.MethodPost, "/legion/v1/operator/claims", spawn); rr.Code != http.StatusCreated {
		t.Fatalf("spawn worker = %d: %s", rr.Code, rr.Body)
	}
	token := claim.Token("legion-legion-legion-209-implementer")
	c := h.readyTake(token, h.bootToken(token), "ses_tree_implementer")
	v := h.takesTurnEndsWithItsReportToCome(c)
	if rr := h.operator(http.MethodPost, "/legion/v1/operator/claims/"+string(architectToken)+"/close", nil); rr.Code != http.StatusOK {
		t.Fatalf("close = %d: %s", rr.Code, rr.Body)
	}
	released := 0
	for _, call := range h.runtime.CallsOf("Release") {
		if call.Released.Claim == token {
			released++
		}
	}
	got := h.stored(token)
	if got.State != supervise.StateRetired || released != 1 {
		t.Fatalf("after close %s is %s with %d releases", token, got.State, released)
	}
	if p := got.Pending; p == nil || p.Number != v.Number || !p.Interrupted || got.TaskFinished == v.Number {
		t.Fatalf("after close pending %+v, finished %d; want task %d taken back as interrupted", p, got.TaskFinished, v.Number)
	}
}
