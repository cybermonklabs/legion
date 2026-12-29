//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (tour *RouteTour) MountedRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(tour.Served) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the server mounts no %s", name)
	return core.ApiRouteForTest{}
}
