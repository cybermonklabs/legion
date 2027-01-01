//go:build testhooks

package apitest

import (
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/sidebyside"
)

// driveTimes holds each text driveClock made, so that the side-by-side run's recorder can tell a time
// a drive read from its clock from one it read elsewhere.
var DriveTimes sync.Map

// driveClock is the time offset from now, in UTC and in layout, for a drive to name in a request. The
// side-by-side run sends its sides the time that lies as far from its own clock.
func DriveClock(offset time.Duration, layout string) string {
	text := time.Now().Add(offset).UTC().Format(layout)
	DriveTimes.Store(text, sidebyside.ClockTime{Text: text, Offset: offset, Layout: layout})
	return text
}
