package natscallout

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	if entry.AllProjects || entry.Kind == config.NATSEdgeListener || entry.Kind == config.NATSProofFrontier {
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
