package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

// scopeGrant is grant, entry's kind's grant, held to the projects entry may reach. An all-projects
// entry takes the grant whole. An edge listener's entry is refused: no grant serves an edge
// listener, since its grant kept the listener's consumer calls, which take any filter, so no hold
// could narrow it to the projects its entry names (dispatch://INFRA-6180, R1). Its entry still
// parses, so a broker starts under a setting that lists one. Any other entry would have to be held
// to the projects the broker's own exchange list gives its account, which this service does not
// read, so it refuses that entry's connection by name rather than admit it to every project.
func scopeGrant(entry config.NATSService, grant natsgrant.Permissions) (natsgrant.Permissions, error) {
	switch {
	case entry.Kind == config.NATSEdgeListener:
		return natsgrant.Permissions{}, refuse(labelEdgeListener, "edge listener refused: no grant serves an edge listener: service "+entry.Name())
	case entry.AllProjects:
		return grant, nil
	}
	return natsgrant.Permissions{}, refuse(labelHeldToProjects, "held to exchange projects, which this broker cannot read: service "+entry.Name())
}
