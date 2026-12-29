package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEveryPersonRouteHasATool holds every /api/v2 route a person may call that writes, on the
// composed server a deployment serves, to an operation of the command bar, a stated reason it is
// left out, or the list of groups still to be built (everyPersonRouteHasATool).
func TestEveryPersonRouteHasATool(t *testing.T) {
	t.Parallel()
	api.EveryPersonRouteHasATool(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}

// TestThePersonRouteInventorySaysWhatItCannotSee breaks the inventory one fault at a time and
// holds it to naming each (personRouteInventoryControls).
func TestThePersonRouteInventorySaysWhatItCannotSee(t *testing.T) {
	t.Parallel()
	api.PersonRouteInventoryControls(t, composed(t, apptest.WithoutTestHooks()))
}

// TestEveryBoundRouteRecordsItsRow holds every route the bar's operations bind to a handler that
// records an approved row's outcome, so no route counts as bound while a row on it cannot land
// (everyBoundRouteRecordsItsRow).
func TestEveryBoundRouteRecordsItsRow(t *testing.T) {
	t.Parallel()
	api.EveryBoundRouteRecordsItsRow(t)
}

// TestTheBoundRouteLandingWalkSaysWhatItCannotSee breaks the landing walk one fault at a time and
// holds it to naming each (boundRouteLandingControls).
func TestTheBoundRouteLandingWalkSaysWhatItCannotSee(t *testing.T) {
	t.Parallel()
	api.BoundRouteLandingControls(t)
}
