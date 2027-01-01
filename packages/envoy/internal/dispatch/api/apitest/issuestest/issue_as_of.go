//go:build testhooks

package issuestest

import (
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewIssueAtCutServer(t *testing.T) (http.Handler, *store.Store, func()) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{TestHooks: true})
	settle := func() {
		t.Helper()
		apitest.AsOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
		testserver.AwaitBackgroundWrites(t, served)
		testserver.SafeHorizon(t, served)
	}
	return handler, database, settle
}

func ReadAsAlice[T any](t *testing.T, handler http.Handler, target string) (T, []string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[T](t, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}

func ListedRow(rows []displaymodel.IssueSummary, key string) (displaymodel.IssueSummary, bool) {
	index := slices.IndexFunc(rows, func(row displaymodel.IssueSummary) bool { return row.Key == key })
	if index < 0 {
		return displaymodel.IssueSummary{}, false
	}
	return rows[index], true
}
