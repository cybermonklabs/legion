//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func failOnConflict(t testing.TB, served *api.ServerForTest) {
	(*api.ServerWriteConflictedForTest(served)) = func(route string, err error) {
		if _, expected := apitest.ConflictsExpected.Load(t); !expected {
			t.Errorf("Postgres ended %s for another write (%v), and only its next attempt hides that: "+
				"take the locks in one order, or call apitest.ExpectConflict in a test that wants the conflict", route, err)
		}
	}
}

func AttemptsOf(t *testing.T, handler http.Handler, method, path string) []core.WriteAttemptTraceForTest {
	t.Helper()
	query := url.Values{"method": {method}, "path": {path}}
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/writes/_test/attempts?"+query.Encode(), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the attempts of %s %s: %d %s", method, path, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.WriteAttemptsAnswerForTest](t, response).Attempts
}

func RequireWriteConflict(t *testing.T, response *httptest.ResponseRecorder, key string) {
	t.Helper()
	code, _ := RefusalOf(t, response)
	if response.Code != http.StatusServiceUnavailable || code != "WRITE_CONFLICT" || response.Header().Get("Retry-After") != "1" ||
		response.Header().Get("Cache-Control") != "no-store" || response.Header().Get(contracts.IdempotencyKeyHeader) != key {
		t.Fatalf("the write under key %q answered %d %s with %v, want 503 WRITE_CONFLICT, Retry-After: 1 and Cache-Control: no-store",
			key, response.Code, response.Body.String(), response.Header())
	}
}
