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
	Runtimes   []string
	PromptPart string
}

var Backends = map[Backend]BackendInfo{
	BackendOmp: {Name: "OMP", Runtimes: []string{"tmux", "kubernetes"}},
	BackendClaude: {
		Name:       "Claude Code",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "claude-mechanics.md",
	},
	BackendCodex: {
		Name:       "Codex",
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

func (b BackendInfo) LaunchedBy(runtime string) bool {
	return slices.Contains(b.Runtimes, runtime)
}

// BundleRows are the rows of the role bundle that Claude Code and Codex take a role's skills and agents from.
var BundleRows = append(slices.Clone(claim.Roles), claim.RoleController)

// BundleRow is the row a role reads: its own, or the implementer's for a role an issue's plan defines.
func BundleRow(role claim.Role) claim.Role {
	if slices.Contains(BundleRows, role) {
		return role
	}
	return claim.RoleImplementer
}

func JoinRoles(roles []claim.Role) string {
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return strings.Join(names, ", ")
}
