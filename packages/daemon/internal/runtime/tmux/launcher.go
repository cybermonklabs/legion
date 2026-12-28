package tmux

import (
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ompdirs"
	"github.com/cybermonklabs/legion/packages/daemon/internal/paneuser"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

type Launcher interface {
	Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error)
	Marker() string
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
}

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
