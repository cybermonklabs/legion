//go:build testhooks

package testserver

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (step TourStep) SetupMethod(t *testing.T, tour *RouteTour) (*RouteTour, TourRequest) {
	t.Helper()
	if step.SetupIsolated != nil {
		return step.SetupIsolated(t, tour.register)
	}
	return tour, step.Setup(t, tour)
}

func (step TourStep) Route() string {
	if step.Internal {
		return step.Method + " " + core.InternalPrefix + step.Pattern
	}
	return step.Method + " /api/v2" + step.Pattern
}

func (step TourStep) NameMethod() string {
	if step.Name == "" {
		return step.Route()
	}
	return step.Route() + ": " + step.Name
}

// hook is whether the step sends its request to a test hook, which is no route of the tour: the
// side-by-side run alone sends it (sideBySideSteps).
func (step TourStep) Hook() bool { return strings.HasPrefix(step.Pattern, "/_test/") }
