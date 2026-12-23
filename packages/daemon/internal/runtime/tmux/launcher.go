package tmux

import (
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// Launcher is how a pane runs one harness (runtime.Backends), as boot resolved it: the command the
// pane's `legion worker-shim` runs after `--`, and how a live pane running it is told from any other
// process.
type Launcher interface {
	// Launch is spec's inner command and the -e pairs its pane carries beside every pane's, with
	// whatever the harness keeps under the state directory for the claim made. promptFile is the
	// file launch wrote the claim's composed prompt to (runtime.WriteSystemPrompt), which the
	// command names as the agent's system prompt.
	Launch(spec runtime.SpawnSpec, host Host, promptFile string) (inner string, pairs []string, err error)
	// Marker is what the command line of a pane's process holds while the pane runs this harness:
	// the last tier of verifyPane (runsAgent).
	Marker() string
	// SessionsDir is the directory under which the harness, started for spec's claim in a pane
	// whose environment is env (the pane's: the daemon's own environment less the names Legion
	// owns, what the runtime sets, and the operator's pane variables) in workDir, keeps
	// its sessions, one folder per working directory: where a resume looks for a recorded session
	// that was carried onto this host from elsewhere (sessionFileOf), and for the file of a
	// session the claim recorded by its id alone (sessionFileByID).
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
}

// Host is what a launch's command names of the daemon's host: its state directory, the `legion`
// binary every pane runs, and the mode and group every file and directory a pane reads is
// written with, which is the zero Modes where the deployment names no pane user
// (paneuser.ModesFor). Session is the Oh My Pi session a fresh launch starts under
// (`--session-id`), which the runtime chose to register at the secrets broker before the pane
// opens (newPaneIdentity); "" lets Oh My Pi choose its own, and the Claude Code launch reads none.
type Host struct {
	StateDir, Legion string
	Modes            paneuser.Modes
	Session          string
}

// NewOmpLauncher is Oh My Pi's launch: the configured omp_launch_prefix and the invocation boot
// resolved (omplaunch.ResolveInvocation).
func NewOmpLauncher(prefix []string, invocation string) Launcher {
	return ompLauncher{prefix: prefix, invocation: invocation}
}

type ompLauncher struct {
	prefix     []string
	invocation string
}

// Launch is innerCommand on promptFile, under host's Session where it names one. An Oh My Pi pane
// carries one pair of its own, and only when
// it resumes a recorded session: runtime.SessionExclusiveVariable set to 1, so a resume of a
// session another live process still holds ends the pane's Oh My Pi rather than moving it onto a
// session id the daemon never recorded. The pair comes after the operator's pane variables, which
// may not name it (runtime.PaneVariableRefusal). A fresh launch carries no pairs.
func (l ompLauncher) Launch(spec runtime.SpawnSpec, host Host, promptFile string) (string, []string, error) {
	var pairs []string
	if spec.ResumeSessionFile != "" {
		pairs = []string{"-e", runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
	}
	return innerCommand(l.prefix, l.invocation, spec, host.Session, promptFile), pairs, nil
}

// Marker is "omp", which the invocation in an Oh My Pi pane's command line names.
func (ompLauncher) Marker() string { return "omp" }

// SessionsDir is where Oh My Pi, started under env in workDir, keeps its sessions
// (ompdirs.SessionsDir). A pane's environment never holds PI_CODING_AGENT_DIR, which would move the
// agent directory itself: PaneEnvironment drops it with the other names that place a session, and
// runtime.PaneVariableRefusal refuses it as a pane variable. A launch prefix that sets a profile is
// not read here, as ompdirs says of its own reads.
func (ompLauncher) SessionsDir(_ runtime.SpawnSpec, _ Host, env map[string]string, workDir string) (string, error) {
	return ompdirs.SessionsDir(env, workDir)
}

// agentMarkers are the markers of launchers, sorted, and the harnesses they run as one phrase, in
// the order their names sort: what verifyPane accepts and what it says a pane is not running.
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
