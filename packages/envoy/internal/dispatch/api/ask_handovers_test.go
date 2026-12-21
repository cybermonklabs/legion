package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestVerifiedAskHandoverRestoresOnlyTheSourcesOpenAsks(t *testing.T) {
	t.Parallel()
	const sourceID = "019a0000-1234-7000-8000-000000000001"
	const targetID = "019a0000-1234-7000-8000-000000000002"
	const sandbox = "019a0000-1234-7000-8000-000000000003"
	const otherSandbox = "019a0000-1234-7000-8000-000000000004"
	const otherID = "019a0000-1234-7000-8000-000000000005"
	var sourceLive atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/registry/"+sourceID {
			http.NotFound(w, r)
			return
		}
		state := "unresponsive"
		if sourceLive.Load() {
			state = "live"
		}
		WriteJSON(w, http.StatusOK, map[string]string{"session_id": sourceID, "state": state})
	}))
	t.Cleanup(listener.Close)
	rig := newBrokerTokenRigOn(t, testServerOptions{envoyURL: listener.URL})
	actor := func(key, session, person, sandboxUID string) func(string, string, any) *httptest.ResponseRecorder {
		caller := newBrokerCaller(t)
		token := personScopedTokenAnswer(caller.jkt)
		token.Session, token.Person = session, person
		token.PersonPod = sandboxUID != ""
		// Write the Sandbox identity on the wire even on a base that does not decode it yet.
		wire, err := json.Marshal(struct {
			ciphertoken.Introspection
			SandboxUID string `json:"sandbox_uid,omitempty"`
		}{token, sandboxUID})
		if err != nil {
			t.Fatal(err)
		}
		rig.broker.SaysRaw(key, string(wire))
		return func(method, path string, body any) *httptest.ResponseRecorder {
			return rig.serve(caller.presenting(t, method, path, key, body))
		}
	}
	source := actor("box-session", sourceID, "alice", "")
	target := actor("moved-session", targetID, "alice", sandbox)
	replacement := actor("same-session-replacement", targetID, "alice", otherSandbox)
	unrelated := actor("unrelated-session", otherID, "alice", sandbox)
	otherPerson := actor("different-person", targetID, "bob", sandbox)
	issue := createInteractionIssue(t, rig.handler, "TEST", "Move asks", "A test spec")

	question := func() string {
		t.Helper()
		res := source(http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Which transport?"})
		requireTaken(t, "source opens a question", res, http.StatusCreated)
		ask := decodeBody[model.Ask](t, res)
		if ask.Author.ID != sourceID || ask.Author.Owner == nil || *ask.Author.Owner != "alice" || !ask.Author.Proven {
			t.Fatalf("source author was not recorded as proved: %+v", ask.Author)
		}
		return ask.ID
	}
	approval := func(name string) string {
		t.Helper()
		doc := createIssueDocument(t, rig.handler, issue.Key, name, "# Approval\n\nReview this passage.\n")
		res := source(http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/approval-requests", map[string]any{})
		requireTaken(t, "source opens an approval request", res, http.StatusCreated)
		ask := decodeBody[struct {
			Ask model.Ask `json:"ask"`
		}](t, res).Ask
		if ask.ID == "" || ask.Kind != "approval" || ask.Author.ID != sourceID || ask.Author.Owner == nil || *ask.Author.Owner != "alice" || !ask.Author.Proven {
			t.Fatalf("approval response does not name an ask by the proved source: id=%q kind=%q author=%+v", ask.ID, ask.Kind, ask.Author)
		}
		return ask.ID
	}
	preMoveQuestion, retract, resolve := question(), approval("retract.md"), approval("resolve.md")
	request := map[string]string{"destination_session": targetID, "sandbox_uid": sandbox}
	requireRefused(t, source(http.MethodPost, "/api/v2/ask-handovers", request), http.StatusForbidden, "NOT_AUTHOR")
	sourceLive.Store(true)
	issued := source(http.MethodPost, "/api/v2/ask-handovers", request)
	requireTaken(t, "live source authorizes its move", issued, http.StatusCreated)
	nonce := decodeBody[struct{ Nonce string }](t, issued).Nonce
	if len(nonce) != 43 || issued.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("the route did not return a private, 32-byte nonce")
	}
	postMoveQuestion := question()
	sourceLive.Store(false)
	for _, caller := range []func(string, string, any) *httptest.ResponseRecorder{replacement, unrelated, otherPerson} {
		requireRefused(t, caller(http.MethodPost, "/api/v2/ask-handovers/redeem", map[string]string{"nonce": nonce}), http.StatusForbidden, "NOT_AUTHOR")
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `update ask_handovers set expires_at = clock_timestamp() - interval '1 second' where source_session = $1`, sourceID); err != nil {
		t.Fatal(err)
	}
	requireRefused(t, target(http.MethodPost, "/api/v2/ask-handovers/redeem", map[string]string{"nonce": nonce}), http.StatusForbidden, "NOT_AUTHOR")
	// Move the deadline back for the successful attempt without changing either identity or the snapshot.
	if _, err := rig.database.Pool.Exec(context.Background(), `update ask_handovers set expires_at = clock_timestamp() + interval '15 minutes' where source_session = $1`, sourceID); err != nil {
		t.Fatal(err)
	}
	requireTaken(t, "exact destination redeems the nonce", target(http.MethodPost, "/api/v2/ask-handovers/redeem", map[string]string{"nonce": nonce}), http.StatusNoContent)
	requireRefused(t, target(http.MethodPost, "/api/v2/ask-handovers/redeem", map[string]string{"nonce": nonce}), http.StatusForbidden, "NOT_AUTHOR")

	for _, row := range []struct{ id, editActorKind string }{{preMoveQuestion, "session"}, {postMoveQuestion, "user"}} {
		changed := target(http.MethodPatch, "/api/v2/asks/"+row.id, map[string]string{"question": "Which controller?"})
		requireTaken(t, "reword the question", changed, http.StatusOK)
		if ask := readBlockAsk(t, rig.handler, row.id); ask.Author.ID != sourceID || ask.Question != "Which controller?" {
			t.Fatalf("wrong question or original author after edit: %+v", ask)
		}
		res := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
		requireTaken(t, "read ask events", res, http.StatusOK)
		events := decodeBody[[]struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}](t, res)
		var found bool
		for _, e := range events {
			if e.Type != "ask.edited" {
				continue
			}
			var payload struct {
				ID       string      `json:"id"`
				EditedBy model.Actor `json:"edited_by"`
			}
			if err := json.Unmarshal(e.Payload, &payload); err != nil {
				t.Fatal(err)
			}
			if payload.ID != row.id {
				continue
			}
			found = true
			if payload.EditedBy.Kind != row.editActorKind || row.editActorKind == "session" && payload.EditedBy.ID != targetID {
				t.Fatalf("edit of ask %s recorded a wrong actor: %+v", row.id, payload.EditedBy)
			}
		}
		if !found {
			t.Fatalf("missing ask.edited event for %s", row.id)
		}
	}
	for _, row := range []struct{ id, state string }{{retract, "retracted"}, {resolve, "resolved"}} {
		body := map[string]string{"state": row.state, "reason": "The moved session no longer needs this review."}
		requireRefused(t, unrelated(http.MethodPut, "/api/v2/asks/"+row.id+"/state", body), http.StatusForbidden, "PERSON_POD_TOKEN")
		requireTaken(t, "destination closes its own pre-move approval request", target(http.MethodPut, "/api/v2/asks/"+row.id+"/state", body), http.StatusOK)
		ask := readBlockAsk(t, rig.handler, row.id)
		if ask.Author.ID != sourceID || ask.Resolution == nil || ask.Resolution.Actor.ID != targetID || ask.Resolution.Kind != row.state {
			t.Fatalf("approval closure lost its original author or actual writer: %+v", ask)
		}
	}
}
