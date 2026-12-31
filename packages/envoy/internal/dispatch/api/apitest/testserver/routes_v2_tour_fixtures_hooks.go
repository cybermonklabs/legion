//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

func (tour *RouteTour) Walking(table []core.ApiRouteForTest) *RouteTour {
	tour.Routes = v2BoundRoutes(table)
	return tour
}
