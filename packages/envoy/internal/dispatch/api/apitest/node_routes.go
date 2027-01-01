//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

// NodeRoutes addresses the routes of an issue's nodes on one version of the API.
type NodeRoutes struct{ Version string }

func OnEachNodeRoutes(t *testing.T, test func(t *testing.T, routes NodeRoutes)) {
	t.Helper()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) { test(t, NodeRoutes{Version: version}) })
	}
}

func (r NodeRoutes) Under(issue, path string) string {
	return "/api/" + r.Version + "/issues/" + issue + path
}

func (r NodeRoutes) Constraints(issue string) string { return r.Under(issue, "/constraints") }

// Lenses is at /api/v2 whichever Version is set, since /api/v1 has no route that invokes a lens.
func (NodeRoutes) Lenses(issue string) string { return "/api/v2/issues/" + issue + "/lenses" }

func (r NodeRoutes) Proposed(issue string) string {
	if r.Version == "v1" {
		return r.Under(issue, "/proposed")
	}
	return r.Under(issue, "/nodes?state="+graphstore.StateProposed)
}

func (r NodeRoutes) State(issue, address, state string) (method, path string, body map[string]any) {
	method = http.MethodPost
	if r.Version == "v2" {
		method = http.MethodPut
	}
	return method, r.Under(issue, NodePath(address, "state")), map[string]any{"state": state}
}

func (r NodeRoutes) Settle(issue, address string) (method, path string, body map[string]any) {
	if r.Version == "v2" {
		return r.State(issue, address, graphstore.StateSettled)
	}
	return http.MethodPost, r.Under(issue, NodePath(address, "settle")), map[string]any{}
}

func (r NodeRoutes) WriteStateAs(t *testing.T, handler http.Handler, issue, address, state, login string) *httptest.ResponseRecorder {
	t.Helper()
	method, path, body := r.State(issue, address, state)
	return DispatchRequest(t, handler, method, path, body, login)
}

func (r NodeRoutes) SettleAs(t *testing.T, handler http.Handler, issue, address, login string) *httptest.ResponseRecorder {
	t.Helper()
	if r.Version == "v1" {
		return DispatchRequest(t, handler, http.MethodPost, StatePath(issue, address, "settle"), nil, login)
	}
	return r.WriteStateAs(t, handler, issue, address, graphstore.StateSettled, login)
}
