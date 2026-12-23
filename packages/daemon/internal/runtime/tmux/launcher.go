package tmux

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

type Launcher interface {
	Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error)
	Marker() string
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
}

// (paneuser.ModesFor). Session is the Oh My Pi session a fresh launch starts under
// (`--session-id`), which the runtime chose to register at the secrets broker before the pane
// opens (newPaneIdentity); "" lets Oh My Pi choose its own, and the Claude Code launch reads none.
type Host struct {
	StateDir, Legion string
	Modes            paneuser.Modes
	Session          string
}

func NewOmpLauncher(prefix []string, invocation string) Launcher {
	return ompLauncher{prefix: prefix, invocation: invocation}
}

type ompLauncher struct {
	prefix     []string
	invocation string
}

// Launch is innerCommand on promptFile, under host's Session where it names one. An Oh My Pi pane
// carries one pair of its own, and only when
func (l ompLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (string, []string, error) {
	var pairs []string
	if spec.ResumeSessionFile != "" {
		pairs = []string{"-e", runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
	}
	return innerCommand(l.prefix, l.invocation, spec, host.Session, promptFile), pairs, nil
}

func (ompLauncher) Marker() string { return "omp" }

func (ompLauncher) SessionsDir(_ runtime.SpawnSpec, _ Host, env map[string]string, workDir string) (string, error) {
	return ompdirs.SessionsDir(env, workDir)
}

func agentMarkers(launchers map[runtime.Backend]Launcher) (markers []string, agents string) {
	var names []string
	for backend, launcher := range launchers {
		markers = append(markers, launcher.Marker())
		names = append(names, runtime.Backends[backend].Name)
	}
	slices.Sort(markers)
	slices.Sort(names)
	return slices.Compact(markers), strings.Join(names, " or ")
}
