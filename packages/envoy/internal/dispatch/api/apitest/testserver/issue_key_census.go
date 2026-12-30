//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func (tour *RouteTour) MountedRoute(t *testing.T, name string) api.ApiRouteForTest {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(tour.Served) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the server mounts no %s", name)
	return api.ApiRouteForTest{}
}
