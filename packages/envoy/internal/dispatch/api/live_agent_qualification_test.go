//go:build testhooks && agentload

package api

import (
	"testing"
	"time"
)

//nolint:paralleltest // This qualification measures wall-clock latency over at least five minutes.
func TestAgentViewsRelayFiveMinutesAtTenTimesTheCurrentBusiestMinute(t *testing.T) {
	span := *agentLoadDuration
	if span == 0 {
		span = 5 * time.Minute
	}
	if span < 5*time.Minute {
		t.Fatal("the qualification duration must be at least 5m")
	}
	if *agentLoadBusiestMinute < 0 {
		t.Fatal("agent-load-busiest-minute is required: read the preceding 24 hours of production over every Dispatch process")
	}
	runAgentViewLoad(t, span, max(308, *agentLoadBusiestMinute))
}
