package workspace

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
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

	"github.com/sjawhar/envoy/clock"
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
	warmCodegraphIndexOn(ctx, clock.Real(), start, false, dir, time.Now(), repairer)
}

func WarmCodegraphIndex(ctx context.Context, start procgroup.Starter, dir string, launched time.Time) {
	warmCodegraphIndexOn(ctx, clock.Real(), start, true, dir, launched, "")
}

func WarmCodegraphIndexForRole(ctx context.Context, start procgroup.Starter, dir string, launched time.Time) {
	warmCodegraphIndexForRole(ctx, clock.Real(), start, dir, launched, false)
}

// WarmCodegraphIndexForMicroVMRole starts the owner in the role's native checkout view.
func WarmCodegraphIndexForMicroVMRole(ctx context.Context, start procgroup.Starter, dir string, launched time.Time) {
	warmCodegraphIndexForRole(ctx, clock.Real(), start, dir, launched, true)
}

func warmCodegraphIndexForRole(ctx context.Context, c clock.Clock, start procgroup.Starter, dir string, launched time.Time, native bool) {
	baseTool, store, err := codegraphBases()
	if err != nil {
		warmCodegraphIndexOn(ctx, c, start, true, dir, launched, "")
		return
	}
	var supervised sync.WaitGroup
	supervised.Go(func() {
		collectCodegraphBasesOn(ctx, c, start, baseTool, store, dir)
	})
	supervised.Go(func() {
		runCodegraphRetirementOwnerOn(ctx, c, start, baseTool, store, dir, native, unix.Fstatfs)
	})
	warmCodegraphIndexWithRetirementOwner(ctx, c, start, true, dir, launched, "", true)
	supervised.Wait()
}

const codegraphOwnerRetryInterval = time.Second

func runCodegraphRetirementOwnerOn(ctx context.Context, c clock.Clock, start procgroup.Starter, tool, store, dir string, native bool, statfs func(int, *unix.Statfs_t) error) {
	view := filepath.Base(codegraphCollectionLock(store, dir))
	args := codegraphRetirementOwnerArgs(store, view, "")
	var root *os.File
	checkoutID := sha256.Sum256([]byte(dir))
	for native && ctx.Err() == nil {
		var err error
		root, err = openCodegraphRetirementCheckout(dir, statfs)
		if err == nil {
			break
		}
		fmt.Fprintf(os.Stderr, "[legion] CodeGraph cannot bind native retirement for checkout %x: %v\n", checkoutID, err)
		if c.Sleep(ctx, codegraphOwnerRetryInterval) != nil {
			return
		}
	}
	if root != nil {
		defer root.Close()
		args = codegraphRetirementOwnerArgs(store, view, dir)
	}
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, tool, args...)
		if root != nil {
			cmd.ExtraFiles = []*os.File{root}
		}
		cmd.Dir = dir
		cmd.Env = codegraphEnvironment(true)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		procgroup.Configure(cmd)
		if err := procgroup.Run(cmd, start); err != nil && ctx.Err() == nil {
			fmt.Fprintf(os.Stderr, "[legion] CodeGraph retirement owner for checkout %x: %v\n", checkoutID, err)
		}
		if c.Sleep(ctx, codegraphOwnerRetryInterval) != nil {
			return
		}
	}
}

func openCodegraphRetirementCheckout(dir string, statfs func(int, *unix.Statfs_t) error) (*os.File, error) {
	if !filepath.IsAbs(dir) || filepath.Clean(dir) != dir {
		return nil, errors.New("checkout path is not a clean absolute path")
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, dir, &unix.OpenHow{
		Flags:   unix.O_RDONLY | unix.O_DIRECTORY | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS | unix.RESOLVE_NO_MAGICLINKS,
	})
	if err != nil {
		return nil, err
	}
	var filesystem unix.Statfs_t
	if err := statfs(fd, &filesystem); err != nil {
		unix.Close(fd)
		return nil, err
	}
	if filesystem.Type == unix.V9FS_MAGIC {
		unix.Close(fd)
		return nil, nil
	}
	return os.NewFile(uintptr(fd), dir), nil
}

const codegraphCollectionInterval = 30 * time.Minute

const (
	CodegraphSharedConfigVariable = "CODEGRAPH_SHARED_CONFIG"
	CodegraphBasesBucketsVariable = "CODEGRAPH_BASES_BUCKETS"
	NativeCodegraphRetirementFlag = "native-codegraph-retirement"
)

func collectCodegraphBasesOn(ctx context.Context, c clock.Clock, start procgroup.Starter, baseTool, store, checkout string) {
	lockPath := codegraphCollectionLock(store, checkout)
	for ctx.Err() == nil {
		next, err := collectCodegraphBasesOnce(ctx, c, start, baseTool, store, lockPath)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[legion] CodeGraph collection at %s: %v\n", store, err)
		}
		if !next.After(c.Now()) {
			continue
		}
		timer := c.NewTimerAt(next)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C():
		}
	}
}

func codegraphCollectionLock(store, checkout string) string {
	key := sha256.Sum256(fmt.Appendf(nil, "%s\x00%s\x00%s", os.Getenv("LEGION_ISSUE"), os.Getenv("LEGION_ROLE"), checkout))
	return filepath.Join(store, fmt.Sprintf("legion-collection-%x.lock", key))
}

func collectCodegraphBasesOnce(ctx context.Context, c clock.Clock, start procgroup.Starter, baseTool, store, lockPath string) (time.Time, error) {
	retry := c.Now().Add(time.Minute)
	lock, err := rolefile.OpenRegular(unix.AT_FDCWD, lockPath, lockPath, unix.O_RDWR|unix.O_CREAT, 0600)
	if err != nil {
		return retry, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return retry, nil
		}
		return retry, err
	}
	started := c.Now()
	var stamp [8]byte
	_, err = lock.ReadAt(stamp[:], 0)
	switch {
	case err == nil:
		last := time.Unix(0, int64(binary.LittleEndian.Uint64(stamp[:])))
		if age := started.Sub(last); age >= 0 && age < codegraphCollectionInterval {
			return last.Add(codegraphCollectionInterval), nil
		}
	case !errors.Is(err, io.EOF):
		return retry, err
	}
	mark, stopMarks := c.WithTimeout(ctx, 12*time.Second)
	runCodegraphBases(mark, c, start, true, baseTool, store, codegraphMarksArgs(store)...)
	stopMarks()
	pass, cancel := c.WithDeadline(ctx, started.Add(codegraphCollectionInterval))
	ok := pass.Err() == nil && runCodegraphBases(pass, c, start, true, baseTool, store, codegraphGCArgs(store, true)...)
	cancel()
	if ok {
		binary.LittleEndian.PutUint64(stamp[:], uint64(started.UnixNano()))
		if _, err := lock.WriteAt(stamp[:], 0); err != nil {
			return retry, err
		}
		if err := lock.Sync(); err != nil {
			return retry, err
		}
	}
	return started.Add(codegraphCollectionInterval), nil
}

func codegraphBases() (tool, store string, err error) {
	config := os.Getenv(CodegraphSharedConfigVariable)
	var missing []string
	if config == "" {
		missing = append(missing, CodegraphSharedConfigVariable)
	}
	if os.Getenv(CodegraphBasesBucketsVariable) == "" {
		missing = append(missing, CodegraphBasesBucketsVariable)
	}
	if len(missing) > 0 {
		return "", "", fmt.Errorf("missing %s", strings.Join(missing, " and "))
	}
	if !filepath.IsAbs(config) || filepath.Base(config) != "shared.json" {
		return "", "", fmt.Errorf("CODEGRAPH_SHARED_CONFIG must name an absolute shared.json path, got %q", config)
	}
	tool, err = exec.LookPath("codegraph-bases")
	return tool, filepath.Dir(config), err
}

func codegraphRetirementOwnerArgs(store, view, nativeCheckout string) []string {
	args := []string{"retirement-owner", "--store", store, "--view", view}
	if nativeCheckout != "" {
		args = append(args, "--native-checkout", nativeCheckout, "--native-root-fd", "3")
	}
	return args
}

func codegraphRetireIndexArgs(checkout, store string, enqueueOnly bool) []string {
	args := []string{"retire-index", "--checkout", checkout, "--store", store}
	if enqueueOnly {
		args = append(args, "--enqueue-only")
	}
	return args
}

func codegraphMarksArgs(store string) []string {
	return []string{"marks", "--store", store}
}

func codegraphGCArgs(store string, basesOnly bool) []string {
	args := []string{"gc", "--store", store}
	if basesOnly {
		args = append(args, "--bases-only")
	}
	return args
}

func codegraphPrepareArgs(checkout, store string, skipGC bool) []string {
	args := []string{"prepare", "--checkout", checkout, "--store", store}
	if skipGC {
		args = append(args, "--skip-gc")
	}
	return args
}

func runCodegraphBases(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, tool, dir string, args ...string) bool {
	result, err := runCodegraph(ctx, c, start, podGuard, tool, dir, args...)
	if result.stderr != "" {
		fmt.Fprint(os.Stderr, result.stderr)
	}
	if err := errors.Join(err, ctx.Err()); err != nil {
		fmt.Fprintf(os.Stderr, "[legion] codegraph-bases %s in %s did not complete: %v\n", args[0], dir, err)
	} else if result.exitCode != 0 || result.timedOut || result.cappedAt != 0 || result.signal != "" {
		fmt.Fprintf(os.Stderr, "[legion] codegraph-bases %s in %s failed (exit %d, signal %s)\n",
			args[0], dir, result.exitCode, result.signal)
	} else {
		return true
	}
	return false
}

func warmCodegraphIndexOn(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, dir string, launched time.Time, repairer string) {
	warmCodegraphIndexWithRetirementOwner(ctx, c, start, podGuard, dir, launched, repairer, false)
}

func warmCodegraphIndexWithRetirementOwner(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, dir string, launched time.Time, repairer string, supervised bool) {
	baseTool, store, retireErr := codegraphBases()
	if retireErr != nil {
		fmt.Fprintf(os.Stderr, "[legion] CodeGraph retirement is unavailable for %s: %v\n", dir, retireErr)
	}
	retire := func() {
		if retireErr == nil && ctx.Err() == nil {
			runCodegraphBases(ctx, c, start, podGuard, baseTool, dir, codegraphRetireIndexArgs(dir, store, supervised)...)
		}
	}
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
	var generation string
	if retireErr == nil {
		var mayBuild bool
		generation, mayBuild = prepareCodegraphBase(ctx, c, start, podGuard, baseTool, store, dir, supervised)
		if !mayBuild {
			retire()
			return
		}
	}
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
	if step == codegraphStepNone && (generation == "" || holding || lockLive) {
		switch {
		case current && recorded:
			removeRecord()
		case holding:
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s skipped: its last build, %s, %s\n", dir, record.describe(), warmBuildReason(record))
		case lockLive:
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s skipped: a build in progress holds the index lock\n", dir)
		}
		if current {
			retire()
		}
		return
	}
	build := []string{"init"}
	if generation != "" {
		build = []string{"init", "--base", generation}
	} else if step == codegraphStepIndex {
		if !firstRepair(dir, repairer) {
			return
		}
		build[0] = "index"
	}
	var shared struct {
		Mode string `json:"mode"`
	}
	if generation == "" && json.Unmarshal([]byte(status.stdout), &shared) == nil && shared.Mode == "shared" {
		return
	}
	subcommand := build[0]
	buildStarted := time.Now()
	running := warmBuild{Subcommand: subcommand, Started: buildStarted, Outcome: warmOutcomeRunning, CodeGraph: version, Cap: codegraphMemoryCap, Exits: priorExits}
	if podGuard {
		if err := writeWarmBuild(recordFile, running); err != nil {
			fmt.Fprintf(os.Stderr, "[legion] codegraph warm-up for %s could not record its build: %s\n", dir, err)
			return
		}
	}
	result, err := runCodegraph(ctx, c, start, podGuard, codegraphPath, dir, build...)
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
	if generation != "" && !supervised {
		runCodegraphBases(ctx, c, start, podGuard, baseTool, dir, codegraphGCArgs(store, false)...)
	}
	retire()
}

func prepareCodegraphBase(ctx context.Context, c clock.Clock, start procgroup.Starter, podGuard bool, tool, store, checkout string, supervised bool) (string, bool) {
	args := codegraphPrepareArgs(checkout, store, supervised)
	prepared, err := runCodegraph(ctx, c, start, podGuard, tool, checkout, args...)
	if err := errors.Join(err, ctx.Err()); err != nil {
		fmt.Fprintf(os.Stderr, "[legion] CodeGraph prepare for %s did not complete: %v\n", checkout, err)
		return "", false
	}
	if prepared.stderr != "" {
		fmt.Fprint(os.Stderr, prepared.stderr)
	}
	if prepared.exitCode != 0 || prepared.timedOut || prepared.cappedAt != 0 || prepared.signal != "" {
		line := strings.TrimSpace(prepared.stderr)
		if i := strings.LastIndexByte(line, '\n'); i >= 0 {
			line = line[i+1:]
		}
		if prepared.exitCode == 1 && prepared.signal == "" && !prepared.timedOut && prepared.cappedAt == 0 &&
			(line == "unlisted" || strings.HasPrefix(line, "unlisted: ")) {
			return "", true
		}
		fmt.Fprintf(os.Stderr, "[legion] CodeGraph prepare for %s failed (exit %d, signal %s)\n", checkout, prepared.exitCode, prepared.signal)
		return "", false
	}
	var selection struct {
		Generation string `json:"generation"`
	}
	if err := json.Unmarshal([]byte(prepared.stdout), &selection); err != nil || selection.Generation == "" {
		fmt.Fprintf(os.Stderr, "[legion] CodeGraph prepare for %s returned no readable generation\n", checkout)
		return "", false
	}
	return selection.Generation, true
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
	env := []string{"DO_NOT_TRACK=1"}
	if _, ok := os.LookupEnv("CODEGRAPH_NO_WAL_DEFER"); !ok {
		env = append(env, "CODEGRAPH_NO_WAL_DEFER=1")
	}
	if _, ok := os.LookupEnv("CODEGRAPH_PARSE_WORKERS"); podGuard && !ok {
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
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if strings.HasPrefix(name, "CODEGRAPH_") {
			env = append(env, entry)
		}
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
