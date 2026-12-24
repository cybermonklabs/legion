package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestBootstrapListenerServesOnlyItsExactRoute(t *testing.T) {
	h := newBootstrapHandler(func(_ context.Context, assertion string) (string, error) {
		if assertion != "fixture-assertion" {
			t.Fatal("listener did not give adapter its assertion")
		}
		return "fixture-uid", nil
	}, func(w http.ResponseWriter, r *http.Request, uid string) {
		if uid != "fixture-uid" {
			t.Fatal("mint did not receive the verified UID")
		}
		w.WriteHeader(http.StatusNoContent)
	})
	for _, row := range []struct {
		method, path string
		headers      []string
		status       int
	}{
		{"POST", "/v1/oauth/token", []string{"fixture-assertion"}, 204},
		{"GET", "/v1/oauth/token", []string{"fixture-assertion"}, 405},
		{"POST", "/v1/oauth/token?owner=other", []string{"fixture-assertion"}, 404},
		{"POST", "/v1/oauth/%74oken", []string{"fixture-assertion"}, 404},
		{"POST", "/v1/oauth/exchange/actor-bindings/id/renew", []string{"fixture-assertion"}, 404},
		{"POST", "/v1/oauth/token", nil, 401},
		{"POST", "/v1/oauth/token", []string{"fixture-assertion", "fixture-assertion"}, 401},
	} {
		r := httptest.NewRequest(row.method, row.path, nil)
		for _, value := range row.headers {
			r.Header.Add("X-Cipher-Actor-Assertion", value)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != row.status {
			t.Errorf("%s %s with %d assertions: got %d, want %d", row.method, row.path, len(row.headers), w.Code, row.status)
		}
	}
}

func TestOtherCipherListenersRefuseTheBootstrapHeader(t *testing.T) {
	// A successful handler proves the header is rejected before the request reaches any
	// endpoint, not merely because the fixture had no route or sent no credentials.
	success := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	for _, route := range []struct{ method, path string }{
		{"POST", "/v1/oauth/token"},
		{"POST", "/v1/oauth/device_authorization"},
		{"POST", "/v1/oauth/introspect"},
		{"POST", "/v1/oauth/revoke"},
		{"POST", "/v1/oauth/exchange/actor-bindings/id/renew"},
		{"POST", "/v1/launcher-credentials/token"},
		{"POST", "/v1/enrollments"},
		{"GET", "/metrics"},
	} {
		r := httptest.NewRequest(route.method, route.path, nil)
		r.Header.Set("X-Cipher-Actor-Assertion", "fixture-assertion")
		w := httptest.NewRecorder()
		refuseActorAssertion(success).ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s accepted the bootstrap header: %d", route.method, route.path, w.Code)
		}
		r.Header.Del("X-Cipher-Actor-Assertion")
		w = httptest.NewRecorder()
		refuseActorAssertion(success).ServeHTTP(w, r)
		if w.Code != http.StatusNoContent {
			t.Errorf("%s %s rejected a request without the header: %d", route.method, route.path, w.Code)
		}
	}
}
