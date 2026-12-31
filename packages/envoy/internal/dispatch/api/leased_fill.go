package api

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

func keyFillWait(share float64, walBytesPerSecond int64, elapsed time.Duration, walBytes int64) time.Duration {
	return duty.Pacing{Duty: share, WALBytesPerSecond: walBytesPerSecond}.Pause(elapsed, walBytes)
}
