//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func StatePath(issue, address, route string) string {
	return "/api/v1/issues/" + issue + NodePath(address, route)
}

func WriteStateAs(t *testing.T, handler http.Handler, issue, address, state, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPost, StatePath(issue, address, "state"), map[string]any{"state": state}, login)
}

func StateTupleCount(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return CountRows(t, database, `select count(*) from graph_tuples where kind = $1`, graphstore.AttributeState)
}

func RequireGoneRefused(t *testing.T, name string, response *httptest.ResponseRecorder, address string) {
	t.Helper()
	RequireRefusedNaming(t, name, response, http.StatusConflict, apicode.NodeGone.V1Name(), address)
}
