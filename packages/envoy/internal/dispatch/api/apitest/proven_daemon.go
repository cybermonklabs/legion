//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

// ProvenDaemon is a server handler that also sends a Legion daemon's work record on a broker token
// that proves the daemon session the body's actor names, legion-daemon:<P>, with legion-status and
// project P (testserver.DaemonStepHandler). Dispatch takes a daemon's steps, plans, attestations
// and role holders only from such a credential; the shared token naming the daemon is refused.
type ProvenDaemon interface {
	http.Handler
	DaemonRequest(t *testing.T, path string, body any) *http.Request
}

// DaemonStepRequest sends body to path with PUT, as the proven daemon its actor names.
func DaemonStepRequest(t *testing.T, daemon ProvenDaemon, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	daemon.ServeHTTP(response, daemon.DaemonRequest(t, path, body))
	return response
}
