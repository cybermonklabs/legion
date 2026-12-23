package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// Daemon entries take the verified account's exchange projects in the daemon
// callout path. Here an entry keeps its grant if it is unscoped or its service
// already built a grant for the explicit projects in the entry.
func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	if entry.AllProjects || entry.Kind == config.NATSEdgeListener || entry.Kind == config.NATSProofFrontier {
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
