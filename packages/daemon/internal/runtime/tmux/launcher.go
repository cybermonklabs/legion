package tmux

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ompdirs"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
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
	// whose environment is env (the pane's: the daemon's allow-listed variables, the XDG base
	// directories under the state directory, and the operator's pane variables) in workDir, keeps
	// its sessions, one folder per working directory: where a resume looks for a recorded session
	// that was carried onto this host from elsewhere (sessionFileOf), and for the file of a
	// session the claim recorded by its id alone (sessionFileByID).
	SessionsDir(spec runtime.SpawnSpec, host Host, env map[string]string, workDir string) (string, error)
}

// reviewerResumeChecker is the optional launch-time check a harness runs before a reviewer
// resumes. It is deliberately not a Launcher method: a backend that has no OMP resume flag has no
// check, and a non-reviewer launch must not pay for or be refused by it.
type reviewerResumeChecker interface {
	checkReviewerResume(context.Context, runtime.SpawnSpec, map[string]string, string) error
}

// Host is what a launch's command names of the daemon's host: its state directory and the `legion`
// binary every pane runs.
type Host struct {
	StateDir, Legion string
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

// Launch is innerCommand on promptFile. An Oh My Pi pane carries one pair of its own, and only when
// it resumes a recorded session: runtime.SessionExclusiveVariable set to 1, so a resume of a
// session another live process still holds ends the pane's Oh My Pi rather than moving it onto a
// session id the daemon never recorded. The pair comes after the operator's pane variables, which
// may not name it (runtime.PaneVariableRefusal). A fresh launch carries no pairs.
func (l ompLauncher) Launch(spec runtime.SpawnSpec, _ Host, promptFile string) (string, []string, error) {
	var pairs []string
	if spec.ResumeSessionFile != "" {
		pairs = []string{"-e", runtime.SessionExclusiveVariable + "=" + runtime.SessionExclusiveValue}
	}
	return innerCommand(l.prefix, l.invocation, spec, promptFile), pairs, nil
}

// Marker is "omp", which the invocation in an Oh My Pi pane's command line names.
func (ompLauncher) Marker() string { return "omp" }

// checkReviewerResume probes the configured invocation only for an OMP reviewer that resumes a
// recorded session. It runs where the pane will run, under its inherited environment, so an older
// host OMP blocks this reviewer before a pane opens while other live roles remain usable.
func (l ompLauncher) checkReviewerResume(ctx context.Context, spec runtime.SpawnSpec, env map[string]string, workDir string) error {
	if spec.Role != claim.RoleReviewer || spec.ResumeSessionFile == "" {
		return nil
	}
	names := slices.Sorted(maps.Keys(env))
	environ := make([]string, 0, len(names))
	for _, name := range names {
		environ = append(environ, name+"="+env[name])
	}
	image := capabilities.Image{
		Launch:  omplaunch.WithPrefix(l.prefix, l.invocation),
		Shown:   omplaunch.WithPrefixShown(l.prefix, l.invocation),
		Prefix:  l.prefix,
		Env:     environ,
		WorkDir: workDir,
	}
	flags, err := capabilities.ReadOmpSessionFlags(ctx, image)
	if err != nil {
		return fmt.Errorf("the configured Oh My Pi invocation %s could not be checked for --resume-in-cwd: %w", image.Shown, err)
	}
	if flags.ResumeInCWD != bootprobe.ResumeInCWDFlagTaken {
		return fmt.Errorf("the configured Oh My Pi invocation %s does not advertise --resume-in-cwd; this reviewer resume must keep its launch directory rather than fall back to the saved session directory: "+
			"install an Oh My Pi that takes --resume-in-cwd (the cybermonklabs/oh-my-pi releases from v18.18.6-sami.20261203-024609)",
			image.Shown)
	}
	return nil
}

// SessionsDir is where Oh My Pi, started under env in workDir, keeps its sessions
// (ompdirs.SessionsDir). A pane's environment never holds PI_CODING_AGENT_DIR, which would move the
// agent directory itself: the daemon's allow-list does not carry it and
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
