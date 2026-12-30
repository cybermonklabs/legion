//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

func (tour *RouteTour) Walking(table []api.ApiRouteForTest) *RouteTour {
	tour.Routes = v2BoundRoutes(table)
	return tour
}
