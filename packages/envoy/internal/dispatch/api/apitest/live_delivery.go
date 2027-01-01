//go:build testhooks

package apitest

import (
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TickingDelivery() *events.LiveDelivery {
	var second atomic.Int64
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	return events.NewLiveDelivery(metrics.New(), clocktest.WithNow(clocktest.New(start), func() time.Time {
		return start.Add(time.Duration(second.Add(1)) * time.Second)
	}))
}
