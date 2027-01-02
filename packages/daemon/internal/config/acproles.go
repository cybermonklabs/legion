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
		case !claim.ByCommand(role):
			return fmt.Errorf("%s names %s, and the launcher runs only these roles this way so far: %s. Take %s out of %s",
				acpRolesKey, role, runtime.JoinRoles(claim.RolesByCommand), role, acpRolesKey)
		case runtime.Backends[cfg.BackendFor(role)].AgentProgram == "":
			return fmt.Errorf("%s names %s, which needs worker_backends.%s to be %s, %s or %s (it is %s)",
				acpRolesKey, role, role, runtime.BackendClaude, runtime.BackendCodex, runtime.BackendOmp, cfg.BackendFor(role))
		case role == claim.RoleImplementer && len(cfg.CodexIssues) > 0:
			return fmt.Errorf("%s names %s, and %s gives some issues a %s on the daemon's own bridge to Codex: take one of the two settings out",
				acpRolesKey, role, codexIssuesKey, role)
		case cfg.BackendFor(role) != runtime.BackendClaude && cfg.Runtime.Kubernetes == nil:
			return fmt.Errorf("%s names %s on %s, which needs runtime.kubernetes: under %s the launcher runs Claude Code only. Name claude in worker_backends.%s, or take %s out of %s",
				acpRolesKey, role, runtime.Backends[cfg.BackendFor(role)].Name, cfg.Runtime.Name, role, role, acpRolesKey)
		case cfg.Runtime.Kubernetes != nil && cfg.Runtime.Kubernetes.Sandbox.selectsVirtual():
			return fmt.Errorf("%s names %s, and %s selects issues or repositories: the launcher runs no agent program in a virtual workspace so far. Empty %s or the selection",
				acpRolesKey, role, virtualKey, acpRolesKey)
		}
	}
	return nil
}
