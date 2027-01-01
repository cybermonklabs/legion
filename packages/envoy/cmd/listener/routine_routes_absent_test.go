package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheRoutineRoutesAreAbsent(t *testing.T) {
	t.Parallel()
	d, client := keptRoleDeps(t)
	useDispatchPrincipal(d, rigDispatchPrincipal)
	routes := v1Routes(t, d)
	const target = "ses_routine_routes_absent_target"
	role := legionclaim.RoleToken("infra", "INFRA-512", "planner")
	var publish map[string]any
	encoded, err := json.Marshal(dispatchRolePublish(role))
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(encoded, &publish); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ path, body string }{
		{path: "/v1/messages/send/routine-v1", body: messageJSON(t, map[string]any{
			"target_session": target, "source": "dispatch", "message": "A routine notice", "idempotency_key": "routine-routes-absent",
			"controller_delivery": "routine", "guard_automatic_delivery": true,
		}, nil)},
		{path: "/v1/messages/publish/routine-v1", body: messageJSON(t, publish, map[string]any{"controller_delivery": "routine"})},
	} {
		request := httptest.NewRequestWithContext(testwait.Context(t), http.MethodPost, row.path, strings.NewReader(row.body))
		request.Header.Set("Content-Type", "application/json")
		request = request.WithContext(withVerifiedPrincipal(request.Context(), rigDispatchPrincipal))
		answer := httptest.NewRecorder()
		routes.ServeHTTP(answer, request)
		if answer.Code != http.StatusNotFound {
			t.Fatalf("POST %s: status %d body %s, want 404 from a listener without the routine routes", row.path, answer.Code, strings.TrimSpace(answer.Body.String()))
		}
		if got := answer.Header().Get("Envoy-Routine-Delivery"); got != "" {
			t.Fatalf("POST %s: Envoy-Routine-Delivery %q, want no routine header", row.path, got)
		}
	}
	if held := storedEnvelopes(t, client, contracts.LegacyAgentSubject(target)); len(held) != 0 {
		t.Fatalf("the stream holds %d copies for %s, want none", len(held), target)
	}
	assertNothingKept(t, client, role)
}
