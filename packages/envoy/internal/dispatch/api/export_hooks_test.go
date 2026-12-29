//go:build testhooks

package api

import (
	"testing"
)

// V2RouteTour is TestV2RouteTour's walk.
func V2RouteTour(t *testing.T, hooked []Route) {
	v2RouteTour(t, composedRoutes(hooked, nil))
}

// V2RouteTourRefusalsAreListedOnTheirOperations is
// TestV2RouteTourRefusalsAreListedOnTheirOperations's walk.
func V2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, hooked []Route) {
	v2RouteTourRefusalsAreListedOnTheirOperations(t, composedRoutes(hooked, nil))
}

// V2Refusals is TestV2Refusals' walk.
func V2Refusals(t *testing.T, hooked []Route) {
	v2Refusals(t, composedRoutes(hooked, nil))
}

// EveryResolvingIDRouteAnswersTheNotFoundItNames is
// TestEveryResolvingIDRouteAnswersTheNotFoundItNames's walk.
func EveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, hooked []Route) {
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, composedRoutes(hooked, nil))
}

// EveryKeyedCreateReplaysWithoutAnotherCreation is
// TestEveryKeyedCreateReplaysWithoutAnotherCreation's walk.
func EveryKeyedCreateReplaysWithoutAnotherCreation(t *testing.T, served []Route) {
	everyKeyedCreateReplaysWithoutAnotherCreation(t, composedRoutes(served, nil))
}
