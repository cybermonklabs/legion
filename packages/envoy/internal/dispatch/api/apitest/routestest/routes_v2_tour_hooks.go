//go:build testhooks

package routestest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

func WitnessedTour(t *testing.T) *testserver.RouteTour {
	t.Helper()
	return Witnessed(t, testserver.NewRouteTourServing(t, apptest.RegisterModules))
}

func Witnessed(t *testing.T, tour *testserver.RouteTour) *testserver.RouteTour {
	t.Helper()
	apitest.InstallDependencyWitness(t, tour.Database)
	return tour
}
