package api

import (
	"net/http"
	"testing"
)

func TestControllerFlowHoldsConsumesAControllerGrant(t *testing.T) {
	t.Parallel()
	h := newP0BoundHarness(t, nil)
	grant := h.controllerSession()
	request := map[string]any{"holds": false, "reason": "review the target"}
	if response := h.request(http.MethodPost, ProjectFlowHoldsRoute, request, nil); response.Code < 400 || response.Code >= 500 {
		t.Fatalf("controller route without grant: got HTTP %d, want a client refusal", response.Code)
	}
	var count int
	if err := h.store.Pool().QueryRow(t.Context(), `select count(*) from project_flow_holds_changes where project=$1`, testDispatchProject).Scan(&count); err != nil || count != 0 {
		t.Fatalf("after unauthorized change: got %d switch records (%v), want zero", count, err)
	}
	request["grantId"] = grant
	response := h.request(http.MethodPost, ProjectFlowHoldsRoute, request, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("controller route with grant: got HTTP %d, want 200: %s", response.Code, response.Body)
	}
	var result FlowHoldsAnswer
	decodeInto(t, response, &result)
	if result.Holds {
		t.Fatal("controller route got holds on, want off")
	}
	var actor, session, reason string
	if err := h.store.Pool().QueryRow(t.Context(), `select by_kind,by_session,reason from project_flow_holds_changes where project=$1`, testDispatchProject).
		Scan(&actor, &session, &reason); err != nil || actor != "controller" || session != controllerSession || reason != "review the target" {
		t.Fatalf("controller switch record: got actor=%q session=%q reason=%q (%v), want controller %q and the supplied reason", actor, session, reason, err, controllerSession)
	}
}

func TestNoControllerGrantSwitchesTheFlowHolds(t *testing.T) {
	t.Parallel()
	h := newP0BoundHarness(t, nil)
	body := map[string]any{"grantId": h.controllerSession(), "holds": false, "reason": "an agent turns the holds off"}
	response := h.request(http.MethodPost, "/legion/v1/project/flow-holds", body, nil)
	var holds bool
	var changes int
	if err := h.store.Pool().QueryRow(t.Context(), `select coalesce((select holds from project_flow_holds_changes where project=$1 order by id desc limit 1), true),
		(select count(*) from project_flow_holds_changes where project=$1)`, testDispatchProject).Scan(&holds, &changes); err != nil {
		t.Fatal(err)
	}
	if !holds || changes != 0 {
		t.Fatalf("after a controller's request to turn the flow holds off: got holds %t and %d switch records (HTTP %d: %s), want holds on and none",
			holds, changes, response.Code, response.Body)
	}
	unserved := h.request(http.MethodPost, "/legion/v1/project/no-such-route", body, nil)
	if response.Code != unserved.Code || response.Body.String() != unserved.Body.String() {
		t.Fatalf("POST /legion/v1/project/flow-holds: got HTTP %d %s, want the answer to a route the daemon does not serve, HTTP %d %s",
			response.Code, response.Body, unserved.Code, unserved.Body)
	}
}
