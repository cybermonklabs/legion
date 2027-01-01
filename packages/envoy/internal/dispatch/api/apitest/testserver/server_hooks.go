//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{TestHooks: true})
	return handler, database
}

func databaseServing(t *testing.T, handler http.Handler) *store.Store {
	t.Helper()
	database, ok := storeServing(handler)
	if !ok {
		t.Fatalf("no registered test server answers through handler %T: a test that wraps its server's mux sets testServerOptions.relay on it", handler)
	}
	return database
}
