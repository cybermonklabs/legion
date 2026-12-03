package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// scopeGrant keeps a grant whole if the entry asks for it whole or serviceGrant already built
// it for the entry's projects. An edge listener's projects name its role subjects and their
// exception lanes, but its read reaches the whole bus. A proof frontier entry with named projects
// gets one Dispatch consumer per project. Any other scoped entry would use the account's exchange
// projects, which this service does not read, so it refuses that connection.
func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	if entry.AllProjects || entry.Kind == config.NATSEdgeListener ||
		(entry.Kind == config.NATSProofFrontier && len(entry.Projects) > 0) {
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
