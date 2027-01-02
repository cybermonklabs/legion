package config

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const acpRolesKey = "acp_roles"

// ACPRole reports whether this role's agent runs the way in which the launcher speaks to its
// program: an issue role's agent reads its task from Dispatch, and the controller's reads none and
// takes its messages alone. The launcher closes and opens the turn admission only of such a
// program, so a quiet suspend of the controller's actor needs the controller named here.
func (c Config) ACPRole(role claim.Role) bool {
	return slices.Contains(c.ACPRoles, role)
}

func readACPRoles(value *yaml.Node, key string) ([]claim.Role, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a list of issue roles or the controller, such as [implementer]", key)
	}
	roles := make([]claim.Role, 0, len(value.Content))
	for index, node := range value.Content {
		var name string
		if node.Kind != yaml.ScalarNode || node.Decode(&name) != nil || !claim.IsRole(claim.Role(name)) && claim.Role(name) != claim.RoleController {
			return nil, fmt.Errorf("%s entry %d is %q, which is no issue role (%s) and not the %s", key, index+1, node.Value,
				runtime.JoinRoles(claim.Roles), claim.RoleController)
		}
		role := claim.Role(name)
		if slices.Contains(roles, role) {
			return nil, fmt.Errorf("%s names %s twice", key, role)
		}
		roles = append(roles, role)
	}
	return roles, nil
}

func checkACPRoles(cfg Config) error {
	for _, role := range cfg.ACPRoles {
		switch {
		case role == claim.RoleController && cfg.Runtime.Name != RuntimeActors:
			return fmt.Errorf("%s names the %s, and the launcher runs the %s's program only in its actor (runtime.%s). Take %s out of %s",
				acpRolesKey, role, role, RuntimeActors, role, acpRolesKey)
		case role != claim.RoleController && !claim.ByCommand(role):
			return fmt.Errorf("%s names %s, and the launcher runs only these roles this way so far: %s, and the %s. Take %s out of %s",
				acpRolesKey, role, runtime.JoinRoles(claim.RolesByCommand), claim.RoleController, role, acpRolesKey)
		case cfg.BackendFor(role) != runtime.BackendClaude:
			return fmt.Errorf("%s names %s, which needs worker_backends.%s to be claude (it is %s)", acpRolesKey, role, role, cfg.BackendFor(role))
		case cfg.Runtime.Kubernetes != nil && cfg.Runtime.Kubernetes.Sandbox.selectsVirtual():
			return fmt.Errorf("%s names %s, and %s selects issues or repositories: the launcher runs no agent program in a virtual workspace so far. Empty %s or the selection",
				acpRolesKey, role, virtualKey, acpRolesKey)
		}
	}
	return nil
}
