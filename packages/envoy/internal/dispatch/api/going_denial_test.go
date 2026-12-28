package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestGoingRunPolicyDenialAnswersLikeAMissingRun(t *testing.T) {
	handler, database := newTestHandlerWithStore(t)
	storetest.TurnRowSecurityOn(t, database)
	id := startCommandBarRun(t, handler, "alice")
	seedExec(t, database, "deny only the terminal update", `
		create policy going_denial_control on going_runs as restrictive to dispatch_app
		using (true) with check (state <> 'stopped')`)
	missing := dispatchRequest(t, handler, http.MethodPut, commandBarRuns+"/"+missingResult+"/state",
		map[string]string{"state": "stopped"}, "alice")
	denied := dispatchRequest(t, handler, http.MethodPut, commandBarRuns+"/"+id+"/state",
		map[string]string{"state": "stopped"}, "alice")
	if denied.Code != http.StatusNotFound || denied.Code != missing.Code || denied.Body.String() != missing.Body.String() {
		t.Fatalf("denied stop = %d %s; missing = %d %s", denied.Code, denied.Body, missing.Code, missing.Body)
	}
	var state string
	if err := database.Pool.QueryRow(t.Context(), `select state from going_runs where id=$1::uuid`, id).Scan(&state); err != nil || state != "queued" {
		t.Fatalf("refused stop left state %q, %v; want queued", state, err)
	}
	seedExec(t, database, "admit the terminal update", `drop policy going_denial_control on going_runs`)
	requireTaken(t, "the admitted owner stopping the same run", dispatchRequest(t, handler, http.MethodPut,
		commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice"), http.StatusOK)
}
