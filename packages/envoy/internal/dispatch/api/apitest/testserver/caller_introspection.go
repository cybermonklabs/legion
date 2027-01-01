//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func IntrospectionRoute(t *testing.T, table []core.ApiRouteForTest, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range table {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("%s is not mounted", name)
	return core.ApiRouteForTest{}
}
