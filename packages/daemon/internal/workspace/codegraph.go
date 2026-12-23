package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

var codegraphTimeout = 30 * time.Minute

var codegraphStopGrace = 2 * time.Second

var codegraphStopSettle = codegraphStopGrace

const codegraphEmptyLockGrace = 5 * time.Second

const (
	warmLeaseHeartbeat = 10 * time.Second
	warmLeaseStale     = 60 * time.Second
)

const warmLeaseName = "legion-warm.lock"

var warming sync.Map

var indexed sync.Map

const repairMarkerPrefix = "legion-repaired-"

// WarmCodegraphIndexInBackground starts the warm-up of dir in its own goroutine and returns at
// once, so no launch ever waits on an index build; a second call for a directory whose warm-up is
// still running in this process does nothing, and one running in another process is what the
// lease settles (warmLeaseHeartbeat). The daemon's host provisioning for tmux panes with no pane
// user (internal/daemon's ownActs.WarmCodegraphIndex, after outbox.go's provision) calls it: the
// daemon outlives any build. The pod init container
// builds no index: it runs on the pod's registration path and its goroutines die with it. The
// daemon's tmux path warms a workspace right after provisioning it, so now is that launch, the
// instant the success line reports its build against. start starts each codegraph
// (WarmCodegraphIndex): the daemon's is procgroup.NoReaper. It is the caller's to name, not this
// package's, so the start that reaps nothing never flows into the warm-up's code in a program
// that is not the daemon's (internal/startwalk, whose walk of a shim or a launcher is not told one
// caller of a function from another). A host's warm-up runs without the issue pod's guard
// (warmCodegraphIndexOn's podGuard): no memory cap, CodeGraph's own parse pool, the build in the
// daemon's process group, and no record of its last build, since a host's memory is no issue pod's
// and its workspace never gets the new disk that would let a record go.
func WarmCodegraphIndexInBackground(start procgroup.Starter, dir string) {
	if _, busy := warming.LoadOrStore(dir, struct{}{}); busy {
		return
	}
	go func() {
		defer warming.Delete(dir)
		WarmCodegraphIndexNow(context.Background(), start, dir, "")
	}()
}

// WarmCodegraphIndexNow is a host's warm-up of dir run to its end in this process: the lease, the
// `status` and the `init` or `index` the goroutine of WarmCodegraphIndexInBackground runs, with
// no issue pod's guard (warmCodegraphIndexOn's podGuard), and it returns once the build has
// ended and the lease is released. ctx ending ends the build.
//
// Its caller outside this package is the one process that is nothing but that build: `legion
// worker-shim host warm-codegraph-run`, which a daemon under a pane user starts, through the
// pane user's helper, in a session of its own for each workspace it provisions. The daemon
// cannot build the index in its own process there — the workspace belongs to the pane user —
// and the helper that starts the build ends with the act, so the build runs here and the
// process exits when it ends. start starts each codegraph (WarmCodegraphIndex); that process
// reaps nothing it did not start itself, so its own is procgroup.NoReaper.
//
// repairer names the daemon that asked for this build where the build runs in a process of its
// own, "" where it runs in the daemon's: the one `codegraph index` repair a daemon allows of a
// workspace (indexed) is then that daemon's, read and recorded in a marker under the workspace's
// `.codegraph/` named for it (firstRepair), since the process's own indexed holds nothing. A
// daemon under a pane user names itself so (internal/daemon's paneUserActs.WarmCodegraphIndex);
// its own warm-up with no pane user passes "" and reads indexed alone.
func WarmCodegraphIndexNow(ctx context.Context, start procgroup.Starter, dir, repairer string) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, false, dir, time.Now(), repairer)
}

// WarmCodegraphIndex is the warm-up a caller waits on: it returns once the build it started has
// ended and the workspace's lease is released, and ctx ending ends the build (its codegraph child
// is SIGTERMed, then killed after codegraphStopGrace) rather than the other way round. A role's
// `legion worker-shim --warm-codegraph` runs it under the shim's own lifetime (internal/shim's
// Config.WarmCodegraph): once its Oh My Pi has exited the shim ends the warm-up and waits for it,
// so a stop mid-build — role-init's SIGTERM to every process of the role (its kill(-1) as the
// role's PID 1 in a gVisor pod, internal/launcher's signalGeneration, and in a microVM pod one
// SIGTERM through a pidfd to each descendant of its own, signalDescendants there), which ends Oh
// My Pi and the build, in its own process group, together — never leaves the lease behind for the
// role's relaunch to read as a live build. A launcher that is not PID 1 signals the shim's group
// alone, and the shim's end of
// the warm-up then reaches the build (runCodegraph). Since the build can end on that SIGTERM
// before the shim's own has ended ctx, a build a signal or a non-zero exit ended waits up to
// codegraphStopSettle for ctx before its end is read as the build's own (warmCodegraphIndexOn).
// The index such a stop leaves partial is repaired by the next warm-up, as is
// one another CodeGraph CLI version built (nextCodegraphStep: initialized, not current, no live
// CodeGraph lock, no record of a build that died → `index`). launched is the instant the caller's
// process started — a role shim's Run — which the one line a built index logs reports the build
// against, beside the build's own duration, so a pod's log says how long after the role's launch
// its index was ready. start starts each codegraph the warm-up runs (procgroup.Starter, never
// nil): a shim's is its own guard's (internal/shim's Config.WarmCodegraph), which holds the child
// out of the reaper of the shim's orphans. The issue pod's guard (podGuard) is on: the shim's
// warm-up is the issue pod's.
func WarmCodegraphIndex(ctx context.Context, start procgroup.Starter, dir string, launched time.Time) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, true, dir, launched, "")
}

func warmCodegraphIndexOn(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, dir string, launched time.Time, repairer string) {
	codegraphPath, err := exec.LookPath("codegraph")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up skipped for %s: %s\n", dir, err)
		return
	}
	codegraphDir := filepath.Join(dir, ".codegraph")
	dirExists, err := pathExists(codegraphDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up could not run for %s: %s\n", dir, err)
		return
	}
	if !dirExists {
		if err := os.Mkdir(codegraphDir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up could not run for %s: %s\n", dir, err)
			return
		}
	}
	release, held := acquireWarmLease(dir, filepath.Join(codegraphDir, warmLeaseName))
	if !held {
		return
	}
	defer release()
	status, err := runCodegraph(ctx, c, start, podGuard, codegraphPath, dir, "status", "--json")
	if ctx.Err() != nil {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s ended with its process before `codegraph status` finished\n", dir)
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up could not run for %s: %s\n", dir, err)
		return
	}
	current := status.exitCode == 0 && json.Valid([]byte(status.stdout))
	if current {
		initialized, indexCurrent := codegraphStatus(status.stdout)
		current = initialized && indexCurrent
	}
	lockLive := dirExists && !current && codegraphLockHeldByLiveProcess(dir)
	recordFile := filepath.Join(codegraphDir, warmBuildName)
	version := codegraphVersion(codegraphPath)
	var record warmBuild
	recorded, holding, priorExits := false, false, 0
	if podGuard {
		record, recorded, err = readWarmBuild(recordFile)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s reads its build record %s as none: %s\n", dir, recordFile, err)
		}
		if recorded {
			created, createdOK, err := Created(dir)
			if err != nil {
				fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not read when the workspace was created: %s\n", dir, err)
			}
			holding = record.holds(version, codegraphMemoryCap, created, createdOK)
			if record.exited() && record.sameRun(version, codegraphMemoryCap, created, createdOK) {
				priorExits = record.Exits
			}
		}
	}
	removeRecord := func() {
		if podGuard {
			removeWarmBuild(dir, recordFile)
		}
	}
	step := nextCodegraphStep(dirExists, lockLive, holding, status.exitCode, status.stdout)
	if step == codegraphStepNone {
		switch {
		case current && recorded:
			removeRecord()
		case holding:
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s skipped: its last build, %s, %s\n", dir, record.describe(), warmBuildReason(record))
		case lockLive:
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s skipped: a build in progress holds the index lock\n", dir)
		}
		return
	}
	subcommand := "init"
	if step == codegraphStepIndex {
		if !firstRepair(dir, repairer) {
			return
		}
		subcommand = "index"
	}
	buildStarted := time.Now()
	running := warmBuild{Subcommand: subcommand, Started: buildStarted, Outcome: warmOutcomeRunning, CodeGraph: version, Cap: codegraphMemoryCap, Exits: priorExits}
	if podGuard {
		if err := writeWarmBuild(recordFile, running); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not record its build: %s\n", dir, err)
			return
		}
	}
	result, err := runCodegraph(ctx, c, start, podGuard, codegraphPath, dir, subcommand)
	built := time.Since(buildStarted)
	if podGuard && err == nil && ctx.Err() == nil && result.cappedAt == 0 && !result.timedOut && (result.signal != "" || result.exitCode != 0) {
		_ = c.Sleep(ctx, codegraphStopSettle)
	}
	if ctx.Err() != nil {
		removeRecord()
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s ended with its process before `codegraph %s` finished; the next launch's warm-up repairs the index\n", dir, subcommand)
		return
	}
	ended := func(outcome string, peak uint64, exits int) {
		if !podGuard {
			return
		}
		done := running
		done.Outcome, done.Peak, done.Exits = outcome, peak, exits
		if err := writeWarmBuild(recordFile, done); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not record how its build ended: %s\n", dir, err)
		}
	}
	if err != nil {
		removeRecord()
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up could not run for %s: %s\n", dir, err)
		return
	}
	switch {
	case result.cappedAt > 0:
		ended(warmOutcomeMemoryCap, result.cappedAt, 0)
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s for %s ended at its memory cap: its process group read %d MiB, over the cap of %d MiB, after %s: %s\n",
			subcommand, dir, result.cappedAt>>20, codegraphMemoryCap>>20, built.Round(time.Millisecond), strings.TrimSpace(result.stderr))
		return
	case result.timedOut:
		ended(warmOutcomeTimedOut, 0, 0)
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s for %s timed out after %s: %s\n", subcommand, dir, codegraphTimeout, strings.TrimSpace(result.stderr))
		return
	case result.signal != "":
		ended(warmOutcomeKilled, 0, 0)
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s for %s was ended by %s: %s\n", subcommand, dir, result.signal, strings.TrimSpace(result.stderr))
		return
	case result.exitCode != 0:
		if !podGuard {
			fmt.Fprintf(os.Stderr, "[legion] codegraph %s failed for %s (exit %d): %s\n", subcommand, dir, result.exitCode, strings.TrimSpace(result.stderr))
			return
		}
		exits := running.Exits + 1
		ended(exitOutcome(result.exitCode), 0, exits)
		next := "later warm-ups on this disk build nothing"
		if exits < warmExitsHeld {
			next = "the next warm-up builds once more"
		}
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s failed for %s (exit %d; %s): %s\n", subcommand, dir, result.exitCode, next, strings.TrimSpace(result.stderr))
		return
	}
	removeRecord()
	fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s built the index: codegraph %s took %s, done %s after launch\n", dir, subcommand, built.Round(time.Millisecond), time.Since(launched).Round(time.Millisecond))
}

func firstRepair(dir, repairer string) bool {
	if _, already := indexed.LoadOrStore(dir, struct{}{}); already {
		return false
	}
	if repairer == "" {
		return true
	}
	if strings.ContainsFunc(repairer, func(r rune) bool { return !('A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9') }) {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s makes no repair: the daemon that asked for it is named %q, which is no word of letters and digits\n", dir, repairer)
		return false
	}
	marker := filepath.Join(dir, ".codegraph", repairMarkerPrefix+repairer)
	made, err := rolefile.OpenRegular(unix.AT_FDCWD, marker, marker, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o600)
	switch {
	case errors.Is(err, os.ErrExist):
		return false
	case err != nil:
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s makes no repair: it could not mark the repair as made: %s\n", dir, err)
		return false
	}
	_ = made.Close()
	return true
}

func warmBuildReason(rec warmBuild) string {
	switch {
	case rec.Outcome == warmOutcomeRunning:
		return "which died unseen (a pod end, an out-of-memory kill, a shim killed at its stop grace); it runs again on a new workspace, or under another CodeGraph or cap"
	case rec.exited():
		return fmt.Sprintf("the last of %d non-zero exits in a row, and it would end the same way again; it runs again on a new workspace, or under another CodeGraph or cap", rec.Exits)
	}
	return "and it would end the same way again; it runs again on a new workspace, or under another CodeGraph or cap"
}

var warmLeaseStep func(step string)

func leaseStep(step string) {
	if warmLeaseStep != nil {
		warmLeaseStep(step)
	}
}

func acquireWarmLease(dir, path string) (release func(), held bool) {
	skipped := func(what string) (func(), bool) {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s skipped: another process %s %s\n", dir, what, path)
		return nil, false
	}
	failed := func(err error) (func(), bool) {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up could not run for %s: %s\n", dir, err)
		return nil, false
	}
	for range 2 {
		lease, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			token := rand.Text()
			_, err := lease.WriteString(token)
			_ = lease.Close()
			if err != nil {
				_ = os.Remove(path)
				return failed(err)
			}
			return holdWarmLease(path, token, warmLeaseHeartbeat), true
		}
		if !errors.Is(err, os.ErrExist) {
			return failed(err)
		}
		info, err := os.Stat(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return failed(err)
		}
		if time.Since(info.ModTime()) < warmLeaseStale {
			return skipped("holds")
		}
		leaseStep("judged stale")
		switch took, err := takeOverWarmLease(path); {
		case err != nil:
			return failed(err)
		case !took:
			return skipped("is taking over")
		}
	}
	return skipped("holds")
}

func takeOverWarmLease(path string) (bool, error) {
	marker := path + ".takeover"
	for range 2 {
		held, err := os.OpenFile(marker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = held.Close()
			leaseStep("marker held")
			current, err := os.Stat(path)
			if err == nil && time.Since(current.ModTime()) >= warmLeaseStale {
				_ = os.Remove(path)
			}
			_ = os.Remove(marker)
			return true, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return false, err
		}
		info, err := os.Stat(marker)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return false, err
		}
		if time.Since(info.ModTime()) < warmLeaseStale {
			return false, nil
		}
		_ = os.Remove(marker)
	}
	return false, nil
}

func holdWarmLease(path, token string, heartbeat time.Duration) (release func()) {
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(heartbeat)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if !refreshWarmLease(path, token) {
					return
				}
			}
		}
	}()
	return func() {
		close(stop)
		<-stopped
		if warmLeaseHasToken(path, token) {
			_ = os.Remove(path)
		}
	}
}

func refreshWarmLease(path, token string) bool {
	current, err := os.ReadFile(path)
	if err != nil {
		return true
	}
	if string(current) != token {
		return false
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now)
	return true
}

func warmLeaseHasToken(path, token string) bool {
	current, err := os.ReadFile(path)
	return err == nil && string(current) == token
}

type codegraphStep int

const (
	codegraphStepNone codegraphStep = iota
	codegraphStepInit
	codegraphStepIndex
)

func nextCodegraphStep(dirExists, lockLive, held bool, statusExitCode int, statusStdout string) codegraphStep {
	if statusExitCode == 0 && json.Valid([]byte(statusStdout)) {
		initialized, current := codegraphStatus(statusStdout)
		switch {
		case held:
			return codegraphStepNone
		case !initialized:
			return codegraphStepInit
		case current:
			return codegraphStepNone
		case lockLive:
			return codegraphStepNone
		default:
			return codegraphStepIndex
		}
	}
	if held {
		return codegraphStepNone
	}
	if !dirExists {
		return codegraphStepInit
	}
	if lockLive {
		return codegraphStepNone
	}
	return codegraphStepIndex
}

func codegraphStatus(stdout string) (initialized, current bool) {
	var parsed struct {
		Initialized bool   `json:"initialized"`
		Version     string `json:"version"`
		Index       struct {
			State            string `json:"state"`
			BuiltWithVersion string `json:"builtWithVersion"`
		} `json:"index"`
	}
	if err := json.Unmarshal([]byte(stdout), &parsed); err != nil {
		return false, false
	}
	return parsed.Initialized, parsed.Index.State == "complete" && (parsed.Index.BuiltWithVersion == "" || parsed.Index.BuiltWithVersion == parsed.Version)
}

func codegraphLockHeldByLiveProcess(dir string) bool {
	lock, err := os.Open(filepath.Join(dir, ".codegraph", "codegraph.lock"))
	if err != nil {
		return false
	}
	defer lock.Close()
	content, err := io.ReadAll(lock)
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		info, err := lock.Stat()
		if err != nil {
			return false
		}
		return time.Since(info.ModTime()).Abs() < codegraphEmptyLockGrace
	}
	pid, err := strconv.Atoi(text)
	if err != nil || pid <= 0 {
		return false
	}
	if !fault.ProcProbeExists(syscall.Kill(pid, 0)) {
		return false
	}
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return true
	}
	return strings.Contains(string(cmdline), "codegraph")
}

type codegraphResult struct {
	stdout   string
	stderr   string
	exitCode int
	signal   string
	timedOut bool
	cappedAt uint64
}

func codegraphEnvironment(podGuard bool) []string {
	env := []string{"DO_NOT_TRACK=1", "CODEGRAPH_NO_WAL_DEFER=1"}
	if podGuard {
		env = append(env, "CODEGRAPH_PARSE_WORKERS="+codegraphParseWorkers)
	}
	if path, ok := os.LookupEnv("PATH"); ok {
		env = append(env, "PATH="+path)
	}
	if home, ok := os.LookupEnv("HOME"); ok {
		env = append(env, "HOME="+home)
	}
	if tmpdir, ok := os.LookupEnv("TMPDIR"); ok {
		env = append(env, "TMPDIR="+tmpdir)
	}
	return env
}

func runCodegraph(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, codegraphPath, dir string, args ...string) (codegraphResult, error) {
	bounded, cancel := c.WithTimeout(ctx, codegraphTimeout)
	defer cancel()
	cmd := exec.CommandContext(bounded, codegraphPath, args...)
	cmd.Dir = dir
	cmd.Env = codegraphEnvironment(podGuard)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	if podGuard {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return stopCodegraphGroup(cmd.Process.Pid) }
	}
	cmd.WaitDelay = codegraphStopGrace
	killed := procgroup.KilledByContext(cmd)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	var poll clock.Timer
	if podGuard {
		poll = c.NewTimer(codegraphMemoryPoll)
	}
	done, err := start(cmd)
	if err != nil {
		if poll != nil {
			poll.Stop()
		}
		return codegraphResult{stdout: stdout.String(), stderr: stderr.String()}, err
	}
	capped := func() uint64 { return 0 }
	if podGuard {
		capped = watchCodegraphMemory(poll, cmd.Process.Pid)
	}
	err = cmd.Wait()
	peak := capped()
	done()
	result := codegraphResult{stdout: stdout.String(), stderr: stderr.String()}
	switch end := procgroup.Ended(err); {
	case err == nil:
	case end.Exited != nil:
		result.exitCode = end.Exited.ExitCode()
	case end.Signal != "":
		result.exitCode, result.signal = -1, end.Signal
		result.timedOut = peak == 0 && killed() && ctx.Err() == nil
		result.cappedAt = peak
	default:
		return result, err
	}
	return result, nil
}

func stopCodegraphGroup(pid int) error {
	err := syscall.Kill(-pid, syscall.SIGTERM)
	if f := fault.ProcKillError(err); f != nil && f.Class == fault.Gone {
		return os.ErrProcessDone
	}
	return err
}

func watchCodegraphMemory(poll clock.Timer, pid int) (stopped func() uint64) {
	stop := make(chan struct{})
	peak := make(chan uint64, 1)
	go func() {
		reader := memoryguard.NewGroupReader("/proc")
		defer reader.Close()
		defer poll.Stop()
		for {
			select {
			case <-stop:
				peak <- 0
				return
			case <-poll.C():
			}
			size, _, err := reader.Read(pid)
			if err != nil || size <= codegraphMemoryCap {
				poll.Reset(codegraphMemoryPoll)
				continue
			}
			_ = syscall.Kill(-pid, syscall.SIGKILL)
			peak <- size
			<-stop
			return
		}
	}()
	return func() uint64 {
		close(stop)
		return <-peak
	}
}
