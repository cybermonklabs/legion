//go:build testhooks

package catchup

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/natsversion"
)

// GateBy has the gate go by rule in place of the hub's own one.
func (s *Service) GateBy(rule natsversion.HubRule) {
	s.newGate = func(connections ...func() *nats.Conn) *bus.HubGate {
		return bus.NewHubGateForTest(natsversion.ServiceCatchUp, rule, connections...)
	}
}
