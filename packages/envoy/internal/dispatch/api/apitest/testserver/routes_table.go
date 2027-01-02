//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func asTheRuleAdmits(route core.ApiRouteForTest) (header, value string) {
	switch route.Caller.Kind {
	case core.CallerBearerForTest, core.CallerLegionDaemonForTest, core.CallerRoleHolderDaemonForTest, core.CallerIssuePlanForTest:
		return "Authorization", "Bearer agent-token"
	}
	return "X-Dispatch-User", "alice"
}

func RouteProbeBody(route core.ApiRouteForTest) string {
	return RouteProbeBodyAs(route, "s1")
}

func RouteProbeBodyAs(route core.ApiRouteForTest, session string) string {
	id, _ := json.Marshal(session)
	actor := `{"kind":"session","id":` + string(id) + `}`
	switch route.Method + " " + route.Pattern {
	case "POST /api/v1/artifacts/{id}/reviews", "POST /api/v1/artifacts/{id}/versions/{number}/reviews":
		return `{"state":"approved"}`
	case "POST /api/v2/issues/{key}/parent-approvals":
		return `{"spec_version":1}`
	case "PATCH /api/v2/agents/{session_id}":
		return `{"actor":` + actor + `,"held_messages":{"count":0}}`
	case "POST /api/v2/markdown-round-trips":
		return `{"actor":` + actor + `,"markdown":"probe"}`
	case "POST /api/v1/messages/{id}/reply", "POST /api/v1/comments/{id}/reply",
		"POST /api/v1/comments/{id}/direct-replies", "POST /api/v2/comments/{id}/direct-replies":
		return `{"actor":` + actor + `,"attempt":1,"body":"probe"}`
	case "PUT /api/v2/issues/{key}/claim-plan":
		body, _ := json.Marshal(TourClaimPlanBody())
		return string(body)
	case "PUT /api/v2/issues/{key}/claim-steps/{task}/state":
		return `{"action":"start"}`
	}
	if probe, _, _, union := UnionProbe(route, map[string]any{"actor": map[string]any{"kind": "session", "id": session}}); union {
		return probe
	}
	return `{"actor":` + actor + `}`
}

func RouteProbePayload(route core.ApiRouteForTest) any {
	if body := RouteProbeBody(route); body != "" {
		return json.RawMessage(body)
	}
	return nil
}

func AuthRefusal(response *httptest.ResponseRecorder, rule core.CallerRuleForTest) (bool, string) {
	switch response.Code {
	case http.StatusUnauthorized:
		return true, "401"
	case http.StatusForbidden:
		var body struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(response.Body.Bytes(), &body)
		if code := core.CallerRuleRefusalCodeForTest(rule); apitest.AnswersCode(body.Code, apicode.OAuthScopeRequired) ||
			!code.IsZero() && apitest.AnswersCode(body.Code, code) ||
			rule.Kind == core.CallerOwnSessionForTest && apitest.AnswersCode(body.Code, apicode.SessionScope) {
			return true, "403 " + body.Code
		}
	}
	return false, ""
}

func PersonalTokenHolding(t *testing.T, database *store.Store, scopes ...string) string {
	t.Helper()
	return PersonalTokenOwnedBy(t, database, "alice", scopes...)
}

func PersonalTokenOwnedBy(t *testing.T, database *store.Store, owner string, scopes ...string) string {
	t.Helper()
	plaintext, hash := access.NewAgentTokenForTest()
	if scopes == nil {
		scopes = []string{}
	}
	if _, err := database.Pool.Exec(context.Background(), `
		insert into agent_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
	`, owner, "probe", hash[:], plaintext[len("dsp_"):len("dsp_")+access.AgentTokenPrefixLengthForTest], scopes); err != nil {
		t.Fatalf("insert a personal token: %v", err)
	}
	return plaintext
}
