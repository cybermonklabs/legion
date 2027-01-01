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

	"github.com/cybermonklabs/legion/packages/daemon/internal/fault"
	"github.com/cybermonklabs/legion/packages/daemon/internal/memoryguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

var codegraphTimeout = 30 * time.Minute

// codegraphLockWait is how long a build of the warm-up in a pod waits for the pod's full-build lock. The build passes
// it to the worker image's codegraph as CODEGRAPH_BUILD_WAIT, and the build's codegraphTimeout runs from the moment
// that codegraph holds the lock, so a build that waited for another build gets all of it.
const codegraphLockWait = 15 * time.Minute

var codegraphStopGrace = 2 * time.Second

var codegraphStopSettle = codegraphStopGrace

const codegraphEmptyLockGrace = 5 * time.Second

const codegraphLockLimit = 4096

const warmLeaseHeartbeat = 10 * time.Second

var warmLeaseStale = 60 * time.Second

const warmLeaseName = "legion-warm.lock"

const warmLeaseLook = time.Second

var warming sync.Map

var indexed sync.Map

const repairMarkerPrefix = "legion-repaired-"

func WarmCodegraphIndexInBackground(start procgroup.Starter, dir string) {
	if _, busy := warming.LoadOrStore(dir, struct{}{}); busy {
		return
	}
	go func() {
		defer warming.Delete(dir)
		WarmCodegraphIndexNow(context.Background(), start, dir, "")
	}()
}

func WarmCodegraphIndexNow(ctx context.Context, start procgroup.Starter, dir, repairer string) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, false, dir, time.Now(), repairer, "")
}

func WarmCodegraphIndex(ctx context.Context, start procgroup.Starter, dir string, launched time.Time) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, true, dir, launched, "", "")
}

// WarmCodegraphIndexUnder is WarmCodegraphIndex for an agent that the pod's launcher runs. The launcher ends the
// build with the agent, by SIGKILL, so its record names run, the run of the agent: a build that a stop ended is no failed one.
// ForgetStoppedCodegraphBuild takes such a build back.
func WarmCodegraphIndexUnder(ctx context.Context, start procgroup.Starter, dir, run string) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, true, dir, time.Now(), "", run)
}

func warmCodegraphIndexOn(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, dir string, launched time.Time, repairer, run string) {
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
	lease := filepath.Join(codegraphDir, warmLeaseName)
	if podGuard {
		waitOutDeadLease(ctx, c, lease)
	}
	release, held := acquireWarmLease(dir, lease, run)
	if !held {
		return
	}
	defer release()
	if podGuard {
		// CodeGraph takes a lock for its own while the process that the lock names runs. A process that started after
		// the lock was written only has its number, as in each new role, so the warm-up removes such locks first.
		if err := removeCodegraphLocks(dir, func(written time.Time, pid int) bool { return !codegraphLockHolds(written, pid) }); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not remove the locks that nobody holds: %s\n", dir, err)
		}
	}
	status, err := runCodegraph(ctx, c, start, podGuard, codegraphPath, dir, nil, "status", "--json")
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
			holding = record.holds(version, codegraphMemoryCap, created, createdOK, run)
			if (record.exited() || record.died()) && record.sameRun(version, codegraphMemoryCap, created, createdOK) {
				priorExits = record.failures(run)
			}
		}
	}
	lockLive := dirExists && !current && codegraphLockHeldByLiveProcess(dir)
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
	running := warmBuild{Subcommand: subcommand, Started: buildStarted, Outcome: warmOutcomeRunning, CodeGraph: version, Cap: codegraphMemoryCap, Exits: priorExits, Run: run}
	if podGuard {
		if err := writeWarmBuild(recordFile, running); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not record its build: %s\n", dir, err)
			return
		}
	}
	result, err := runCodegraph(ctx, c, start, podGuard, codegraphPath, dir, func(pid int) {
		if !podGuard {
			return
		}
		running.PID = pid
		if err := writeWarmBuild(recordFile, running); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not record the process of its build: %s\n", dir, err)
		}
	}, subcommand)
	built := time.Since(buildStarted)
	refused := false
	if podGuard {
		// A lock that another CodeGraph holds refuses the build, which then counts as no failure. A lock that
		// nobody holds any more refuses nothing: such a build counts, or a failure would run at every start.
		own := running.withChild(dir)
		lockErr := removeCodegraphLocks(dir, func(written time.Time, pid int) bool {
			if own.wrote(written, pid) {
				return true
			}
			refused = refused || codegraphLockHolds(written, pid)
			return false
		})
		if lockErr = errors.Join(lockErr, removeWarmChild(dir)); lockErr != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not remove the locks of its build: %s\n", dir, lockErr)
		}
	}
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
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s for %s timed out after %s: %s\n", subcommand, dir, result.bound, strings.TrimSpace(result.stderr))
		return
	case result.signal != "":
		ended(warmOutcomeKilled, 0, 0)
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s for %s was ended by %s: %s\n", subcommand, dir, result.signal, strings.TrimSpace(result.stderr))
		return
	case lockRefused(result, subcommand, dir):
		// The image's codegraph built nothing: another build held the pod's build lock. That is no exit of a build, so
		// the record and the repair stay as they were before this warm-up.
		if podGuard {
			if recorded {
				if err := writeWarmBuild(recordFile, record); err != nil {
					fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not restore its build record: %s\n", dir, err)
				}
			} else {
				removeRecord()
			}
		}
		if subcommand == "index" {
			forgetRepair(dir, repairer)
		}
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s built nothing: the image's codegraph did not start `codegraph %s` (exit %d; the next warm-up builds once more): %s\n",
			dir, subcommand, result.exitCode, strings.TrimSpace(result.stderr))
		return
	case result.exitCode != 0:
		if !podGuard {
			fmt.Fprintf(os.Stderr, "[legion] codegraph %s failed for %s (exit %d): %s\n", subcommand, dir, result.exitCode, result.lastWords())
			return
		}
		exits := running.Exits
		if !refused {
			exits++
		}
		ended(exitOutcome(result.exitCode), 0, exits)
		next := "later warm-ups on this disk build nothing"
		if exits < warmExitsHeld {
			next = "the next warm-up builds once more"
		}
		fmt.Fprintf(os.Stderr, "[legion] codegraph %s failed for %s (exit %d; %s): %s\n", subcommand, dir, result.exitCode, next, result.lastWords())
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

// podBuildLockRefused is the exit (EX_TEMPFAIL) of the worker image's codegraph when it starts no build of init or
// index: another build held the pod's build lock for all its wait, or it could not take that lock
// (packages/daemon/docker/codegraph/codegraph-build-lock.py).
const podBuildLockRefused = 75

// lockRefused reports whether the image's codegraph refused subcommand in dir before the CLI ran: it exits 75 and says
// "codegraph: did not <subcommand> <checkout>: <reason>" on a line of its own, where the checkout is dir as the image's
// codegraph reads its working directory, without symbolic links.
func lockRefused(result codegraphResult, subcommand, dir string) bool {
	if result.exitCode != podBuildLockRefused {
		return false
	}
	checkouts := []string{filepath.Clean(dir)}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != checkouts[0] {
		checkouts = append(checkouts, real)
	}
	for line := range strings.Lines(result.stderr) {
		for _, checkout := range checkouts {
			if strings.HasPrefix(line, "codegraph: did not "+subcommand+" "+checkout+": ") {
				return true
			}
		}
	}
	return false
}

// forgetRepair undoes firstRepair for a repair that made no build, so that a later warm-up makes it.
func forgetRepair(dir, repairer string) {
	indexed.Delete(dir)
	if repairer == "" || strings.ContainsFunc(repairer, func(r rune) bool { return !('A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || '0' <= r && r <= '9') }) {
		return
	}
	if err := os.Remove(filepath.Join(dir, ".codegraph", repairMarkerPrefix+repairer)); err != nil && !errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not unmark its repair, so the daemon %s asks for no other: %s\n", dir, repairer, err)
	}
}

func warmBuildReason(rec warmBuild) string {
	switch {
	case rec.Outcome == warmOutcomeRunning:
		return fmt.Sprintf("which died unseen (a pod end, an out-of-memory kill, a shim killed at its stop grace), the last of %d builds in a row that failed; it runs again on a new workspace, or under another CodeGraph or cap", rec.Exits+1)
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

func waitOutDeadLease(ctx context.Context, c clock.Clock, path string) {
	first, err := os.Stat(path)
	for err == nil && time.Since(first.ModTime()) < warmLeaseStale && c.Sleep(ctx, warmLeaseLook) == nil {
		var now os.FileInfo
		if now, err = os.Stat(path); err == nil && !now.ModTime().Equal(first.ModTime()) {
			return
		}
	}
}

func codegraphLock(dir string) string { return filepath.Join(dir, ".codegraph", "codegraph.lock") }

var codegraphLocks = [...]string{"codegraph.lock", "rebuild.pid", "writer.pid"}

func removeCodegraphLocks(dir string, left func(written time.Time, pid int) bool) (err error) {
	for _, name := range codegraphLocks {
		path := filepath.Join(dir, ".codegraph", name)
		written, pid, readErr := readCodegraphLock(path)
		switch {
		case errors.Is(readErr, os.ErrNotExist):
		case readErr != nil:
			err = errors.Join(err, readErr)
		case left(written, pid):
			if removeErr := rolefile.Remove(path); !errors.Is(removeErr, os.ErrNotExist) {
				err = errors.Join(err, removeErr)
			}
		}
	}
	return err
}

func readCodegraphLock(path string) (written time.Time, pid int, err error) {
	lock, err := rolefile.OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return time.Time{}, 0, err
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil {
		return time.Time{}, 0, err
	}
	body, err := rolefile.ReadBounded(lock, path, codegraphLockLimit)
	if err != nil {
		return time.Time{}, 0, err
	}
	numbers := strings.FieldsFunc(string(body), func(r rune) bool { return r < '0' || r > '9' })
	if len(numbers) > 0 {
		pid, _ = strconv.Atoi(numbers[0])
	}
	return info.ModTime(), pid, nil
}

func acquireWarmLease(dir, path, run string) (release func(), held bool) {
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
			if run != "" {
				token = run + " " + token
			}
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
	lock, err := os.Open(codegraphLock(dir))
	if err != nil {
		return false
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil {
		return false
	}
	content, err := io.ReadAll(lock)
	if err != nil {
		return false
	}
	text := strings.TrimSpace(string(content))
	if text == "" {
		return codegraphLockHolds(info.ModTime(), 0)
	}
	pid, err := strconv.Atoi(text)
	if err != nil || pid <= 0 {
		return false
	}
	return codegraphLockHolds(info.ModTime(), pid)
}

// codegraphHolderSlack is how much later than the write of a lock the process that the lock names may seem to have
// started and still count as its writer: /proc gives the start in clock ticks, and the time of a file lags the clock.
// The start is a time since the boot and the write is a time of day, so a larger step of the wall clock deceives the
// comparison: after a step forward, the lock of a CodeGraph that runs can seem to be older than its holder.
const codegraphHolderSlack = time.Second

// codegraphLockHolds says whether a lock that another process wrote can still be held. A lock that names a process
// holds while that process runs and started before the lock was written. A process that started later only has the
// number again, as the first processes of each new role do. A lock that names no process holds while it is younger
// than codegraphEmptyLockGrace, as the lock of a CodeGraph that starts. The number is read in the PID namespace of
// the caller, so nothing here tells whether a CodeGraph of another role of a gVisor pod still runs.
func codegraphLockHolds(written time.Time, pid int) bool {
	if pid <= 0 {
		return time.Since(written).Abs() < codegraphEmptyLockGrace
	}
	if !fault.ProcProbeExists(syscall.Kill(pid, 0)) {
		return false
	}
	age, known := processAge(pid)
	return !known || age+codegraphHolderSlack >= time.Since(written)
}

type codegraphResult struct {
	stdout   string
	stderr   string
	exitCode int
	signal   string
	timedOut bool
	// bound is the bound that ended a build that timed out: codegraphTimeout from the moment that the worker image's
	// codegraph held the pod's build lock, or codegraphLockWait and codegraphTimeout from the start.
	bound    time.Duration
	cappedAt uint64
}

func (r codegraphResult) lastWords() string {
	if said := strings.TrimSpace(r.stderr); said != "" {
		return said
	}
	said := strings.TrimSpace(r.stdout)
	return said[strings.LastIndexByte(said, '\n')+1:]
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
	if lock := codegraphBuildLock(); lock != "" {
		env = append(env, "CODEGRAPH_BUILD_LOCK="+lock)
	}
	return env
}

// codegraphBuildLock is the full-build lock that @bopstack/pi-codegraph takes in this process's environment, and the
// image's codegraph too (packages/daemon/docker/codegraph/codegraph-build-lock.py): CODEGRAPH_BUILD_LOCK, else
// codegraph/build.lock under XDG_STATE_HOME, else under .local/state in HOME; "" when none of them is set. The build
// gets the path itself rather than XDG_STATE_HOME, so that the warm-up takes the lock of the agents beside it: an issue
// pod names one lock for all its roles in CODEGRAPH_BUILD_LOCK, since each role has an XDG_STATE_HOME of its own.
func codegraphBuildLock() string {
	if lock := os.Getenv("CODEGRAPH_BUILD_LOCK"); lock != "" {
		return lock
	}
	if state := os.Getenv("XDG_STATE_HOME"); state != "" {
		return filepath.Join(state, "codegraph", "build.lock")
	}
	if home := os.Getenv("HOME"); home != "" {
		return filepath.Join(home, ".local", "state", "codegraph", "build.lock")
	}
	return ""
}

// runCodegraph runs codegraphPath with args in dir. started gets the PID of the process once it runs; the warm-up's
// build passes it, and a call that builds nothing passes nil. In a pod such a build waits first for the pod's build
// lock, for up to codegraphLockWait, and its codegraphTimeout runs from the moment that the worker image's codegraph
// holds the lock, which it tells by writing the PID of CodeGraph's CLI to warmChildName. A file written before the
// build began tells nothing, and a build that writes no such file gets both in one bound from its start.
func runCodegraph(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, codegraphPath, dir string, started func(pid int), args ...string) (codegraphResult, error) {
	bound, child := codegraphTimeout, ""
	if podGuard && started != nil {
		child = filepath.Join(dir, ".codegraph", warmChildName)
		bound += codegraphLockWait
	}
	bounded, cancel := c.WithTimeout(ctx, bound)
	defer cancel()
	building, stopBuilding := context.WithCancel(bounded)
	defer stopBuilding()
	cmd := exec.CommandContext(building, codegraphPath, args...)
	cmd.Dir = dir
	cmd.Env = codegraphEnvironment(podGuard)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	if podGuard {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error { return stopCodegraphGroup(cmd.Process.Pid) }
		if child != "" {
			// The worker image's codegraph writes there the PID of CodeGraph's CLI once it holds the pod's build lock,
			// within CODEGRAPH_BUILD_WAIT. The CLI's locks then count as the build's.
			cmd.Env = append(cmd.Env, "CODEGRAPH_BUILD_CHILD_FILE="+child, "CODEGRAPH_BUILD_WAIT="+strconv.Itoa(int(codegraphLockWait/time.Second)))
		}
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
	began := time.Now()
	done, err := start(cmd)
	if err != nil {
		if poll != nil {
			poll.Stop()
		}
		return codegraphResult{stdout: stdout.String(), stderr: stderr.String()}, err
	}
	// locked is the build's codegraphTimeout, armed once the image's codegraph holds the lock. Only the memory watch
	// sets it, and capped returns after the watch's last poll.
	var locked clock.Timer
	capped := func() uint64 { return 0 }
	if podGuard {
		var held func()
		if child != "" {
			held = func() {
				if locked != nil {
					return
				}
				// As withChild reads it: a file from before the build is another build's.
				if info, err := os.Lstat(child); err == nil && !began.After(info.ModTime().Add(codegraphHolderSlack)) {
					locked = c.AfterFunc(codegraphTimeout, stopBuilding)
				}
			}
		}
		capped = watchCodegraphMemory(poll, cmd.Process.Pid, held)
	}
	if started != nil {
		started(cmd.Process.Pid)
	}
	err = cmd.Wait()
	peak := capped()
	if locked != nil {
		locked.Stop()
	}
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
		result.bound = bound
		if locked != nil {
			result.bound = codegraphTimeout
		}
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

// watchCodegraphMemory reads the memory of pid's process group at each poll, and ends the group when it passes
// codegraphMemoryCap. each, when not nil, runs first at each poll.
func watchCodegraphMemory(poll clock.Timer, pid int, each func()) (stopped func() uint64) {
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
			if each != nil {
				each()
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
