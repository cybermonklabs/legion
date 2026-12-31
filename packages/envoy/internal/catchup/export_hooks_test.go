//go:build testhooks

package catchup

import (
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/calls"
	"github.com/sjawhar/envoy/natsversion"
)

// PlantMoves has the calls go by what planted says of a session's move. It is for before Run, as GateBy.
func (s *Service) PlantMoves(planted func(session string) (calls.PlantedMove, bool)) {
	s.calls.(*calls.Calls).PlantMovesForTest(planted)
}

// GateBy has the gate go by rule in place of the hub's own one.
func (s *Service) GateBy(rule natsversion.HubRule) {
	s.newGate = func(connections ...func() *nats.Conn) *bus.HubGate {
		return bus.NewHubGateForTest(natsversion.ServiceCatchUp, rule, connections...)
	}
}
