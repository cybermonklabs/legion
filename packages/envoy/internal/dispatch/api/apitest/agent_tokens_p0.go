//go:build testhooks

package apitest

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const AgentTokensPath = "/api/v2/me/agent-tokens"

func PersonalTokenID(t *testing.T, database *store.Store, token string) string {
	t.Helper()
	hash := sha256.Sum256([]byte(token))
	var id string
	if err := database.Pool.QueryRow(context.Background(), `select id::text from agent_tokens where token_hash = $1`, hash[:]).Scan(&id); err != nil {
		t.Fatalf("read the id of a personal token: %v", err)
	}
	return id
}

func DecodeTokenAnswer[T any](t *testing.T, response *httptest.ResponseRecorder) T {
	t.Helper()
	var value T
	if err := json.Unmarshal(response.Body.Bytes(), &value); err != nil {
		t.Fatal("personal-token API response is not valid JSON for the expected type")
	}
	return value
}

func ListedTokenScopes(t *testing.T, handler http.Handler) map[string][]string {
	t.Helper()
	listed := DispatchRequest(t, handler, http.MethodGet, AgentTokensPath+"?limit=200", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list alice's tokens: status %d, want %d", listed.Code, http.StatusOK)
	}
	scopes := map[string][]string{}
	page := DecodeTokenAnswer[struct {
		Items []AgentTokenRow `json:"items"`
		Total int             `json:"total"`
	}](t, listed)
	if page.Total != len(page.Items) {
		t.Fatalf("alice's token list holds %d of her %d tokens", len(page.Items), page.Total)
	}
	for _, token := range page.Items {
		scopes[token.ID] = token.Scopes
	}
	return scopes
}

func RequireTokensUnchanged(t *testing.T, handler http.Handler, before map[string][]string) {
	t.Helper()
	after := ListedTokenScopes(t, handler)
	if !maps.EqualFunc(after, before, slices.Equal) {
		t.Errorf("alice's tokens after the refused calls: %v, want them as they were: %v", after, before)
	}
	for id, scopes := range after {
		for _, scope := range scopes {
			if !slices.Contains(before[id], scope) {
				t.Errorf("token %s holds %q after the refused calls, and held %q before: a refused call gave it %s", id, scopes, before[id], scope)
			}
		}
	}
}

type TokenSender func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder

func BrowserSender(handler http.Handler) TokenSender {
	return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		return DispatchRequest(t, handler, method, path, body, "alice")
	}
}

func BearerSender(handler http.Handler, token string) TokenSender {
	return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		return AgentRequest(t, handler, method, path, body, token)
	}
}
