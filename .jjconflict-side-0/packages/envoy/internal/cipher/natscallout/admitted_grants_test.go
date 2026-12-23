//go:build unix

package natscallout

import (
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/natsgrant"
)

var operatorPhases = []natsgrant.OperatorPhase{
	natsgrant.OperatorPhaseReleased,
	natsgrant.OperatorPhasePrepare,
	natsgrant.OperatorPhaseHeld,
}

// admittedServiceGrants applies scopeGrant and guard to the service's broadest grant for each
// kind, and each grant of the operator's hold phases.
func admittedServiceGrants(kind config.NATSServiceKind, phases []natsgrant.OperatorPhase) []natsgrant.Permissions {
	entry := config.NATSService{Kind: kind, MachineID: "example-machine", AllProjects: true}
	if kind == config.NATSEdgeListener {
		entry.AllProjects, entry.Projects = false, []string{"PRIV"}
	} else if kind == config.NATSProofFrontier {
		entry.MachineID, entry.AllProjects, entry.Projects = "", false, []string{"EXAMPLE"}
	}
	var admitted []natsgrant.Permissions
	admit := func(entry config.NATSService, grant natsgrant.Permissions) {
		if scoped, err := scopeGrant(entry, grant); err == nil && guard(scoped) == nil {
			admitted = append(admitted, scoped)
		}
	}
	if kind == config.NATSOperator {
		for _, phase := range phases {
			admit(entry, natsgrant.Operator(phase))
		}
		return admitted
	}
	admit(entry, serviceGrant(entry))
	return admitted
}
