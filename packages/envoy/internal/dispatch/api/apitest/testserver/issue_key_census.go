//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (tour *RouteTour) MountedRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range ServedRoutes(tour.Served) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the server mounts no %s", name)
	return core.ApiRouteForTest{}
}
