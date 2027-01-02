//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

// NodeRoutes addresses the routes of an issue's nodes. The writes are at /api/v2 alone. Version is
// the version of the API that the two lists, Constraints and Proposed, are read on.
type NodeRoutes struct{ Version string }

func OnEachNodeRoutes(t *testing.T, test func(t *testing.T, routes NodeRoutes)) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) { test(t, NodeRoutes{Version: version}) })
	}
}

func (NodeRoutes) Under(issue, path string) string { return "/api/v2/issues/" + issue + path }

func (r NodeRoutes) Lenses(issue string) string { return r.Under(issue, "/lenses") }

func (r NodeRoutes) Constraints(issue string) string {
	return "/api/" + r.Version + "/issues/" + issue + "/constraints"
}

func (r NodeRoutes) Proposed(issue string) string {
	if r.Version == "v1" {
		return "/api/v1/issues/" + issue + "/proposed"
	}
	return r.Under(issue, "/nodes?state="+graphstore.StateProposed)
}

func (NodeRoutes) State(issue, address, state string) (method, path string, body map[string]any) {
	return http.MethodPut, StatePath(issue, address), map[string]any{"state": state}
}

func (r NodeRoutes) Settle(issue, address string) (method, path string, body map[string]any) {
	return r.State(issue, address, graphstore.StateSettled)
}

func (NodeRoutes) WriteStateAs(t *testing.T, handler http.Handler, issue, address, state, login string) *httptest.ResponseRecorder {
	t.Helper()
	return WriteStateAs(t, handler, issue, address, state, login)
}

func (r NodeRoutes) SettleAs(t *testing.T, handler http.Handler, issue, address, login string) *httptest.ResponseRecorder {
	t.Helper()
	return r.WriteStateAs(t, handler, issue, address, graphstore.StateSettled, login)
}
