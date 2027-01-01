//go:build testhooks

package testserver

import (
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (f *SightFixture) ServeReadControl(t *testing.T, route core.ApiRouteForTest, call apitest.SightCall, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	if caller, ok := f.WalkReadAs[route.Method+" "+route.Pattern]; ok {
		request := caller.Broker.Presenting(t, route.Method, call.Target, caller.Token, nil)
		for name, value := range headers {
			request.Header.Set(name, value)
		}
		response := httptest.NewRecorder()
		f.Rig.Handler.ServeHTTP(response, request)
		return response
	}
	return f.serveWith(route, call, apitest.SightControl, headers)
}
