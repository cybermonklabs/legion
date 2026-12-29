package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

// TestARunItsCallerMayNotSeeAnswersLikeAMissingOneOnEveryRoute: bob's run stands on a project, and he has continued it.
// It is another person's to carol, and hidden from bob himself once he loses the project.
func TestARunItsCallerMayNotSeeAnswersLikeAMissingOneOnEveryRoute(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	for _, person := range []string{"bob", "carol"} {
		seedMember(t, rig.database, rig.deps, person, "full", "")
	}
	type call struct {
		name, method, path string
		body               any
	}
	stop := map[string]string{"state": "stopped"}
	calls := func(id string) []call {
		path := commandBarRuns + "/" + id
		return []call{
			{"read", http.MethodGet, path, nil},
			{"events", http.MethodGet, path + "/events", nil},
			{"plan", http.MethodGet, path + "/plan", nil},
			{"stop", http.MethodPut, path + "/state", stop},
			{"approve", http.MethodPut, path + "/plan-review", map[string]any{"plan": 1, "version": "displayed", "decision": "approve"}},
			{"undo", http.MethodPut, path + "/reversal", nil},
			{"continue", http.MethodPost, commandBarRuns, map[string]string{"words": "And then?", "continues": id}},
		}
	}
	send := func(person string, sent call) *httptest.ResponseRecorder {
		t.Helper()
		request := withPerson(brokerRequest(t, sent.method, sent.path, sent.body, "", ""), person)
		if sent.body == nil {
			request.Body = http.NoBody
		}
		return rig.serve(request)
	}
	started := send("bob", call{method: http.MethodPost, path: commandBarRuns, body: map[string]any{
		"words": "What holds the launch?", "context": map[string]string{"path": "/", "project": privateTestProject}}})
	requireTaken(t, "start bob's run on the project", started, http.StatusCreated)
	run := decodeBody[struct{ ID string }](t, started).ID
	// The stream of a run that has not ended stays open.
	requireTaken(t, "stop bob's run", send("bob", call{method: http.MethodPut, path: commandBarRuns + "/" + run + "/state", body: stop}), http.StatusOK)

	for _, own := range calls(run) {
		if answer := send("bob", own); strings.Contains(answer.Body.String(), apicode.GoingRunNotFound.Name()) || answer.Code >= http.StatusInternalServerError {
			t.Errorf("control: %s answers bob, who sees his run, %d %s", own.name, answer.Code, answer.Body)
		}
	}
	requireMissing := func(person, why string) {
		t.Helper()
		absent := calls(uuid.NewString())
		for index, unseen := range calls(run) {
			got, missing := send(person, unseen), send(person, absent[index])
			if missing.Code != apicode.GoingRunNotFound.Status() || got.Code != missing.Code || got.Body.String() != missing.Body.String() {
				t.Errorf("%s answers %s, %s, %d %s; a run that nobody has %d %s", unseen.name, person, why, got.Code, got.Body, missing.Code, missing.Body)
			}
		}
	}
	requireMissing("carol", "who did not ask it")
	rig.makePrivate(t)
	requireMissing("bob", "who lost its project")
	var state string
	if err := rig.database.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run).Scan(&state); err != nil || state != "stopped" {
		t.Errorf("the refused calls left the run %q, %v; want it stopped", state, err)
	}
}
