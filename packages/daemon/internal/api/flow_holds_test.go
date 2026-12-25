package api

import (
	"net/http"
	"testing"
)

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
