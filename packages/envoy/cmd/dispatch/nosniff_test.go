package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestEveryAnswerOfTheServerRefusesContentSniffing(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	handler := dispatchHandler(router, metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{}, nil, nil, "", nil, nil, issuers{}, nil)
	hostname, err := os.Hostname()
	if err != nil || hostname == "" {
		t.Fatalf("read this process's hostname: %q %v", hostname, err)
	}
	const person = "alice@example.com"
	for _, row := range []struct {
		name    string
		request func(*testing.T) *http.Request
		status  int
	}{
		{
			name: "GET /healthz",
			request: func(*testing.T) *http.Request {
				return httptest.NewRequest(http.MethodGet, "http://dispatch.test/healthz", nil)
			},
			status: http.StatusOK,
		},
		{
			name: "GET /metrics",
			request: func(*testing.T) *http.Request {
				return httptest.NewRequest(http.MethodGet, "http://dispatch.test/metrics", nil)
			},
			status: http.StatusOK,
		},
		{
			name: "GET an unknown route under /api/v1",
			request: func(*testing.T) *http.Request {
				return httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/no-such-route", nil)
			},
			status: http.StatusNotFound,
		},
		{
			name: "GET /auth/whoami signed in",
			request: func(t *testing.T) *http.Request {
				return signedIn(t, httptest.NewRequest(http.MethodGet, "http://dispatch.test/auth/whoami", nil), person)
			},
			status: http.StatusOK,
		},
		{
			name: "POST from another origin with a session cookie",
			request: func(t *testing.T) *http.Request {
				request := signedIn(t, httptest.NewRequest(http.MethodPost, "http://dispatch.test/api/v1/issues", nil), person)
				request.Header.Set("Origin", "https://elsewhere.example")
				return request
			},
			status: http.StatusForbidden,
		},
		{
			name: "GET through the GitHub proxy",
			request: func(t *testing.T) *http.Request {
				return signedIn(t, httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/github/rest/repos/acme/web/pulls/1", nil), person)
			},
			status: http.StatusServiceUnavailable,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := httptest.NewRecorder()
			request := row.request(t)
			request.Header.Set(docs.ProcessHeader, "a-client-cannot-name-the-receiver")
			handler.ServeHTTP(response, request)
			if response.Code != row.status {
				t.Fatalf("%s: status %d %s, want %d", row.name, response.Code, response.Body.String(), row.status)
			}
			if got := response.Header().Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("%s: X-Content-Type-Options = %q, want nosniff", row.name, got)
			}
			if got := response.Header().Values(docs.ProcessHeader); len(got) != 1 || got[0] != hostname {
				t.Errorf("%s: receiving process = %q, want exactly [%s]", row.name, got, hostname)
			}
		})
	}
}
