package tmux

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var noServerStderr = regexp.MustCompile(`no server running|no current target|server exited unexpectedly|error connecting to .*\(No such file or directory\)`)

var paneGoneStderr = regexp.MustCompile(`can't find pane|` + noServerStderr.String())

var windowGoneStderr = regexp.MustCompile(`can't find window|` + noServerStderr.String())

func targetAbsent(res result) bool {
	return noServerStderr.MatchString(res.stderr) || strings.HasPrefix(res.stderr, "no such session") ||
		strings.HasPrefix(res.stderr, "can't find session")
}

type paneLookupStatus int

const (
	panePresent paneLookupStatus = iota
	paneAbsent
	paneLookupFailed
)

type paneLookup struct {
	status paneLookupStatus
	pid    int
	detail string
}

func readPaneLookup(paneID string, res result) paneLookup {
	if res.timedOut > 0 {
		return paneLookup{status: paneLookupFailed, detail: fmt.Sprintf("list-panes -t %s timed out after %s", paneID, res.timedOut)}
	}
	if res.exitCode != 0 {
		stderr := strings.TrimSpace(res.stderr)
		if paneGoneStderr.MatchString(stderr) {
			return paneLookup{status: paneAbsent}
		}
		detail := fmt.Sprintf("list-panes -t %s exited %d", paneID, res.exitCode)
		if res.signal != "" {
			detail = fmt.Sprintf("list-panes -t %s was ended by %s", paneID, res.signal)
		}
		if stderr != "" {
			detail += ": " + stderr
		}
		return paneLookup{status: paneLookupFailed, detail: detail}
	}
	for _, line := range strings.Split(res.stdout, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 || fields[0] != paneID {
			continue
		}
		pid := 0
		if len(fields) > 1 {
			pid, _ = strconv.Atoi(fields[1])
		}
		if pid <= 0 {
			return paneLookup{
				status: paneLookupFailed,
				detail: fmt.Sprintf("list-panes -t %s reported an unparseable pid for %s: %s", paneID, paneID, strings.Join(fields, " ")),
			}
		}
		return paneLookup{status: panePresent, pid: pid}
	}
	return paneLookup{status: paneAbsent}
}

type verdictReason int

const (
	reasonVerified verdictReason = iota
	reasonPaneGone
	reasonListingFailed
	reasonPidMismatch
	reasonStatUnreadable
	reasonStartMismatch
	reasonNotAgent
)

type verdict struct {
	reason        verdictReason
	observedPid   int
	observedTicks uint64
	detail        string
	// launcherRuns says that the recorded launcher lives and the pane is not its own any more.
	launcherRuns bool
}

func (v verdict) verified() bool { return v.reason == reasonVerified }

func describeVerdict(pane string, recorded incarnation, v verdict) string {
	identity := fmt.Sprintf("recorded pid %d start %d", recorded.pid, recorded.ticks)
	switch v.reason {
	case reasonPaneGone:
		return fmt.Sprintf("pane %s is gone", pane)
	case reasonListingFailed:
		return fmt.Sprintf("cannot verify pane %s: %s", pane, v.detail)
	case reasonPidMismatch:
		return fmt.Sprintf("pane %s now runs pid %d (%s)", pane, v.observedPid, identity)
	case reasonStatUnreadable:
		return fmt.Sprintf("pane %s pid %d has no readable /proc stat (%s)", pane, v.observedPid, identity)
	case reasonStartMismatch:
		return fmt.Sprintf("pane %s runs pid %d started at %d (%s)", pane, v.observedPid, v.observedTicks, identity)
	case reasonNotAgent:
		return fmt.Sprintf("pane %s pid %d is not running %s (%s)", pane, v.observedPid, v.detail, identity)
	default:
		return fmt.Sprintf("pane %s runs its recorded process", pane)
	}
}

// verifyPane tells whether a pane runs its recorded process. A launcher outlives its pane while it ends
// what runs below it, and the id of the pane can by then be another agent's. So only the end of the
// recorded process shows that a launcher has ended.
func (r *Runtime) verifyPane(ctx context.Context, pane string, recorded incarnation) (verdict, error) {
	v, err := r.readPane(ctx, pane, recorded)
	if err != nil || !recorded.launcher || v.verified() || v.reason == reasonListingFailed {
		return v, err
	}
	ticks, alive, err := r.startTicks(recorded.pid)
	if err != nil {
		return verdict{}, err
	}
	if alive && ticks == recorded.ticks {
		return verdict{reason: reasonListingFailed, launcherRuns: true,
			detail: fmt.Sprintf("its launcher %d still runs, and %s", recorded.pid, describeVerdict(pane, recorded, v))}, nil
	}
	return v, nil
}

func (r *Runtime) readPane(ctx context.Context, pane string, recorded incarnation) (verdict, error) {
	res, err := r.run(ctx, listPaneArgv(r.socket, pane))
	if err != nil {
		return verdict{}, err
	}
	lookup := readPaneLookup(pane, res)
	switch lookup.status {
	case paneLookupFailed:
		return verdict{reason: reasonListingFailed, detail: lookup.detail}, nil
	case paneAbsent:
		return verdict{reason: reasonPaneGone}, nil
	}
	if lookup.pid != recorded.pid {
		return verdict{reason: reasonPidMismatch, observedPid: lookup.pid}, nil
	}
	ticks, alive, err := r.startTicks(lookup.pid)
	if err != nil {
		return verdict{}, err
	}
	if !alive {
		return verdict{reason: reasonStatUnreadable, observedPid: lookup.pid}, nil
	}
	if ticks != recorded.ticks {
		return verdict{reason: reasonStartMismatch, observedPid: lookup.pid, observedTicks: ticks}, nil
	}
	if recorded.launcher {
		return verdict{reason: reasonVerified}, nil
	}
	agent, err := r.runsAgent(lookup.pid)
	if err != nil {
		return verdict{}, err
	}
	if !agent {
		return verdict{reason: reasonNotAgent, observedPid: lookup.pid, detail: r.agents}, nil
	}
	return verdict{reason: reasonVerified}, nil
}

// VerifyIssueWorkspace confirms that a previously bound legacy pane remains in its issue copy.
func (r *Runtime) VerifyIssueWorkspace(ctx context.Context, loc runtime.Locator, repo ghrepo.Repository, issue string) error {
	root, err := workspace.Location(r.stateDir, repo, issue)
	if err != nil {
		return err
	}
	return r.verifyProcessDirectory(ctx, loc, root.Dir)
}

// VerifyTaskWorktree reads the live shim's directory before the daemon reuses its pane.
func (r *Runtime) VerifyTaskWorktree(ctx context.Context, loc runtime.Locator, repo ghrepo.Repository, issue, name string) error {
	root, err := workspace.Location(r.stateDir, repo, issue)
	if err != nil {
		return err
	}
	task, err := workspace.TaskLocation(root, name)
	if err != nil {
		return err
	}
	if err := r.verifyProcessDirectory(ctx, loc, task.Dir); err != nil {
		return err
	}
	return workspace.CheckTaskWorktree(task)
}

func (r *Runtime) verifyProcessDirectory(ctx context.Context, loc runtime.Locator, dir string) error {
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return err
	}
	v, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return err
	}
	if !v.verified() {
		return fmt.Errorf("cannot verify worktree %s: %s", dir, describeVerdict(pane, inc, v))
	}
	shim := inc
	if r.pane != nil {
		pid, uid, err := r.paneShim(inc)
		if err != nil {
			return err
		}
		if uid != r.pane.Account().UID {
			return fmt.Errorf("pane %s has a worker shim with unexpected uid %d", pane, uid)
		}
		ticks, alive, err := r.startTicks(pid)
		if err != nil || !alive {
			return fmt.Errorf("cannot verify worker shim %d in pane %s: running=%t, error=%v", pid, pane, alive, err)
		}
		shim = incarnation{pid: pid, ticks: ticks}
	}
	match, err := r.matchesProcessDirectory(ctx, shim.pid, dir)
	if err != nil {
		return fmt.Errorf("read pane %s's working directory: %w", pane, err)
	}
	if !match {
		return fmt.Errorf("pane %s's worker shim is outside task worktree %s", pane, dir)
	}
	for _, p := range []incarnation{shim, inc} {
		ticks, alive, err := r.startTicks(p.pid)
		if err != nil || !alive || ticks != p.ticks {
			return fmt.Errorf("pane %s's process %d could not be reverified after reading its working directory: running=%t, error=%v", pane, p.pid, alive, err)
		}
	}
	return nil
}

func (r *Runtime) matchesProcessDirectory(ctx context.Context, pid int, dir string) (bool, error) {
	cwd := fmt.Sprintf("/proc/%d/cwd", pid)
	if r.pane == nil {
		processDir, err := os.Stat(cwd)
		if err != nil {
			return false, err
		}
		expected, err := os.Stat(dir)
		return err == nil && os.SameFile(processDir, expected), err
	}
	answer, err := paneuser.HostOne[paneuser.RunAnswer](ctx, r.pane.Switch(), paneuser.OpRun, paneuser.RunRequest{
		Argv: []string{"/usr/bin/stat", "-Lc", "%d:%i", "--", cwd, dir}, Dir: dir,
	})
	if err != nil {
		return false, err
	}
	if answer.Exit != 0 || answer.Error != "" {
		return false, fmt.Errorf("stat exited %d: %s %s", answer.Exit, answer.Error, strings.TrimSpace(answer.Stderr))
	}
	files := strings.Fields(answer.Stdout)
	if len(files) != 2 {
		return false, fmt.Errorf("stat returned %q for two directories", answer.Stdout)
	}
	return files[0] == files[1], nil
}

func processGone(err error) bool {
	return fault.ProcError(fault.ProcAlive, err).Class == fault.Gone
}

func (r *Runtime) startTicks(pid int) (ticks uint64, alive bool, err error) {
	stat, err := r.readProc(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if processGone(err) {
			return 0, false, nil
		}
		return 0, false, err
	}
	ticks, err = parseProcStatStartTicks(string(stat))
	if err != nil {
		return 0, false, err
	}
	return ticks, true, nil
}

func (r *Runtime) serverFork(pid int) (bool, error) {
	stat, err := r.readProc(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		if processGone(err) {
			return false, nil
		}
		return false, err
	}
	comm, parent, err := parseProcStatCommAndParent(string(stat))
	if err != nil {
		return false, err
	}
	parentStat, err := r.readProc(fmt.Sprintf("/proc/%d/stat", parent))
	if err != nil {
		if processGone(err) {
			return false, nil
		}
		return false, err
	}
	parentComm, _, err := parseProcStatCommAndParent(string(parentStat))
	if err != nil {
		return false, err
	}
	return comm == parentComm, nil
}

func (r *Runtime) runsAgent(pid int) (bool, error) {
	cmdline, err := r.readProc(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		if processGone(err) {
			return false, nil
		}
		return false, err
	}
	words := " " + strings.ReplaceAll(strings.Trim(string(cmdline), "\x00"), "\x00", " ") + " "
	for _, marker := range r.markers {
		if strings.Contains(words, marker) {
			return true, nil
		}
	}
	return false, nil
}

func parseProcStatCommAndParent(stat string) (string, int, error) {
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end < open {
		return "", 0, fmt.Errorf("malformed /proc/<pid>/stat line (no comm): %s", strings.TrimSpace(stat))
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 2 {
		return "", 0, fmt.Errorf("malformed /proc/<pid>/stat line (no parent pid): %s", strings.TrimSpace(stat))
	}
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		return "", 0, fmt.Errorf("malformed /proc/<pid>/stat line (no parent pid): %s", strings.TrimSpace(stat))
	}
	return stat[open+1 : end], parent, nil
}

func parseProcStatStartTicks(stat string) (uint64, error) {
	commEnd := strings.LastIndexByte(stat, ')')
	if commEnd < 0 {
		return 0, fmt.Errorf("malformed /proc/<pid>/stat line (no comm terminator): %s", strings.TrimSpace(stat))
	}
	fields := strings.Fields(stat[commEnd+1:])
	const starttime = 22 - 3
	if len(fields) <= starttime {
		return 0, fmt.Errorf("malformed /proc/<pid>/stat line (no starttime field): %s", strings.TrimSpace(stat))
	}
	ticks, err := strconv.ParseUint(fields[starttime], 10, 64)
	if err != nil {
		return 0, fmt.Errorf("malformed /proc/<pid>/stat line (no starttime field): %s", strings.TrimSpace(stat))
	}
	return ticks, nil
}

func (r *Runtime) Probe(ctx context.Context, loc runtime.Locator) (runtime.Observation, error) {
	if r.foreign(loc) {
		return r.displacedObservation(loc), nil
	}
	if r.isReplacement(loc) {
		if obs, ended := r.replacementObservation(loc); ended {
			return obs, nil
		}
		return runtime.Observation{Locator: loc, Kind: runtime.Uncertain, At: r.now(),
			Detail: "this daemon stopped the pane, whose worker shim ran as another Unix user than runtime.tmux.pane_user, and waits for its recorded process to end before the claim relaunches as the pane user"}, nil
	}
	pane, inc, err := r.paneOf(loc)
	if err != nil {
		return runtime.Observation{}, err
	}
	v, err := r.verifyPane(ctx, pane, inc)
	if err != nil {
		return runtime.Observation{}, fmt.Errorf("probe %s: %w", loc.Claim, err)
	}
	obs := runtime.Observation{Locator: loc, At: r.now()}
	switch v.reason {
	case reasonVerified:
		obs.Kind = runtime.Alive
		if r.paneUserUnconfirmed(loc) {
			obs.Kind = runtime.Uncertain
			obs.Detail = fmt.Sprintf("pane %s runs its recorded process, and this daemon has not read that its worker shim runs as runtime.tmux.pane_user %s: the next orphan reconciliation reads it again", pane, r.pane.Account().Name)
		}
		if inc.launcher && r.agentEnded(loc) {
			obs.Kind, obs.Detail = runtime.Gone, fmt.Sprintf("the agent of pane %s ended", pane)
			if err := r.stop(ctx, loc); err != nil {
				obs.Kind, obs.Detail = runtime.Uncertain, err.Error()
			}
		}
	case reasonPaneGone:
		obs.Kind = runtime.Gone
		obs.Detail = describeVerdict(pane, inc, v)
	case reasonListingFailed:
		obs.Kind = runtime.Uncertain
		obs.Detail = describeVerdict(pane, inc, v)
	default:
		obs.Kind = runtime.NotRecordedProcess
		obs.Detail = describeVerdict(pane, inc, v)
	}
	return obs, nil
}
