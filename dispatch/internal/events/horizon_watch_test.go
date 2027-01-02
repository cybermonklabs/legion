//go:build testhooks

package events_test

import (
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/horizontest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// horizontest imports events, so of this directory's tests only an external one can import it.
func init() {
	events.HorizonStallWarning = horizontest.StallWarning
	events.WatchHorizon = func(t *testing.T, own *store.Store) fmt.Stringer {
		return horizontest.NewWatchInProcess(t, own)
	}
}
