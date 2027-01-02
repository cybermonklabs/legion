//go:build testhooks

package routes_test

import (
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

// EveryResolvingIDRouteAnswersTheNotFoundItNames is
// TestEveryResolvingIDRouteAnswersTheNotFoundItNames's walk.
func EveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, hooked []core.Route) {
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, api.ComposedRoutesForTest(hooked, nil))
}
