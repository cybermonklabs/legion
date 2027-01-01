package delivery

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

const deliveryAcceptSeconds = "envoy_dispatch_delivery_accept_seconds"

func RegisterDeliveryAcceptState(s *core.Server, deps core.Deps) {
	if deps.Metrics == nil {
		return
	}
	s.DeliveryAcceptLatency = deps.Metrics.NewHistogram(
		deliveryAcceptSeconds, "Seconds from a Dispatch delivery attempt's creation to acceptance.",
		[]float64{0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60})
}
