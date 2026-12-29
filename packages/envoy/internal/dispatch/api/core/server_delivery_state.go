package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/metrics"
)

type ServerDeliveryState struct {
	SweepBatch            int
	DeliveryHub           *DeliveryHub
	DeliveryAcceptLatency *metrics.Histogram
	EventRelay            *EventStreamRelay
	Detached              duty.Work
	BeforeTreeStore       func()
}
