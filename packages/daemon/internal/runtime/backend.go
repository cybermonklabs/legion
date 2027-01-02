package runtime

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type Backend string

const (
	BackendOmp    Backend = "omp"
	BackendClaude Backend = "claude"
	BackendCodex  Backend = "codex"
)

// BackendInfo is what Legion knows of one backend. AgentProgram is the program that the launcher runs for it where
// acp_roles names the role. Provider is the one provider whose models it serves, empty for a backend that serves several.
type BackendInfo struct {
	Name         string
	Roles        []claim.Role
	Why          string
	Runtimes     []string
	PromptPart   string
	AgentProgram string
	Provider     string
}

var Backends = map[Backend]BackendInfo{
	BackendOmp: {Name: "OMP", Runtimes: []string{"tmux", "kubernetes"}, AgentProgram: shimwire.AgentProgramOhMyPi},
	BackendClaude: {
		Name:  "Claude Code",
		Roles: []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
		Why: "the architect's loop and the controller's are proven only on Oh My Pi; " +
			"Legion's live proofs cover the phase workers' loops on Claude Code. " +
			"The architect and the controller run on it where acp_roles names them",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "claude-mechanics.md",

		AgentProgram: shimwire.AgentProgramClaudeCode,
		Provider:     "anthropic",
	},
	BackendCodex: {
		Name:         "Codex",
		Roles:        []claim.Role{claim.RoleImplementer},
		Why:          "the daemon's own bridge to Codex serves the implementer alone. Every other role runs on it where acp_roles names them",
		Runtimes:     []string{"tmux", "kubernetes"},
		PromptPart:   "codex-mechanics.md",
		AgentProgram: shimwire.AgentProgramCodex,
		Provider:     "openai",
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

// RunsOrdered says that b runs role where the pod's launcher starts its program.
func (b BackendInfo) RunsOrdered(role claim.Role) bool {
	return b.Runs(role) || b.AgentProgram != "" && claim.ByCommand(role)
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
