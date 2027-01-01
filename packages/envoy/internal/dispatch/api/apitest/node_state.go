//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func StatePath(issue, address, route string) string {
	return "/api/v1/issues/" + issue + NodePath(address, route)
}

func StateTupleCount(t *testing.T, database *store.Store) int64 {
	t.Helper()
	return CountRows(t, database, `select count(*) from graph_tuples where kind = $1`, graphstore.AttributeState)
}

func RequireGoneRefused(t *testing.T, name string, response *httptest.ResponseRecorder, address string) {
	t.Helper()
	RequireRefusedNaming(t, name, response, http.StatusConflict, apicode.NodeGone.V1Name(), address)
}
