package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	if entry.AllProjects || entry.Kind == config.NATSEdgeListener || entry.Kind == config.NATSProofFrontier || entry.Kind == config.NATSConsumerAge {
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
