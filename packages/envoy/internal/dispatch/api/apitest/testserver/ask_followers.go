//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
)

func OpenAskAs(t *testing.T, handler http.Handler, issueKey, sessionID, question string) string {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    map[string]any{"kind": "session", "id": sessionID},
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, response).ID
}

func ReadAskFollowers(t *testing.T, handler http.Handler, askID string) []string {
	t.Helper()
	response := apitest.SessionRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("get ask: status=%d body=%s", response.Code, response.Body.String())
	}
	return apitest.FollowerSessions(apitest.DecodeBody[askroutes.AskFollowersRead](t, response).Followers)
}
