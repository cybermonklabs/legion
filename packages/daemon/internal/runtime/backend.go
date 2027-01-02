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

// BackendInfo is what Legion knows of one backend. AgentProgram is the program that the launcher runs for it.
type BackendInfo struct {
	Name         string
	Runtimes     []string
	PromptPart   string
	AgentProgram string
}

var Backends = map[Backend]BackendInfo{
	BackendOmp: {Name: "OMP", Runtimes: []string{"tmux", "kubernetes"}, AgentProgram: shimwire.AgentProgramOhMyPi},
	BackendClaude: {
		Name:       "Claude Code",
		Runtimes:   []string{"tmux", "kubernetes"},
		PromptPart: "claude-mechanics.md",

		AgentProgram: shimwire.AgentProgramClaudeCode,
	},
	BackendCodex: {
		Name:         "Codex",
		Runtimes:     []string{"tmux", "kubernetes"},
		PromptPart:   "codex-mechanics.md",
		AgentProgram: shimwire.AgentProgramCodex,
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

func JoinRoles(roles []claim.Role) string {
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return strings.Join(names, ", ")
}
