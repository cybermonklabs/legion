//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (f *SightFixture) ServeReadControl(t *testing.T, route core.ApiRouteForTest, call apitest.SightCall) *httptest.ResponseRecorder {
	t.Helper()
	if caller, ok := f.WalkReadAs[route.Method+" "+route.Pattern]; ok {
		request := caller.Broker.Presenting(t, route.Method, call.Target, caller.Token, nil)
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	return f.Serve(route, call, apitest.SightControl)
}
