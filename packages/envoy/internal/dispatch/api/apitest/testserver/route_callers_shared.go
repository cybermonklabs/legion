//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func StoppedGoingRun(t *testing.T, handler http.Handler, token string) string {
	t.Helper()
	send := func(method, target string, body any, want int) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, apitest.BrokerRequest(t, method, target, body, "Bearer "+token, ""))
		if response.Code != want {
			t.Fatalf("seed %s %s with the personal token: status=%d body=%s, want %d", method, target, response.Code, apitest.CutBody(response.Body.String()), want)
		}
		return response
	}
	run := IdOf(t, "command-bar run", send(http.MethodPost, "/api/v2/going-runs", map[string]any{"words": "What does the **drive** read?"}, http.StatusCreated))
	send(http.MethodPut, "/api/v2/going-runs/"+run+"/state", map[string]any{"state": "stopped"}, http.StatusOK)
	return run
}
