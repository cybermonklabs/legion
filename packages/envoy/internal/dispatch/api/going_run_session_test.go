package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
)

func TestACommandBarRunKeepsTheAgentSessionOnThePage(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := newRegisteredTestServer(t, testServerOptions{})
	refused := dispatchRequest(t, mux, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "tell this agent to stop", Context: &goingContextInput{Session: "ses one"}}, "alice")
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "context.session must be an agent session id or empty") {
		t.Errorf("a run with a session id holding a space started with %d %s, want 400", refused.Code, refused.Body)
	}
	res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "tell this agent to stop", Context: &goingContextInput{Path: "/agents/ses_01/live", Session: " ses_01 "}}, "alice")
	if res.Code != http.StatusCreated {
		t.Fatalf("start a run on an agent's page = %d %s, want 201", res.Code, res.Body)
	}
	var raw []byte
	if err := db.Pool.QueryRow(t.Context(), `select context from going_runs where id = $1::uuid`, decodeBody[struct{ ID string }](t, res).ID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var kept goingrun.Context
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	if kept.Session != "ses_01" || kept.Path != "/agents/ses_01/live" {
		t.Errorf("the run keeps %+v, want the agent's page and its session", kept)
	}
}
