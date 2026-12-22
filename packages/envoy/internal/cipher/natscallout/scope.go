package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// scopeGrant keeps a grant whole if the entry asks for it whole or serviceGrant already built
// it for the entry's projects (proof-frontier). The edge entry always takes the machine's whole
// grant; the listener, not the broker entry, authorizes each agent token's projects. An entry
// scoped to exchange projects is refused because the auth service does not read those projects.
func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	if entry.AllProjects || entry.Kind == config.NATSProofFrontier {
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
