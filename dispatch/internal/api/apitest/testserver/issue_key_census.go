//go:build testhooks

package testserver

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func (tour *RouteTour) MountedRoute(t *testing.T, name string) core.ApiRouteForTest {
	t.Helper()
	table := ServedRoutes(tour.Served)
	for _, route := range slices.Concat(core.RoutesAndEntries(table), table) {
		if route.Method+" "+route.Pattern == name {
			return route
		}
	}
	t.Fatalf("the server mounts no %s", name)
	return core.ApiRouteForTest{}
}
