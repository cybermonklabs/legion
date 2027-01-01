package core

import (
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
)

type ServerDeliveryState struct {
	SweepBatch            int                   `json:"-" dispatch:"private"`
	DeliveryChanges       *delivery.ChangeMover `json:"-" dispatch:"private"`
	unfetchable           unfetchableCounter
	DeliveryHub           *DeliveryHub             `json:"-" dispatch:"private"`
	DeliveryAcceptLatency *metrics.Histogram       `json:"-" dispatch:"private"`
	EventRelay            *events.EventStreamRelay `json:"-" dispatch:"private"`
	RelayJoin             duty.Work                `json:"-" dispatch:"private"`
	Detached              duty.Work                `json:"-" dispatch:"private"`
	ForwardMergeReadBound time.Duration            `json:"-" dispatch:"private"`
}
