package core

import (
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/duty"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/internal/metrics"
)

type ServerDeliveryState struct {
	SweepBatch            int                      `json:"-" dispatch:"private"`
	DeliveryHub           *DeliveryHub             `json:"-" dispatch:"private"`
	DeliveryAcceptLatency *metrics.Histogram       `json:"-" dispatch:"private"`
	EventRelay            *events.EventStreamRelay `json:"-" dispatch:"private"`
	RelayJoin             duty.Work                `json:"-" dispatch:"private"`
	Detached              duty.Work                `json:"-" dispatch:"private"`
	ForwardMergeReadBound time.Duration            `json:"-" dispatch:"private"`
}
