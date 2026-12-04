package main

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/logtest"
)

// The server main builds writes the code of each refusal on the one dispatch: request line of the
// request it answered, and no code on the line of a request it answered with a success: a path no
// route serves (the router's own 404), and a broker token the broker does not hold (an
// authentication refusal, written below the router), each named as its body names it.
func TestARealServerLogsTheRefusalCode(t *testing.T) {
	// Not parallel: trustedProxyRouter replaces the process's default logger (logtest.SetDefault).
	rig := trustedProxyRouter(t, map[string]string{})

	// answered serves one request and returns its answer with the one request line it wrote.
	answered := func(t *testing.T, serve func() *httptest.ResponseRecorder) (*httptest.ResponseRecorder, map[string]any) {
		t.Helper()
		requestLines := func() []map[string]any {
			var lines []map[string]any
			for _, line := range logtest.JSONLines(t, rig.logged.String()) {
				if line["msg"] == accesslog.Message {
					lines = append(lines, line)
				}
			}
			return lines
		}
		before := len(requestLines())
		response := serve()
		lines := requestLines()[before:]
		if len(lines) != 1 {
			t.Fatalf("the request wrote %d dispatch: request lines, want one: %v", len(lines), lines)
		}
		return response, lines[0]
	}

	t.Run("a path no route serves", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			request := httptest.NewRequest(http.MethodGet, brokerOrigin+"/api/v1/no-such-route", nil)
			recorder := httptest.NewRecorder()
			rig.handler.ServeHTTP(recorder, request)
			return recorder
		})
		if response.Code != http.StatusNotFound || errorCode(response) != "NOT_FOUND" {
			t.Fatalf("GET /api/v1/no-such-route answered %d %s, want 404 NOT_FOUND", response.Code, response.Body.String())
		}
		if line["code"] != "NOT_FOUND" || line["status"] != float64(http.StatusNotFound) {
			t.Errorf("the request's line is %v, want status 404 and code NOT_FOUND", line)
		}
	})

	t.Run("a broker token the broker does not hold", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return rig.through("DPoP a-token-the-broker-does-not-hold")
		})
		if response.Code != http.StatusUnauthorized || errorCode(response) != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("GET /api/v1/whoami with an unknown broker token answered %d %s, want 401 BROKER_TOKEN_NOT_ACTIVE", response.Code, response.Body.String())
		}
		if line["code"] != "BROKER_TOKEN_NOT_ACTIVE" || line["status"] != float64(http.StatusUnauthorized) {
			t.Errorf("the request's line is %v, want status 401 and code BROKER_TOKEN_NOT_ACTIVE", line)
		}
	})

	t.Run("a success", func(t *testing.T) {
		response, line := answered(t, func() *httptest.ResponseRecorder {
			return rig.through("Bearer agent-token")
		})
		if !answersSharedToken(response) {
			t.Fatalf("GET /api/v1/whoami with the shared token answered %d %s, want 200 naming it", response.Code, response.Body.String())
		}
		if code, has := line["code"]; has {
			t.Errorf("the request's line is %v, want no code beside the 200 (code %v)", line, code)
		}
	})
}
