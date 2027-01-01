//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func TableRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest((&api.ServerForTest{Server: &core.Server{}})) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the table holds no route %s", name)
	return core.ApiRouteForTest{}
}
