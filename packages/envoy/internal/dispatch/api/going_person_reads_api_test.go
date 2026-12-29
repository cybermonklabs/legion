package api_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
)

// TestEveryPersonReadHasATool holds every /api/v2 route a person may read, on the composed server
// a deployment serves, to a read of the command bar's catalogue, a stated reason it is left out,
// or the list of groups still to be built (everyPersonReadHasATool).
func TestEveryPersonReadHasATool(t *testing.T) {
	t.Parallel()
	api.EveryPersonReadHasATool(t, composed(t, apptest.WithoutTestHooks()), composed(t))
}

// TestThePersonReadInventorySaysWhatItCannotSee breaks the read inventory one fault at a time and
// holds it to naming each (personReadInventoryControls).
func TestThePersonReadInventorySaysWhatItCannotSee(t *testing.T) {
	t.Parallel()
	api.PersonReadInventoryControls(t, composed(t, apptest.WithoutTestHooks()))
}
