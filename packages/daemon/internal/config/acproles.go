package config

import (
	"fmt"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const acpRolesKey = "acp_roles"

var acpRolesFirstVersion = []claim.Role{claim.RoleImplementer}

// ACPRole reports whether this role's agent runs the way in which the launcher speaks to its
// program and the agent reads its task from Dispatch.
func (c Config) ACPRole(role claim.Role) bool {
	return slices.Contains(c.ACPRoles, role)
}

func readACPRoles(value *yaml.Node, key string) ([]claim.Role, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a list of issue roles, such as [implementer]", key)
	}
	roles := make([]claim.Role, 0, len(value.Content))
	for index, node := range value.Content {
		var name string
		if node.Kind != yaml.ScalarNode || node.Decode(&name) != nil || !claim.IsRole(claim.Role(name)) {
			return nil, fmt.Errorf("%s entry %d is %q, which is no issue role (%s)", key, index+1, node.Value, runtime.JoinRoles(claim.Roles))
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
		case !slices.Contains(acpRolesFirstVersion, role):
			return fmt.Errorf("%s names %s, and the launcher runs only the implementer this way so far: take %s out of %s",
				acpRolesKey, role, role, acpRolesKey)
		case cfg.BackendFor(role) != runtime.BackendClaude:
			return fmt.Errorf("%s names %s, which needs worker_backends.%s to be claude (it is %s)", acpRolesKey, role, role, cfg.BackendFor(role))
		case cfg.Runtime.Kubernetes == nil:
			return fmt.Errorf("%s needs runtime.kubernetes: the launcher speaks to the agent's program in a pod, and this deployment runs %s",
				acpRolesKey, cfg.Runtime.Name)
		case cfg.Runtime.Kubernetes.Sandbox.selectsVirtual():
			return fmt.Errorf("%s names %s, and %s selects issues or repositories: the launcher runs no agent program in a virtual workspace so far. Empty %s or the selection",
				acpRolesKey, role, virtualKey, acpRolesKey)
		}
	}
	return nil
}
