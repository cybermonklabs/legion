package api

// PROBE (scratch ref only): the branch's server, with the outbox every test server runs beside it
// (runRelayBesideUntil) or with none (noRelay).

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func probeLatencyServer(t *testing.T, withOutbox bool) (http.Handler, *store.Store, *server) {
	t.Helper()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{noRelay: !withOutbox})
	return handler, database, served
}
