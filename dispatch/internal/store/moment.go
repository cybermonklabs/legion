package store

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func MomentOn(c clock.Clock) *time.Time {
	if c == nil {
		return nil
	}
	at := c.Now().Truncate(time.Microsecond)
	return &at
}
