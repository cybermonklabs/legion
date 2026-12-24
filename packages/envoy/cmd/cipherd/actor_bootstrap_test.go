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
