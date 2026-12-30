//go:build testhooks

package apitest

import (
	"net/http"
	"testing"
)

func MintListingToken(t *testing.T, handler http.Handler, login, name string, projects []string) string {
	t.Helper()
	minted := DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token listing %v: status=%d body=%s", login, name, projects, minted.Code, minted.Body.String())
	}
	return DecodeBody[AgentTokenResponse](t, minted).Token
}
