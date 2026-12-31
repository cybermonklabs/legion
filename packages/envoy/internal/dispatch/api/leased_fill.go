package api

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
)

// FillMinDuty is the smallest Duty that a setting may give a fill.
const FillMinDuty = 0.001

func keyFillWait(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
	return search.FillPacing{Duty: share, WALBytesPerSecond: walBytesPerSecond}.Pause(elapsed, walBytes)
}
