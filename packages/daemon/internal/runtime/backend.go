package runtime

import (
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

type Backend string

const (
	BackendOmp    Backend = "omp"
	BackendClaude Backend = "claude"
	BackendCodex  Backend = "codex"
)

type BackendInfo struct {
	Name       string
	Roles      []claim.Role
	Why        string
	Runtimes   []string
	PromptPart string
	// Ordered says that the pod's launcher can start the program for an agent that gets its task with a command.
	Ordered bool
}

var Backends = map[Backend]BackendInfo{
	BackendOmp: {Name: "OMP", Runtimes: []string{"tmux", "kubernetes"}},
	BackendClaude: {
		Name:  "Claude Code",
		Roles: []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger},
		Why: "the architect's loop and the controller's are proven only on Oh My Pi; " +
			"Legion's live proofs cover the phase workers' loops on Claude Code. " +
			"The architect and the controller run on it where acp_roles names them",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "claude-mechanics.md",
		Ordered:    true,
	},
	BackendCodex: {
		Name:       "Codex",
		Roles:      []claim.Role{claim.RoleImplementer},
		Why:        "native Codex is enabled for the built-in implementation phase",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "codex-mechanics.md",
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
	return b.Runs(role) || b.Ordered && claim.ByCommand(role)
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
