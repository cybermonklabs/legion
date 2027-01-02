package runtime

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Backend string

// BackendLegion runs a role's agent in Legion's Go harness, which holds its connection to the daemon
// itself, with its own enrolment, and runs the agent's tools in an executor in the claim's issue pod.
const (
	BackendOmp    Backend = "omp"
	BackendClaude Backend = "claude"
	BackendCodex  Backend = "codex"
	BackendLegion Backend = "legion"
)

// BackendInfo is what Legion knows of one backend. AgentProgram is the program that the launcher runs for it where
// acp_roles names the role, and is empty for a backend that the launcher does not run.
type BackendInfo struct {
	Name         string
	Roles        []claim.Role
	Why          string
	Runtimes     []string
	PromptPart   string
	AgentProgram string
}

var Backends = map[Backend]BackendInfo{
	BackendOmp: {Name: "OMP", Runtimes: []string{"tmux", "kubernetes"}, AgentProgram: shimwire.AgentProgramOhMyPi},
	BackendClaude: {
		Name:  "Claude Code",
		Roles: []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
		Why: "the architect's loop and the controller's are proven only on Oh My Pi; " +
			"Legion's live proofs cover the phase workers' loops on Claude Code",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "claude-mechanics.md",

		AgentProgram: shimwire.AgentProgramClaudeCode,
	},
	BackendCodex: {
		Name:       "Codex",
		Roles:      []claim.Role{claim.RoleImplementer},
		Why:        "native Codex is enabled for the built-in implementation phase",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "codex-mechanics.md",
	},
	BackendLegion: {
		Name:         "Legion's Go harness",
		Roles:        claim.RolesByCommand,
		Why:          "the Go harness runs only the roles whose agents read their task with a dispatch command",
		Runtimes:     []string{"kubernetes"},
		AgentProgram: shimwire.AgentProgramGoHarness,
	},
}

func Of(backend Backend) Backend {
	if backend == "" {
		return BackendOmp
	}
	return backend
}

func TmuxDispatchUsesOnlyBroker(backends []Backend) bool {
	return slices.Contains(backends, BackendCodex) && !slices.ContainsFunc(backends, func(backend Backend) bool {
		return Of(backend) != BackendOmp && backend != BackendCodex
	})
}

func BackendNames() []string {
	names := make([]string, 0, len(Backends))
	for backend := range Backends {
		names = append(names, string(backend))
	}
	slices.Sort(names)
	return names
}

func LookupBackend(backend Backend) (BackendInfo, error) {
	info, ok := Backends[Of(backend)]
	if !ok {
		return BackendInfo{}, fmt.Errorf("backend %q is not one of %s", backend, strings.Join(BackendNames(), ", "))
	}
	return info, nil
}

func (b BackendInfo) Runs(role claim.Role) bool {
	return b.Roles == nil || slices.Contains(b.Roles, role)
}

func (b BackendInfo) RunsWhat() string {
	return JoinRoles(b.Roles)
}

func (b BackendInfo) LaunchedBy(runtime string) bool {
	return slices.Contains(b.Runtimes, runtime)
}

func JoinRoles(roles []claim.Role) string {
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return strings.Join(names, ", ")
}
