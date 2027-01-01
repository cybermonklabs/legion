//go:build testhooks

package apitest

import (
	"net/http"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

var ConflictsExpected sync.Map

func ExpectConflict(t testing.TB) {
	ConflictsExpected.Store(t, true)
	testcleanup.Add(t, func() { ConflictsExpected.Delete(t) })
}

func ArmConflict(t *testing.T, handler http.Handler, method, path string, attempts any, place store.ConflictPlace, statement string) {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodPost, "/api/v1/writes/_test/conflicts", map[string]any{
		"method": method, "path": path, "sqlstate": "40001", "attempts": attempts, "place": place, "statement": statement,
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("arm a conflict for %s %s: %d %s", method, path, response.Code, response.Body.String())
	}
}
