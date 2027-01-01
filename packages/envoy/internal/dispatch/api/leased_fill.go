package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// FillMinDuty is the smallest Duty that a setting may give a fill.
const FillMinDuty = 0.001

func keyFillWait(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
	return duty.FillPacing{Duty: share, WALBytesPerSecond: walBytesPerSecond}.Pause(elapsed, walBytes)
}
