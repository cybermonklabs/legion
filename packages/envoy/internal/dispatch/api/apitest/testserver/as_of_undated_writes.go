//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
)

func (w *AsOfThreadWorld) ReadTreesAt(t *testing.T, target string, cut asof.Cut) (any, []string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, WithAsOf(t, target, cut), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	w.Handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s with trees as of the cut: status=%d body=%s", target, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s with trees as of the cut: %s is %q, want the cut %s", target, contracts.DispatchAsOfHeader, named, cut)
	}
	return apitest.DecodeAsOfAnswer(t, target, response), apitest.AbsentPointers(response.Header().Get(contracts.DispatchAsOfAbsentHeader))
}
