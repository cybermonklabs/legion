//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ActingSession   = "session-acting-for-alice"
	ActingTokenName = "architect"
)

func MintPersonalToken(t *testing.T, handler http.Handler, login, name string, scopes []string, projects ...string) AgentTokenResponse {
	t.Helper()
	body := map[string]any{"name": name}
	if scopes != nil {
		body["scopes"] = scopes
	}
	if len(projects) > 0 {
		body["projects"] = projects
	}
	minted := DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", body, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token: status=%d body=%s", login, name, minted.Code, minted.Body.String())
	}
	return DecodeBody[AgentTokenResponse](t, minted)
}

func AnswerAsToken(t *testing.T, handler http.Handler, askID, token, session string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	target := "/api/v1/asks/" + askID + "/answer"
	if session != "" {
		target += "?session=" + session
	}
	if _, named := body["expected_edited_at"]; !named {
		body["expected_edited_at"] = nil
	}
	return AgentRequest(t, handler, http.MethodPost, target, body, token)
}

func StoredAskAnswer(t *testing.T, database *store.Store, askID string) model.AskAnswer {
	t.Helper()
	var raw []byte
	if err := database.Pool.QueryRow(context.Background(), `select answer from asks where id = $1`, askID).Scan(&raw); err != nil {
		t.Fatalf("read ask %s's answer: %v", askID, err)
	}
	var answer model.AskAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		t.Fatalf("decode ask %s's answer %s: %v", askID, raw, err)
	}
	return answer
}

func RequireActingToken(t *testing.T, what string, act *model.ActorAct, session string, token AgentTokenResponse, scopes ...string) {
	t.Helper()
	if act == nil {
		t.Fatalf("%s carries no act, want one naming the token %q", what, token.Name)
	}
	if act.Session != session || act.TokenID != token.ID || act.TokenName != token.Name || !slices.Equal(act.Scopes, scopes) {
		t.Fatalf("%s act = %+v, want session %q, token %s %q and scopes %v", what, *act, session, token.ID, token.Name, scopes)
	}
}

func RequirePersonActor(t *testing.T, what string, actor model.Actor, login string) {
	t.Helper()
	if actor.Kind != "user" || actor.ID != login {
		t.Fatalf("%s actor = %s:%s, want the person %s", what, actor.Kind, actor.ID, login)
	}
}

func NewestEventActor(t *testing.T, handler http.Handler, issueKey, eventType string) model.Actor {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/events", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's events: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
	logged := DecodeBody[[]struct {
		Type  string      `json:"type"`
		Actor model.Actor `json:"actor"`
	}](t, response)
	for index := len(logged) - 1; index >= 0; index-- {
		if logged[index].Type == eventType {
			return logged[index].Actor
		}
	}
	t.Fatalf("%s holds no %s event", issueKey, eventType)
	return model.Actor{}
}
