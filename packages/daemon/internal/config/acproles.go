package config

import (
	"fmt"
	"maps"
	"slices"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const acpRolesKey = "acp_roles"

// ACPRole reports whether this role's agent runs the way in which the launcher speaks to its
// program: an issue role's agent reads its task from Dispatch, and the controller's, which runs only
// on Oh My Pi in its actor, reads none and takes its messages alone. The launcher closes and opens
// the turn admission only of such a program, so a quiet suspend of the controller's actor needs the
// controller named here.
func (c Config) ACPRole(role claim.Role) bool {
	return slices.Contains(c.ACPRoles, role)
}

// PanesUseOnlyTheBroker reports whether no agent in a tmux pane presents the token of dispatch_token_file. A pane of
// Codex, and one of Oh My Pi outside acp_roles, trades a session of its own at the secrets broker.
func (c Config) PanesUseOnlyTheBroker() bool {
	return len(c.ACPRoles) == 0 && runtime.TmuxDispatchUsesOnlyBroker(c.Backends())
}

func readACPRoles(value *yaml.Node, key string) ([]claim.Role, error) {
	if value.Tag == "!!null" {
		return nil, nil
	}
	if value.Kind != yaml.SequenceNode {
		return nil, fmt.Errorf("%s must be a list of Legion's roles, such as [implementer]", key)
	}
	roles := make([]claim.Role, 0, len(value.Content))
	for index, node := range value.Content {
		var name string
		if node.Kind != yaml.ScalarNode || node.Decode(&name) != nil || !claim.IsRole(claim.Role(name)) && !claim.ByCommand(claim.Role(name)) {
			return nil, fmt.Errorf("%s entry %d is %q, which is no role of Legion (%s)", key, index+1, node.Value, runtime.JoinRoles(claim.RolesByCommand))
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
	for _, role := range slices.Sorted(maps.Keys(cfg.WorkerBackends)) {
		backend := cfg.WorkerBackends[role]
		if info := runtime.Backends[backend]; (claim.IsRole(role) || claim.ByCommand(role)) && !info.Runs(role) && !cfg.ACPRole(role) {
			return roleNotRun("worker_backends", role, backend, info)
		}
	}
	for _, role := range cfg.ACPRoles {
		switch {
		case !claim.ByCommand(role):
			return fmt.Errorf("%s names %s, and the launcher runs only these roles this way so far: %s. Take %s out of %s",
				acpRolesKey, role, runtime.JoinRoles(claim.RolesByCommand), role, acpRolesKey)
		case role == claim.RoleController && cfg.ControllerLaunch != ControllerLaunchDaemon:
			return fmt.Errorf("%s names %s, which needs controller: daemon: a controller that a person starts runs in that person's own Oh My Pi",
				acpRolesKey, role)
		case role == claim.RoleController && cfg.Runtime.Name == RuntimeActors && cfg.BackendFor(role) != runtime.BackendOmp:
			return fmt.Errorf("%s names the %s, whose program runs on %s only under runtime.%s, where the actor's start runs it (worker_backends.%s is %s)",
				acpRolesKey, role, runtime.BackendOmp, RuntimeActors, role, cfg.BackendFor(role))
		case runtime.Backends[cfg.BackendFor(role)].AgentProgram == "":
			return fmt.Errorf("%s names %s, which needs worker_backends.%s to be %s, %s or %s (it is %s)",
				acpRolesKey, role, role, runtime.BackendClaude, runtime.BackendCodex, runtime.BackendOmp, cfg.BackendFor(role))
		case role == claim.RoleImplementer && len(cfg.CodexIssues) > 0:
			return fmt.Errorf("%s names %s, and %s gives some issues a %s on the daemon's own bridge to Codex: take one of the two settings out",
				acpRolesKey, role, codexIssuesKey, role)
		case cfg.BackendFor(role) == runtime.BackendCodex && cfg.Runtime.Kubernetes == nil:
			return fmt.Errorf("%s names %s on Codex, which needs runtime.kubernetes: under %s the launcher runs Claude Code and Oh My Pi only. Name omp or claude in worker_backends.%s, or take %s out of %s",
				acpRolesKey, role, cfg.Runtime.Name, role, role, acpRolesKey)
		case role == claim.RoleArchitect && cfg.Runtime.Kubernetes != nil && cfg.Runtime.Kubernetes.AgentSecrets == nil:
			return fmt.Errorf("%s names %s, which needs %s: an architect registers its plan, takes a task and closes its issue at the daemon with the key that this block gives each process",
				acpRolesKey, role, agentSecretsKey)
		case cfg.Runtime.Kubernetes == nil && cfg.DispatchURL != "" && cfg.DispatchTokenFile == "":
			return fmt.Errorf("%s names %s, which needs dispatch_token_file under %s: the file holds the token that the agent and its launcher present to Dispatch",
				acpRolesKey, role, cfg.Runtime.Name)
		case cfg.Runtime.Kubernetes != nil && cfg.Runtime.Kubernetes.Sandbox.selectsVirtual():
			return fmt.Errorf("%s names %s, and %s selects issues or repositories: the launcher runs no agent program in a virtual workspace so far. Empty %s or the selection",
				acpRolesKey, role, virtualKey, acpRolesKey)
		}
	}
	takesTasks := func(role claim.Role) bool { return role != claim.RoleController }
	if k := cfg.Runtime.Kubernetes; slices.ContainsFunc(cfg.ACPRoles, takesTasks) && k != nil && !k.AgentSecrets.RegistersPodSessions() {
		return fmt.Errorf("%s needs %s.exchange_audience: the daemon must register each pod worker's key before it can read its task",
			acpRolesKey, agentSecretsKey)
	}
	return nil
}
