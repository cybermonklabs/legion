//go:build linux

// legion: tool - drives the real memory guard on this machine's own /proc and memory cgroup against one scenario and prints its readings, kills and verdict, for the person who sets the act share's default from runs in gVisor pods of each size; run with LEGION_MEMORY_GUARD_LIVE=1 and the LEGION_MEMORY_GUARD_LIVE_* inputs below: go test -count=1 -v -timeout 30m -run '^$' -bench '^BenchmarkMemoryGuardLiveSandbox$' -benchtime 1x ./internal/memoryguard/

package memoryguard

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/termsafe"
)

// The live run's environment. BenchmarkMemoryGuardLiveSandbox runs only where liveEnv is 1, which
// the memory guard's measurement Jobs and the builds Jobs of the built-in scenarios set and CI
// does not: no CI step passes -bench. liveHolderEnv is the run's own: it makes the copy of the
// test binary the run starts a holder (holdMemory), the one holder of a scenario liveRunEnv names
// and a built-in scenario's grower.
const (
	liveEnv = "LEGION_MEMORY_GUARD_LIVE"
	// liveGuardEnv is `on`, the guard at its defaults or at liveSettingsEnv's, or `off`, no guard
	// at all: the negative control, which the kernel is expected to end.
	liveGuardEnv = "LEGION_MEMORY_GUARD_LIVE_GUARD"
	// liveSettingsEnv is the JSON of a shimwire.LauncherMemoryGuard, or empty for the defaults.
	liveSettingsEnv = "LEGION_MEMORY_GUARD_LIVE_SETTINGS"
	// liveRunEnv is the scenario, run as `/bin/sh -c`. A growth scenario starts with `exec`, so the
	// scenario's root process is the one that grows, and the one the guard must end.
	liveRunEnv = "LEGION_MEMORY_GUARD_LIVE_RUN"
	// liveExpectEnv is `ended` or `kept`, what the guard must do to the scenario; the guard off
	// ignores it.
	liveExpectEnv = "LEGION_MEMORY_GUARD_LIVE_EXPECT"
	// liveSecondsEnv bounds the scenario: a kept scenario still alive after it has been kept, and a
	// scenario to be ended that the guard has not ended by then fails.
	liveSecondsEnv = "LEGION_MEMORY_GUARD_LIVE_SECONDS"
	// liveCPUSecondsEnv is how long the guard runs alone before the scenario, for its CPU time.
	liveCPUSecondsEnv = "LEGION_MEMORY_GUARD_LIVE_CPU_SECONDS"
	// liveScenarioEnv names a built-in scenario, one whose processes the test starts itself in
	// place of liveRunEnv's: liveV2Scenario or liveV7Scenario. Empty, the test runs liveRunEnv's
	// scenario. A built-in scenario runs the guard (liveGuardEnv on), names neither a liveRunEnv
	// nor a liveExpectEnv, since its verdict is its own checks, and measures no CPU time
	// (liveCPUSecondsEnv).
	liveScenarioEnv = "LEGION_MEMORY_GUARD_LIVE_SCENARIO"
	// liveSparedBytesEnv is how many bytes the test's own process, which the guard spares, holds,
	// every page written, before the scenario (holdSpared); empty for none. liveV7Scenario holds
	// liveV7SparedPercent of the limit there itself, and refuses it.
	liveSparedBytesEnv = "LEGION_MEMORY_GUARD_LIVE_SPARED_BYTES"
	// liveIssuePodEnv set to 1 runs the guard with Config.IssuePod true, the rules of an issue
	// pod's guard alone (the end of a role's grown agent and the steps after a give-up); empty or 0
	// runs it with the field false.
	liveIssuePodEnv = "LEGION_MEMORY_GUARD_LIVE_ISSUE_POD"
	liveHolderEnv   = "LEGION_MEMORY_GUARD_LIVE_HOLDER"
	// liveHolderBytesEnv is how many bytes a holder holds, liveHolderBytes where it is empty, and
	// liveHolderGrowEnv set to 1 makes the holder a grower, which then adds liveGrowStep every
	// liveGrowEvery until it is killed.
	liveHolderBytesEnv = "LEGION_MEMORY_GUARD_LIVE_HOLDER_BYTES"
	liveHolderGrowEnv  = "LEGION_MEMORY_GUARD_LIVE_HOLDER_GROW"
)

const (
	liveProc   = "/proc"
	liveCgroup = "/sys/fs/cgroup/memory"
	// liveHolderBytes is what the holder allocates and writes: memory in a process the guard may
	// end, smaller than any scenario it must end, so a guard that ends the holder ended the wrong
	// process.
	liveHolderBytes = 256 << 20
	// liveIdleSleeps is how many idle processes the test starts beside the holder, so that a scan
	// reads about as many processes as an issue pod holds whose deployment defines no role of its
	// own.
	liveIdleSleeps        = 50
	liveSampleEvery       = 100 * time.Millisecond
	liveSecondsDefault    = 120
	liveCPUSecondsDefault = 60
	// liveStartBound bounds the holder's start: writing 256 MiB takes about a second.
	liveStartBound = time.Minute
	// liveExitBound bounds how long a process sent SIGKILL takes to exit.
	liveExitBound = time.Minute
	// liveReportGrace is how long the test waits for the guard's report of a kill once the
	// scenario has exited by SIGKILL: the guard reads the cgroup's counter between its kill and
	// its report.
	liveReportGrace = 5 * time.Second
	// liveFallBound bounds the wait for the reading to fall after a kill: the longest wait the
	// settings allow, so a fall slower than the guard's own wait is still measured.
	liveFallBound = shimwire.MemoryGuardWaitMax * time.Second
	// liveDeadlineMargin is what the test leaves of the test binary's deadline for its own end, so
	// a -timeout shorter than the run ends in a verdict line and not in the binary's panic.
	liveDeadlineMargin = 15 * time.Second
	// liveRelayLineBytes bounds one relayed line of the holder's or the scenario's output, so each
	// is one write that no other line splits.
	liveRelayLineBytes = 1024
	// liveStamp is RFC 3339 with milliseconds, the time every line carries.
	liveStamp = "2006-01-02T15:04:05.000Z07:00"

	liveDeadlineReason = "the test binary's deadline came first: run with a longer -timeout"
	liveGuardOffReason = "the guard turned off for good; its off line says why"
)

// The built-in scenarios (liveScenarioEnv), each the run of one live check of the guard, which this
// file calls by the first part of its name, v2 and v7. liveV2Scenario is the processes line and
// the act share at an issue pod's defaults: the spared process holds liveSparedBytesEnv's bytes
// (1 GiB in the Jobs that run it), three holders the guard may end hold liveV2HolderBytes,
// liveSmalls more hold liveSmallBytes each, and then one grower adds liveGrowStep every
// liveGrowEvery up to the mark (runV2). liveV7Scenario is the step after a give-up: the spared
// process holds liveV7SparedPercent of the limit and liveV7Holders holders the guard may end hold
// liveV7HolderBytes each, so the guard gives the rise up with nothing to end, and once it has said
// so one grower starts (runV7). Each holder and each small one is a python3 running
// liveHolderScript; the grower is the test binary again (holdMemory).
const (
	liveV2Scenario = "v2-processes"
	liveV7Scenario = "v7-after-stop"
	// liveRole is the role the built-in scenarios' classifier gives the test's own process, which
	// it protects, and each process the scenario starts, which it does not (classify), so each
	// processes line names the spared process with its role and sums that role.
	liveRole = "live"
	// liveIssueActDefault is an issue pod's default act share, which v2's verdict holds the guard's
	// started line and its first kill to where liveSettingsEnv sets no settings.
	// It is the head's shimwire.MemoryGuardIssueActDefault, which this file cannot name: v2's
	// negative control builds the file in main's package, which has no such constant, and
	// TestLiveVerdictReadsTheGuardsOwnWords holds the two equal.
	liveIssueActDefault = 75
	liveSmalls          = 100
	liveSmallBytes      = 2 << 20
	liveGrowStep        = 64 << 20
	liveGrowEvery       = 250 * time.Millisecond
	// liveKillSlack is how far above the mark v2 lets the first kill's reading be: 108 MB.
	liveKillSlack = 108_000_000
	// liveSizePercent is how far, in percent of the bytes a process printed it holds, the size a
	// processes line gives that process may be from them (v2).
	liveSizePercent     = 5
	liveV7SparedPercent = 77
	liveV7Holders       = 2
	liveV7HolderBytes   = 50 << 20
	// liveKillLineBound bounds v2's wait for the processes line of the first kill, whose scan
	// starts at the kill's reading and whose line comes at the guard's reading after the scan ends.
	liveKillLineBound = 30 * time.Second
	// The guard's words a verdict reads that main's package lacks, so this file writes them itself
	// and TestLiveVerdictReadsTheGuardsOwnWords holds each to the head's own: the processes line's
	// prefix (processesLine), two of its triggers (triggerBand, triggerKill), the since-stop rule
	// (ruleSinceStop), and the least time between two band scans of a stay (bandScanEvery).
	liveProcessesPrefix = linePrefix + "processes "
	liveTriggerBand     = "band"
	liveTriggerKill     = "kill"
	liveRuleSinceStop   = "since-stop"
	liveBandEvery       = 10 * time.Second
)

// liveV2HolderBytes is what v2's three holders hold, each a process the guard may end.
var liveV2HolderBytes = []int{200 << 20, 400 << 20, 800 << 20}

// liveHolderScript is a built-in scenario's holder and small process, run as `python3 -c` with
// the bytes it holds as its argument: it maps them anonymous and private, as liveHold maps the
// test's own, writes one byte of every page so each is resident, says so on stdout (`held
// bytes=…`), and sleeps until it is killed. Python's mmap of no file maps shared by default, whose
// pages are shared memory rather than the AnonPages the guard reads, so it asks for a private map.
// Each is a python3 and not the test binary again because a copy of the Go test binary holds about
// 13.5 MiB of anonymous memory of its own: in a v2 run the processes line read each 2 MiB one at
// about 15.5 MiB, some of them past the line's 16 MiB floor, and the 200 MiB holder at
// 223,854,592 B, 6.7% over its bytes. This script measured
// in an issue pod under gVisor reads 7,452 kB of smaps Anonymous holding 2 MiB and 209,880 kB
// holding 200 MiB, about 5 MiB over its bytes, 2.5% of the smallest holder's.
const liveHolderScript = `import mmap, sys, time
n = int(sys.argv[1])
m = mmap.mmap(-1, n, flags=mmap.MAP_PRIVATE)
for o in range(0, n, mmap.PAGESIZE):
    m[o] = 1
print("held bytes=%d" % n, flush=True)
while True:
    time.sleep(3600)
`

// BenchmarkMemoryGuardLiveSandbox runs the real guard, with the pidfd kill and the wall clock, on
// this machine's own /proc and memory cgroup, against one scenario: liveRunEnv's, or a built-in one
// (liveScenarioEnv). The memory guard's measurement Jobs run it in gVisor pods of each size, and
// its lines are the record the act share's default is set from; builds Jobs run the built-in
// scenarios at a pull request's head and, as their negative controls, in main's package with this
// file copied in, which is why the file names nothing main's package lacks (liveSetBool,
// liveIssueActDefault). It is a tool, not a test: the LEGION_MEMORY_GUARD_LIVE_* names are its
// inputs, and it fails, naming liveEnv, unless liveEnv is 1. Run it once, with -benchtime 1x: each
// run of its body is the whole scenario. In a scenario of liveRunEnv's the guard has no
// classifier, so it protects the test process alone, as the launcher protects itself; a built-in
// scenario's classifier protects the test process too, and gives it and the scenario's processes a
// role (classify).
//
// Every line goes straight to stdout, one write each and none buffered, starts `live: ` and ends
// with its time (`at=`), so a pod the kernel ends keeps every line written before the end. The
// last line is `live: verdict PASS` or `live: verdict FAIL reason=…`, except in a run the kernel
// ends, which is what the guard off is expected to end in. A built-in scenario prints each check of
// its verdict on a `live: check` line before it, and its verdict line names them: `live: verdict
// PASS checks=…`, or `live: verdict FAIL reason=failed checks: …`, each failed check with what it
// read, then the ones that passed.
func BenchmarkMemoryGuardLiveSandbox(b *testing.B) {
	if os.Getenv(liveHolderEnv) == "1" {
		holdMemory()
	}
	if os.Getenv(liveEnv) != "1" {
		b.Fatal("the live run needs " + liveEnv + "=1: it drives the guard on this machine's own memory and cgroup, so it runs only where a person sets it")
	}
	out := &liveLog{}
	r := &liveRun{t: b, out: out}
	if reason := r.run(); reason != "" {
		out.printf("verdict FAIL reason=%s", reason)
		b.Fatal(reason)
	}
	if r.checks != "" {
		out.printf("verdict PASS %s", r.checks)
		return
	}
	out.printf("verdict PASS")
}

// holdMemory is a holder, the test binary started again with liveHolderEnv: it holds
// liveHolderBytesEnv's bytes, liveHolderBytes where that names none, every page written (liveHold),
// says so on stdout, and sleeps until it is killed. A grower (liveHolderGrowEnv) adds liveGrowStep
// every liveGrowEvery after that, every page written, and says what it holds after each step.
func holdMemory() {
	n := liveHolderBytes
	if text := os.Getenv(liveHolderBytesEnv); text != "" {
		var err error
		if n, err = strconv.Atoi(text); err != nil || n < 0 {
			fmt.Printf("holder: %s is %q, want a whole number of bytes\n", liveHolderBytesEnv, text)
			os.Exit(2)
		}
	}
	if _, err := liveHold(n); err != nil {
		fmt.Printf("holder: hold %d bytes: %v\n", n, err)
		os.Exit(2)
	}
	fmt.Printf("held bytes=%d\n", n)
	if os.Getenv(liveHolderGrowEnv) == "1" {
		for held := n; ; {
			if _, err := liveHold(liveGrowStep); err != nil {
				fmt.Printf("grower: hold %d bytes more: %v\n", liveGrowStep, err)
				os.Exit(2)
			}
			held += liveGrowStep
			fmt.Printf("grew bytes=%d\n", held)
			time.Sleep(liveGrowEvery)
		}
	}
	for {
		time.Sleep(time.Hour)
	}
}

// liveHold maps n bytes of anonymous memory outside the Go heap and writes every page of it, so
// the process's smaps counts each page as Anonymous and no collection of the heap moves the size
// the guard reads; nothing for n of 0. The mapping stays for the process's life.
func liveHold(n int) ([]byte, error) {
	if n == 0 {
		return nil, nil
	}
	held, err := syscall.Mmap(-1, 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(held); i += os.Getpagesize() {
		held[i] = 1
	}
	return held, nil
}

// liveConfig is the run the environment asks for.
type liveConfig struct {
	guardOn bool
	// settings are what the guard runs by; wire is liveSettingsEnv's, nil for the defaults.
	settings  Settings
	wire      *shimwire.LauncherMemoryGuard
	run       string
	expect    string
	bound     time.Duration
	cpuWindow time.Duration
	// scenario is the built-in scenario (liveScenarioEnv), "" for liveRunEnv's; spared the bytes
	// the test's own process holds before the scenario (liveSparedBytesEnv, or v7's share of the
	// limit, which printStart reckons); issuePod whether the guard runs as an issue pod's
	// (liveIssuePodEnv).
	scenario string
	spared   uint64
	issuePod bool
}

func readLiveConfig() (liveConfig, error) {
	c := liveConfig{settings: Defaults(), run: os.Getenv(liveRunEnv), scenario: os.Getenv(liveScenarioEnv)}
	switch mode := os.Getenv(liveGuardEnv); mode {
	case "on":
		c.guardOn = true
	case "off":
	default:
		return c, fmt.Errorf("%s is %q, want on or off", liveGuardEnv, mode)
	}
	switch c.scenario {
	case "":
		if strings.TrimSpace(c.run) == "" {
			return c, fmt.Errorf("%s names no scenario", liveRunEnv)
		}
	case liveV2Scenario, liveV7Scenario:
		switch {
		case !c.guardOn:
			return c, fmt.Errorf("%s %s runs the guard: %s must be on", liveScenarioEnv, c.scenario, liveGuardEnv)
		case c.run != "" || os.Getenv(liveExpectEnv) != "":
			return c, fmt.Errorf("%s %s starts its own processes and judges them by its own checks: leave %s and %s empty",
				liveScenarioEnv, c.scenario, liveRunEnv, liveExpectEnv)
		}
	default:
		return c, fmt.Errorf("%s is %q, want empty, %s or %s", liveScenarioEnv, c.scenario, liveV2Scenario, liveV7Scenario)
	}
	var err error
	if c.bound, err = liveSeconds(liveSecondsEnv, liveSecondsDefault); err != nil {
		return c, err
	}
	if c.cpuWindow, err = liveSeconds(liveCPUSecondsEnv, liveCPUSecondsDefault); err != nil {
		return c, err
	}
	if text := os.Getenv(liveSparedBytesEnv); text != "" {
		n, err := strconv.ParseUint(text, 10, 64)
		switch {
		case err != nil || n == 0:
			return c, fmt.Errorf("%s is %q, want a whole number of bytes above 0", liveSparedBytesEnv, text)
		case c.scenario == liveV7Scenario:
			return c, fmt.Errorf("%s %s has the test's own process hold %d%% of the limit itself: leave %s empty",
				liveScenarioEnv, c.scenario, liveV7SparedPercent, liveSparedBytesEnv)
		}
		c.spared = n
	}
	if c.scenario == liveV2Scenario && c.spared == 0 {
		return c, fmt.Errorf("%s %s needs %s, the bytes its spared process holds (the scenario holds 1 GiB)",
			liveScenarioEnv, c.scenario, liveSparedBytesEnv)
	}
	switch text := os.Getenv(liveIssuePodEnv); text {
	case "", "0":
	case "1":
		c.issuePod = true
	default:
		return c, fmt.Errorf("%s is %q, want 1, 0 or empty", liveIssuePodEnv, text)
	}
	if !c.guardOn {
		return c, nil
	}
	if c.scenario == "" {
		switch c.expect = os.Getenv(liveExpectEnv); c.expect {
		case "ended", "kept":
		default:
			return c, fmt.Errorf("%s is %q, want ended or kept", liveExpectEnv, c.expect)
		}
	}
	if text := os.Getenv(liveSettingsEnv); text != "" {
		var w shimwire.LauncherMemoryGuard
		dec := json.NewDecoder(strings.NewReader(text))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&w); err != nil {
			return c, fmt.Errorf("%s: %w", liveSettingsEnv, err)
		}
		if dec.More() {
			return c, fmt.Errorf("%s holds more than one JSON object", liveSettingsEnv)
		}
		if err := w.Validate(); err != nil {
			return c, fmt.Errorf("%s: %w", liveSettingsEnv, err)
		}
		c.wire = &w
		c.settings = SettingsOf(w)
	}
	return c, nil
}

// liveSeconds is the whole number of seconds name holds, or fallback where it holds none.
func liveSeconds(name string, fallback int) (time.Duration, error) {
	text := os.Getenv(name)
	if text == "" {
		return time.Duration(fallback) * time.Second, nil
	}
	n, err := strconv.Atoi(text)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("%s is %q, want a whole number of seconds above 0", name, text)
	}
	return time.Duration(n) * time.Second, nil
}

// liveLog writes the live test's lines to stdout, each whole line in one write and none buffered,
// so a pod the kernel ends keeps every line written before the end. A line starts `live: ` and
// ends with its time.
type liveLog struct{ mu sync.Mutex }

// printf writes one line, stamped with the time it is written.
func (l *liveLog) printf(format string, args ...any) {
	l.write(fmt.Sprintf(format, args...) + " at=" + liveTime(time.Now()))
}

// write writes text, which carries its own time, as one line.
func (l *liveLog) write(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = os.Stdout.WriteString("live: " + text + "\n")
}

func liveTime(t time.Time) string { return t.UTC().Format(liveStamp) }

// liveMS is d in milliseconds, or none for a d below 0, which is a time never measured.
func liveMS(d time.Duration) string {
	if d < 0 {
		return "none"
	}
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)
}

// liveRun is one run of the live test, its steps in the order run takes them.
type liveRun struct {
	t   testing.TB
	out *liveLog
	cfg liveConfig
	ctx context.Context
	// limit is the container's limit, as printStart read it, and python the python3 a built-in
	// scenario's holders run (runBuiltIn).
	limit  uint64
	python string

	holder    *liveChild
	guard     *Guard
	watch     *guardWatch
	stopGuard func()

	scenario    *liveChild
	sampler     *liveSampler
	samplerStop chan struct{}
	samplerDone chan struct{}
	finished    bool

	// A built-in scenario's processes (liveScenarioEnv): holders and smalls are the pids of the ones
	// that hold still, in the order they started, and bytes what each of those and the test's own
	// process said they hold. mu guards ours, each process the scenario started by its pid, with its
	// kind, which the classifier reads on the guard's goroutines, and growth, the grower's bytes
	// after each of its steps with the time the test read them, which the grower's relay writes.
	holders, smalls []int
	bytes           map[int]uint64
	mu              sync.Mutex
	ours            map[int]string
	growth          []liveGrowth
	// checks names the checks of a built-in scenario's verdict once every one has passed, for the
	// verdict line.
	checks string
}

// run takes the run's steps and answers why it fails, or "" when it passes. Each step's processes
// are ended before it returns, except the holders' and the idle sleeps', which the test's cleanup
// ends after the verdict line. The test's own process holds its spared bytes first, before any
// process of the scenario starts (holdSpared).
func (r *liveRun) run() string {
	cfg, err := readLiveConfig()
	if err != nil {
		return err.Error()
	}
	r.cfg = cfg
	ctx, cancel := liveDeadline()
	defer cancel()
	r.ctx = ctx
	r.bytes, r.ours = map[int]uint64{}, map[int]string{}
	defer r.teardown()
	if reason := r.printStart(); reason != "" {
		return reason
	}
	if reason := r.holdSpared(); reason != "" {
		return reason
	}
	if cfg.scenario != "" {
		return r.runBuiltIn()
	}
	if reason := r.startHelpers(); reason != "" {
		return reason
	}
	if cfg.guardOn {
		r.startGuard()
		if reason := r.measureCPU(); reason != "" {
			return reason
		}
	}
	if reason := r.startScenario(); reason != "" {
		return reason
	}
	switch {
	case !cfg.guardOn:
		return r.awaitOff()
	case cfg.expect == "ended":
		return r.awaitEnded()
	default:
		return r.awaitKept()
	}
}

// liveBinaryStart is when the test binary began, no later than the moment its -test.timeout
// starts counting from.
var liveBinaryStart = time.Now()

// liveDeadline is a context that ends liveDeadlineMargin before the test binary's own deadline:
// its -test.timeout counted from liveBinaryStart, read from the flag since a benchmark has no
// Deadline of its own. That ends a little before the binary's deadline, which counts from a moment
// after liveBinaryStart.
func liveDeadline() (context.Context, context.CancelFunc) {
	if timeout, ok := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration); ok && timeout > 0 {
		return context.WithDeadline(context.Background(), liveBinaryStart.Add(timeout-liveDeadlineMargin))
	}
	return context.WithCancel(context.Background())
}

// printStart prints the start line: the guard's mode and settings, the limit and AnonPages read
// once, the mark, the kernel's version (gVisor's own under gVisor), the test's pid, and the
// built-in scenario, the bytes the test's own process holds before the scenario, and whether the
// guard runs as an issue pod's, `absent` where this build's Config has no IssuePod (main's). It
// keeps the limit, and reckons v7's spared bytes from it.
func (r *liveRun) printStart() string {
	anon, _, err := liveMeminfo()
	if err != nil {
		return err.Error()
	}
	limit, err := liveCount(filepath.Join(liveCgroup, "memory.limit_in_bytes"))
	switch {
	case err != nil:
		return err.Error()
	case limit == 0 || limit >= noLimit:
		return fmt.Sprintf("the container's limit reads %d: the live test needs a memory limit", limit)
	}
	r.limit = limit
	if r.cfg.scenario == liveV7Scenario {
		page := uint64(os.Getpagesize())
		r.cfg.spared = share(limit, liveV7SparedPercent) / page * page
	}
	version, err := os.ReadFile(filepath.Join(liveProc, "version"))
	if err != nil {
		return err.Error()
	}
	mode, settings, mark := "off", "settings=none", "none"
	if r.cfg.guardOn {
		s, from := r.cfg.settings, "defaults"
		if r.cfg.wire != nil {
			from = liveSettingsEnv
		}
		mode = "on"
		settings = fmt.Sprintf("settings=%s act_percent=%d floor_percent=%d wait=%s interval=%s",
			from, s.ActPercent, s.FloorPercent, s.Wait, s.Interval)
		mark = strconv.FormatUint(share(limit, s.ActPercent), 10)
	}
	issuePod := strconv.FormatBool(r.cfg.issuePod)
	if !liveSetBool(&Config{}, "IssuePod", false) {
		issuePod = "absent"
	}
	r.out.printf("start guard=%s %s limit=%d anon_pages=%d mark=%s pid=%d expect=%s seconds=%d cpu_seconds=%d version=%q run=%q scenario=%s spared_bytes=%d issue_pod=%s",
		mode, settings, limit, anon, mark, os.Getpid(), cmp.Or(r.cfg.expect, "none"),
		int(r.cfg.bound/time.Second), int(r.cfg.cpuWindow/time.Second), strings.TrimSpace(string(version)), r.cfg.run,
		cmp.Or(r.cfg.scenario, "none"), r.cfg.spared, issuePod)
	return ""
}

// holdSpared has the test's own process hold the run's spared bytes, every page written, outside
// the Go heap (liveHold), so no collection moves the size the guard reads; the guard spares this
// process, which it reads as its own. It prints the bytes once they are held, and keeps them as
// what the process said it holds, which v2's verdict reads.
func (r *liveRun) holdSpared() string {
	if r.cfg.spared == 0 {
		return ""
	}
	held, err := liveHold(int(r.cfg.spared))
	if err != nil {
		return fmt.Sprintf("hold the spared bytes in the test's own process: %v", err)
	}
	r.t.Cleanup(func() { _ = syscall.Munmap(held) })
	r.bytes[os.Getpid()] = r.cfg.spared
	r.out.printf("process kind=spared pid=%d bytes=%d", os.Getpid(), r.cfg.spared)
	return ""
}

// startHelpers starts the holder, waits until it holds its memory, and starts the idle sleeps.
// The test's cleanup kills and waits for each, whatever the outcome.
func (r *liveRun) startHelpers() string {
	ready := make(chan struct{})
	var once sync.Once
	cmd := exec.Command(os.Args[0], "-test.run=^$", "-test.bench=^BenchmarkMemoryGuardLiveSandbox$", "-test.benchtime=1x")
	cmd.Env = append(os.Environ(), liveHolderEnv+"=1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	holder, err := startLiveChild(r.out, "holder", cmd, func(line string) {
		if strings.HasPrefix(line, "held ") {
			once.Do(func() { close(ready) })
		}
	})
	if err != nil {
		return fmt.Sprintf("start the holder: %v", err)
	}
	r.holder = holder
	r.t.Cleanup(func() { holder.end() })
	select {
	case <-ready:
	case <-holder.done:
		return fmt.Sprintf("the holder ended (%s) before it held its memory", holder.state)
	case <-time.After(liveStartBound):
		return fmt.Sprintf("the holder did not hold its memory within %s", liveStartBound)
	case <-r.ctx.Done():
		return liveDeadlineReason
	}
	for range liveIdleSleeps {
		sleep := exec.Command("sleep", "3600")
		sleep.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
		if err := sleep.Start(); err != nil {
			return fmt.Sprintf("start an idle sleep: %v", err)
		}
		r.t.Cleanup(func() {
			_ = sleep.Process.Kill()
			_ = sleep.Wait()
		})
	}
	anon, _, err := liveMeminfo()
	if err != nil {
		return err.Error()
	}
	r.out.printf("helpers holder_pid=%d holder_bytes=%d idle_sleeps=%d anon_pages=%d",
		holder.cmd.Process.Pid, liveHolderBytes, liveIdleSleeps, anon)
	return ""
}

// startGuard starts the real guard, its lines printed as the test's own, its readings, kills and,
// in a built-in scenario, lines watched (guardWatch), at the settings the run asks for: the
// defaults, or liveSettingsEnv's as the guard's Config.Start, which main's package and the head's
// both take, where the arguments of Apply differ between them (the head's takes the role and
// agentKills too). A built-in scenario's guard has a classifier (classify). The guard runs as an
// issue pod's where liveIssuePodEnv says so, through Config.IssuePod set by its name
// (liveSetBool), since main's Config has no such field; the start line says where it has none.
func (r *liveRun) startGuard() {
	r.watch = &guardWatch{act: r.cfg.settings.ActPercent, notify: make(chan struct{}, 1), keep: r.cfg.scenario != ""}
	cfg := Config{
		Sink: r.watch.sink,
		Logf: func(format string, args ...any) {
			line := fmt.Sprintf(format, args...)
			r.out.printf("guard: %s", line)
			r.watch.line(line)
		},
	}
	if r.cfg.wire != nil {
		cfg.Start = r.cfg.settings
	}
	if r.cfg.scenario != "" {
		cfg.Classify = r.classify
	}
	liveSetBool(&cfg, "IssuePod", r.cfg.issuePod)
	g := New(cfg)
	g.observe = r.watch.observe
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		g.Run(ctx)
	}()
	r.guard = g
	r.stopGuard = sync.OnceFunc(func() {
		cancel()
		<-done
	})
}

// measureCPU runs the guard alone for the CPU window, with no scenario and no sampling, and
// prints the CPU time the test process used over it: the guard's own plus that of the idle rest of
// the test process (the Go runtime, and the goroutines that wait on the holder and relay its
// output), which one process cannot tell apart. The window starts as the guard does, so its first
// reading, and the scan for the hourly line that reading starts, count in it.
func (r *liveRun) measureCPU() string {
	userBefore, sysBefore, err := liveCPU()
	if err != nil {
		return fmt.Sprintf("getrusage: %v", err)
	}
	start := time.Now()
	select {
	case <-time.After(r.cfg.cpuWindow):
	case <-r.ctx.Done():
		return liveDeadlineReason
	}
	userAfter, sysAfter, err := liveCPU()
	if err != nil {
		return fmt.Sprintf("getrusage: %v", err)
	}
	elapsed := time.Since(start)
	user, sys := userAfter-userBefore, sysAfter-sysBefore
	r.out.printf("cpu window=%ds user=%.3f sys=%.3f percent_of_core=%.3f",
		int(r.cfg.cpuWindow/time.Second), user.Seconds(), sys.Seconds(), 100*(user+sys).Seconds()/elapsed.Seconds())
	if r.guard.isDead() {
		return liveGuardOffReason
	}
	return ""
}

// liveCPU is the user and system CPU time the test process has used so far, every thread of it.
func liveCPU() (user, sys time.Duration, err error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, 0, err
	}
	return time.Duration(usage.Utime.Nano()), time.Duration(usage.Stime.Nano()), nil
}

// startScenario starts the scenario in a process group of its own, so the test can end whatever
// it started, and the sampler beside it.
func (r *liveRun) startScenario() string {
	cmd := exec.Command("/bin/sh", "-c", r.cfg.run)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return r.runScenario("scenario", cmd, nil)
}

// runScenario starts cmd as the run's scenario, its output relayed behind name and each line also
// handed to onLine where that is set, and the sampler beside it: liveRunEnv's scenario, or a
// built-in scenario's grower (startGrower).
func (r *liveRun) runScenario(name string, cmd *exec.Cmd, onLine func(string)) string {
	scenario, err := startLiveChild(r.out, name, cmd, onLine)
	if err != nil {
		return fmt.Sprintf("start the %s: %v", name, err)
	}
	r.scenario = scenario
	r.out.printf("scenario pid=%d", cmd.Process.Pid)
	r.sampler = &liveSampler{out: r.out, root: cmd.Process.Pid}
	r.samplerStop, r.samplerDone = make(chan struct{}), make(chan struct{})
	go func() {
		defer close(r.samplerDone)
		r.sampler.run(scenario.done, r.samplerStop)
	}()
	return ""
}

// awaitOff waits, with no guard, for the scenario to end. The kernel is expected to end the pod
// first, so a scenario that ends by itself is a negative control that never reached the kill.
func (r *liveRun) awaitOff() string {
	select {
	case <-r.scenario.done:
	case <-r.ctx.Done():
		return liveDeadlineReason
	}
	r.finishScenario()
	return fmt.Sprintf("with no guard the scenario ended by itself (%s) before the kernel ended the pod: the negative control never reached the kernel's kill",
		r.scenario.state)
}

// awaitEnded waits for the guard to end the scenario, and passes when its first kill is the
// scenario's root, the root ended by SIGKILL, and the holder is alive. It prints the kill's
// measurements whenever the kill was the root's.
func (r *liveRun) awaitEnded() string {
	root := r.scenario.cmd.Process.Pid
	k, reason := r.awaitFirstKill()
	if reason != "" {
		return reason
	}
	if k.PID != root {
		r.finishScenario()
		return fmt.Sprintf(`the guard ended pid %d and not the scenario's root %d: executable="%s"`, k.PID, root, k.Executable)
	}
	select {
	case <-r.scenario.done:
	case <-time.After(liveExitBound):
	case <-r.ctx.Done():
		return liveDeadlineReason
	}
	exited := !r.scenario.alive()
	_, finish := r.finishScenario()
	r.watch.await(r.ctx, time.Until(k.At.Add(liveFallBound)), func() bool {
		first, _ := r.watch.firstKill()
		return first.fallen
	})
	k, _ = r.watch.firstKill()
	fall := time.Duration(-1)
	if k.fallen {
		fall = k.fall
	}
	r.out.printf("killed pid=%d reading_at_kill=%d share_at_kill=%.2f%% decision_ms=%s fall_ms=%s longest_interval_ms=%s max_rise_per_sample=%d size=%d kills=%d",
		k.PID, k.ReadingBytes, 100*float64(k.ReadingBytes)/float64(k.LimitBytes), liveMS(k.decision), liveMS(fall),
		liveMS(r.watch.longestInterval()), r.sampler.maxRise, k.SizeBytes, r.watch.kills())
	switch {
	case !exited:
		return fmt.Sprintf("the scenario's root %d had not exited %s after the guard's kill", root, liveExitBound)
	case !liveSIGKILL(r.scenario.state):
		return fmt.Sprintf("the scenario's root %d ended with %s and not by SIGKILL", root, r.scenario.state)
	case !r.holder.alive():
		return fmt.Sprintf("the holder is dead (%s)", r.holder.state)
	}
	return finish
}

// awaitFirstKill waits for the guard's first kill, and answers why there is none: the scenario
// ended by itself, the bound passed, or the guard turned off.
func (r *liveRun) awaitFirstKill() (watchedKill, string) {
	bound := time.NewTimer(r.cfg.bound)
	defer bound.Stop()
	scenarioDone := r.scenario.done
	var grace <-chan time.Time
	for {
		if k, ok := r.watch.firstKill(); ok {
			return k, ""
		}
		select {
		case <-r.watch.notify:
		case <-scenarioDone:
			scenarioDone = nil
			if !liveSIGKILL(r.scenario.state) {
				r.finishScenario()
				return watchedKill{}, fmt.Sprintf("the scenario ended by itself (%s) and the guard ended nothing", r.scenario.state)
			}
			grace = time.After(liveReportGrace)
		case <-grace:
			r.finishScenario()
			return watchedKill{}, fmt.Sprintf("the scenario ended by SIGKILL and the guard reported no kill within %s", liveReportGrace)
		case <-bound.C:
			r.finishScenario()
			if r.guard.isDead() {
				return watchedKill{}, liveGuardOffReason
			}
			return watchedKill{}, fmt.Sprintf("the guard ended nothing within %ds", int(r.cfg.bound/time.Second))
		case <-r.ctx.Done():
			return watchedKill{}, liveDeadlineReason
		}
	}
}

// awaitKept waits for the scenario to end by itself or to outlive the bound, and passes when it
// ended with status 0 or was alive at the bound, the guard ended nothing, and the holder is alive.
func (r *liveRun) awaitKept() string {
	bound := time.NewTimer(r.cfg.bound)
	defer bound.Stop()
	for waiting := true; waiting; {
		if k, ok := r.watch.firstKill(); ok {
			r.finishScenario()
			return liveKeptKillReason(k)
		}
		select {
		case <-r.watch.notify:
		case <-r.scenario.done:
			waiting = false
		case <-bound.C:
			waiting = false
		case <-r.ctx.Done():
			return liveDeadlineReason
		}
	}
	byTest, finish := r.finishScenario()
	if r.scenario.alive() {
		return finish
	}
	if !byTest && liveSIGKILL(r.scenario.state) {
		r.watch.await(r.ctx, liveReportGrace, func() bool {
			_, ok := r.watch.firstKill()
			return ok
		})
	}
	if k, ok := r.watch.firstKill(); ok {
		return liveKeptKillReason(k)
	}
	switch {
	case !byTest && !r.scenario.state.Success():
		return fmt.Sprintf("the scenario ended by itself with %s and not status 0", r.scenario.state)
	case !r.holder.alive():
		return fmt.Sprintf("the holder is dead (%s)", r.holder.state)
	case r.guard.isDead():
		return liveGuardOffReason
	case finish != "":
		return finish
	}
	r.out.printf("kept highest_sample=%s max_rise_per_sample=%d", r.sampler.highestField(), r.sampler.maxRise)
	return ""
}

func liveKeptKillReason(k watchedKill) string {
	return fmt.Sprintf(`the guard ended pid %d: executable="%s"`, k.PID, k.Executable)
}

// liveSIGKILL is whether state is a process ended by SIGKILL.
func liveSIGKILL(state *os.ProcessState) bool {
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

// finishScenario ends the scenario's process group, whatever of it still runs, stops the sampler
// and prints the end line, once. byTest is the scenario's root still running when the test ended
// it, and reason is why the run's samples cannot be trusted, or "".
func (r *liveRun) finishScenario() (byTest bool, reason string) {
	if r.finished {
		return false, ""
	}
	r.finished = true
	byTest = r.scenario.alive()
	exited := r.scenario.end()
	close(r.samplerStop)
	<-r.samplerDone
	status := "running"
	if exited {
		status = r.scenario.state.String()
	}
	s := r.sampler
	r.out.printf("end pid=%d status=%q ended_by_test=%t samples=%d highest_sample=%s max_rise_per_sample=%d",
		r.scenario.cmd.Process.Pid, status, byTest, s.samples, s.highestField(), s.maxRise)
	switch {
	case !exited:
		return byTest, fmt.Sprintf("the scenario's root had not exited %s after SIGKILL", liveExitBound)
	case s.err != nil:
		return byTest, fmt.Sprintf("a sample failed: %v", s.err)
	}
	return byTest, ""
}

// teardown ends what the run started and has not ended, before the verdict line: the scenario
// and the guard.
func (r *liveRun) teardown() {
	if r.scenario != nil {
		r.finishScenario()
	}
	if r.stopGuard != nil {
		r.stopGuard()
	}
}

// liveChild is a process the live test started, its output relayed as the test's own lines and
// its exit watched on a goroutine of its own.
type liveChild struct {
	cmd *exec.Cmd
	// group is the child leading a process group of its own, which end kills whole.
	group bool
	done  chan struct{}
	// state is the child's exit, set before done closes.
	state *os.ProcessState
}

// startLiveChild starts cmd with its stdout and stderr relayed as lines that start with name,
// each also handed to onLine when it is set. The child holds the pipe's write end alone, so Wait
// does not wait for the relay, nor for a grandchild that keeps the pipe open.
func startLiveChild(out *liveLog, name string, cmd *exec.Cmd, onLine func(string)) (*liveChild, error) {
	read, write, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	cmd.Stdout, cmd.Stderr = write, write
	err = cmd.Start()
	_ = write.Close()
	if err != nil {
		_ = read.Close()
		return nil, err
	}
	go relayLines(out, name, read, onLine)
	c := &liveChild{cmd: cmd, group: cmd.SysProcAttr != nil && cmd.SysProcAttr.Setpgid, done: make(chan struct{})}
	go func() {
		_ = cmd.Wait()
		c.state = cmd.ProcessState
		close(c.done)
	}()
	return c, nil
}

// relayLines prints each line of r as the test's own, escaped and cut to liveRelayLineBytes. A
// line longer than the scanner holds ends the relay, and the rest is read and dropped so the child
// never blocks on a full pipe.
func relayLines(out *liveLog, name string, r *os.File, onLine func(string)) {
	defer r.Close()
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		out.printf("%s: %s", name, termsafe.Escaped(line, liveRelayLineBytes))
		if onLine != nil {
			onLine(line)
		}
	}
	if err := scanner.Err(); err != nil {
		out.printf("%s: no more of its output is relayed: %v", name, err)
		_, _ = io.Copy(io.Discard, r)
	}
}

func (c *liveChild) alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// end sends SIGKILL to the child, or to its whole process group when it leads one, and answers
// whether the child has exited within liveExitBound.
func (c *liveChild) end() bool {
	if c.group {
		_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	} else if c.alive() {
		_ = c.cmd.Process.Kill()
	}
	select {
	case <-c.done:
		return true
	case <-time.After(liveExitBound):
		return false
	}
}

// guardWatch is what the test learns from the guard's own loop: each reading through the guard's
// observe hook, each kill through its Sink and, where keep is set, each line through its Logf, all
// called on that loop and read by the test's goroutine under mu. notify wakes the test at each
// kill, at each kill's fall and at each line the watch keeps.
type guardWatch struct {
	act    int
	notify chan struct{}
	// keep is whether the watch keeps every reading and every line of the guard's, which a built-in
	// scenario's verdict reads (liveScenarioEnv). It is set before the guard starts.
	keep bool

	mu sync.Mutex
	// last is the latest reading's time, and longest the longest time from one reading to the
	// next over the whole run.
	last    time.Time
	longest time.Duration
	// riseStart is the time of the first reading at or above the mark since the reading was last
	// below it: the start of the rise a kill decides on.
	riseStart time.Time
	killed    []watchedKill
	// readings and lines are the guard's readings and lines, in the order it took and wrote them,
	// where keep is set.
	readings []liveReading
	lines    []liveGuardLine
}

// watchedKill is one kill the guard reported, with the time from its rise's first reading at or
// above the mark to the kill (decision, below 0 when none was seen), and from the kill to the
// first reading that has fallen by the guard's own rule (fall, once fallen). reading is the index
// among the watch's readings of the reading the guard sent it at, its latest when its sink took the
// kill, -1 where the watch keeps none.
type watchedKill struct {
	Kill
	decision time.Duration
	fallen   bool
	fall     time.Duration
	reading  int
}

func (w *guardWatch) observe(now time.Time, reading, limit uint64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.keep {
		w.readings = append(w.readings, liveReading{at: now, reading: reading, limit: limit})
	}
	if !w.last.IsZero() {
		w.longest = max(w.longest, now.Sub(w.last))
	}
	w.last = now
	mark := share(limit, w.act)
	switch {
	case reading < mark:
		w.riseStart = time.Time{}
	case w.riseStart.IsZero():
		w.riseStart = now
	}
	for i := range w.killed {
		k := &w.killed[i]
		// The guard's own rule (fell): below the reading at the kill by any amount, or below the
		// mark.
		if !k.fallen && fell(k.ReadingBytes, reading, mark) {
			k.fallen, k.fall = true, now.Sub(k.At)
			w.poke()
		}
	}
}

func (w *guardWatch) sink(k Kill) {
	w.mu.Lock()
	defer w.mu.Unlock()
	decision := time.Duration(-1)
	if !w.riseStart.IsZero() {
		decision = k.At.Sub(w.riseStart)
	}
	w.killed = append(w.killed, watchedKill{Kill: k, decision: decision, reading: len(w.readings) - 1})
	w.poke()
}

// line keeps one of the guard's lines where the watch keeps them, with the time it came and the
// index of the guard's latest reading, the one it wrote the line at, and wakes the test.
func (w *guardWatch) line(text string) {
	if !w.keep {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, liveGuardLine{text: text, reading: len(w.readings) - 1, at: time.Now()})
	w.poke()
}

// findLine is the index among the kept lines of the first that match holds for.
func (w *guardWatch) findLine(match func(string) bool) (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.lines, func(l liveGuardLine) bool { return match(l.text) })
	return i, i >= 0
}

// kept is the readings and the lines the watch has kept so far.
func (w *guardWatch) kept() ([]liveReading, []liveGuardLine) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.readings), slices.Clone(w.lines)
}

func (w *guardWatch) poke() {
	select {
	case w.notify <- struct{}{}:
	default:
	}
}

// firstKill is the first kill the guard reported, as the watch knows it now.
func (w *guardWatch) firstKill() (watchedKill, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.killed) == 0 {
		return watchedKill{}, false
	}
	return w.killed[0], true
}

func (w *guardWatch) kills() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.killed)
}

func (w *guardWatch) longestInterval() time.Duration {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.longest
}

// await waits until done holds, d passes or ctx ends, asking done again at each kill and fall.
func (w *guardWatch) await(ctx context.Context, d time.Duration, done func() bool) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	for !done() {
		select {
		case <-w.notify:
		case <-timer.C:
			return
		case <-ctx.Done():
			return
		}
	}
}

// liveSampler prints one sample line each liveSampleEvery while the scenario runs, and keeps the
// highest sample by AnonPages and the largest rise of AnonPages from one sample to the next. Its
// fields are the sampler's goroutine's until that has stopped.
type liveSampler struct {
	out   *liveLog
	root  int
	smaps []byte
	// memfds are the memfds a sample's sizes have counted (addHeldMemfds), emptied at each
	// sample.
	memfds map[memfdID]bool

	samples     int
	last        uint64
	highest     uint64
	highestText string
	maxRise     uint64
	err         error
}

func (s *liveSampler) run(ended, stop <-chan struct{}) {
	tick := time.NewTicker(liveSampleEvery)
	defer tick.Stop()
	for {
		if err := s.take(); err != nil {
			s.err = err
			s.out.printf("sample failed reason=%v", err)
			return
		}
		select {
		case <-ended:
			return
		case <-stop:
			return
		case <-tick.C:
		}
	}
}

// take prints one sample: the pod's AnonPages, the cgroup's counter and Shmem, and the
// scenario's largest process (largest).
func (s *liveSampler) take() error {
	at := time.Now()
	anon, shmem, err := liveMeminfo()
	if err != nil {
		return err
	}
	counter, err := liveCount(filepath.Join(liveCgroup, "memory.usage_in_bytes"))
	if err != nil {
		return err
	}
	top := s.largest(shmem)
	text := fmt.Sprintf("sample anon_pages=%d counter=%d shmem=%d pid=%d anonymous=%d size=%d vm_rss=%d at=%s",
		anon, counter, shmem, top.pid, top.anonymous, top.size, top.vmRSS, liveTime(at))
	s.out.write(text)
	if s.samples > 0 && anon > s.last {
		s.maxRise = max(s.maxRise, anon-s.last)
	}
	if s.samples == 0 || anon > s.highest {
		s.highest, s.highestText = anon, text
	}
	s.last = anon
	s.samples++
	return nil
}

// highestField is the highest sample's whole line, quoted, or none before the first sample.
func (s *liveSampler) highestField() string {
	if s.samples == 0 {
		return "none"
	}
	return `"` + s.highestText + `"`
}

// liveProcess is one of the scenario's processes as a sample prints it: its smaps' Anonymous
// sum, its size by the guard's own rule (smapsSize and addHeldMemfds), and its VmRSS.
type liveProcess struct {
	pid                    int
	anonymous, size, vmRSS uint64
}

// largest is the scenario's largest process by the guard's own rule, among its root and the
// root's descendants by their PPid chain: each one's smaps size, and the memfds it holds open by
// a descriptor that none of them maps and no larger one of them holds, each at its size or shmem,
// the sample's Shmem reading, whichever is less, ranked as the guard ranks them (addHeldMemfds),
// so a process that grows a memfd it never maps shows that memfd's size up to Shmem. pid 0 when
// none could be read.
func (s *liveSampler) largest(shmem uint64) liveProcess {
	if s.memfds == nil {
		s.memfds = map[memfdID]bool{}
	}
	clear(s.memfds)
	var read []candidate
	anonymous := map[int]uint64{}
	for _, p := range liveDescendants(s.root) {
		data, err := readAll(filepath.Join(liveProc, strconv.Itoa(p.PID), "smaps"), s.smaps)
		s.smaps = data
		if err != nil {
			continue
		}
		read = append(read, candidate{Process: p, size: smapsSize(data, s.memfds)})
		anonymous[p.PID] = smapsAnonymous(data)
	}
	if len(read) == 0 {
		return liveProcess{}
	}
	addHeldMemfds(read, liveProc, memfdPrefix, s.memfds, shmem)
	top := liveProcess{pid: read[0].PID, anonymous: anonymous[read[0].PID], size: read[0].size}
	if status, err := os.ReadFile(filepath.Join(liveProc, strconv.Itoa(top.pid), "status")); err == nil {
		top.vmRSS, _ = meminfoBytes(status, "VmRSS")
	}
	return top
}

// liveDescendants is root and every process whose PPid chain leads to it, each as its stat reads
// (the root by its pid alone where its stat cannot be read).
func liveDescendants(root int) []*Process {
	procs := map[int]*Process{root: {PID: root}}
	entries, err := os.ReadDir(liveProc)
	if err != nil {
		return []*Process{procs[root]}
	}
	children := map[int][]int{}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		stat, err := os.ReadFile(filepath.Join(liveProc, entry.Name(), "stat"))
		if err != nil {
			continue
		}
		if p, err := parseStat(stat); err == nil {
			p.PID = pid
			procs[pid] = p
			children[p.PPID] = append(children[p.PPID], pid)
		}
	}
	seen := map[int]bool{root: true}
	family := []*Process{procs[root]}
	for i := 0; i < len(family); i++ {
		for _, child := range children[family[i].PID] {
			if !seen[child] {
				seen[child] = true
				family = append(family, procs[child])
			}
		}
	}
	return family
}

// smapsAnonymous is the sum of a smaps' Anonymous lines alone, which a sample prints beside the
// guard's size so a reader sees what the shared mappings and the memfds held by a descriptor
// added.
func smapsAnonymous(data []byte) uint64 {
	var sum uint64
	for line := range bytes.Lines(data) {
		if rest, ok := bytes.CutPrefix(line, []byte("Anonymous:")); ok {
			if n, ok := parseKB(rest); ok {
				sum += n
			}
		}
	}
	return sum
}

// liveMeminfo is the pod's AnonPages and Shmem from /proc/meminfo, in bytes.
func liveMeminfo() (anon, shmem uint64, err error) {
	path := filepath.Join(liveProc, "meminfo")
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, 0, err
	}
	var ok bool
	if anon, ok = meminfoBytes(data, "AnonPages"); !ok {
		return 0, 0, errors.New("no AnonPages line in " + path)
	}
	shmem, _ = meminfoBytes(data, "Shmem")
	return anon, shmem, nil
}

// liveCount is the one number the file at path holds, such as the cgroup's limit or counter.
func liveCount(path string) (uint64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	n, ok := parseCount(data)
	if !ok {
		return 0, fmt.Errorf("%s reads %q", path, bytes.TrimSpace(data))
	}
	return n, nil
}

// liveReading is one of the guard's readings as its observe hook took it: the time its clock read
// as it took it, AnonPages and the limit.
type liveReading struct {
	at             time.Time
	reading, limit uint64
}

// liveGuardLine is one of the guard's lines, with the time the watch took it and the index among
// the watch's readings of the reading the guard wrote it at, -1 before the first.
type liveGuardLine struct {
	text    string
	reading int
	at      time.Time
}

// liveGrowth is what the grower said it held after one of its steps, at the time the test read it.
type liveGrowth struct {
	at    time.Time
	bytes uint64
}

// liveCheck is one part of a built-in scenario's verdict: its name, whether it held, and what it
// read.
type liveCheck struct {
	name   string
	ok     bool
	detail string
}

// runBuiltIn runs a built-in scenario (liveScenarioEnv) once the test's own process holds its
// spared bytes: it finds the python3 its holders run, starts the processes that hold still and
// waits until each holds its bytes (startHolders), starts the guard after them, so its first reading
// reads them, waits for the guard's started line, and goes on as the scenario does (runV2, runV7).
func (r *liveRun) runBuiltIn() string {
	python, err := exec.LookPath("python3")
	if err != nil {
		return fmt.Sprintf("no python3 to run the scenario's holders with: %v", err)
	}
	r.python = python
	if reason := r.startHolders(); reason != "" {
		return reason
	}
	r.startGuard()
	if _, reason := r.awaitLine("the guard's started line", liveStartBound, func(line string) bool {
		_, ok := liveStartedAct(line)
		return ok
	}); reason != "" {
		return reason
	}
	if r.cfg.scenario == liveV2Scenario {
		return r.runV2()
	}
	return r.runV7()
}

// startHolders starts the built-in scenario's processes that the guard may end and that hold
// still, each a python3 holder (startHeld), and waits until each holds its bytes: v2's three
// holders, and after them its liveSmalls small ones, or v7's liveV7Holders holders.
func (r *liveRun) startHolders() string {
	if r.cfg.scenario != liveV2Scenario {
		return r.startBatch("holder", slices.Repeat([]int{liveV7HolderBytes}, liveV7Holders), &r.holders)
	}
	if reason := r.startBatch("holder", liveV2HolderBytes, &r.holders); reason != "" {
		return reason
	}
	return r.startBatch("small", slices.Repeat([]int{liveSmallBytes}, liveSmalls), &r.smalls)
}

// startBatch starts one holder of kind for each of sizes, all at once, keeps each one's pid in pids
// and its bytes as what it holds, and waits until each says it holds them, liveStartBound at most
// for the batch.
func (r *liveRun) startBatch(kind string, sizes []int, pids *[]int) string {
	children := make([]*liveChild, 0, len(sizes))
	readies := make([]<-chan struct{}, 0, len(sizes))
	for _, n := range sizes {
		child, ready, err := r.startHeld(kind, n)
		if err != nil {
			return fmt.Sprintf("start a %s of %d bytes: %v", kind, n, err)
		}
		pid := child.cmd.Process.Pid
		*pids = append(*pids, pid)
		r.bytes[pid] = uint64(n)
		children, readies = append(children, child), append(readies, ready)
	}
	bound := time.NewTimer(liveStartBound)
	defer bound.Stop()
	for i, ready := range readies {
		select {
		case <-ready:
		case <-children[i].done:
			return fmt.Sprintf("the %s pid=%d ended (%s) before it held its bytes", kind, children[i].cmd.Process.Pid, children[i].state)
		case <-bound.C:
			return fmt.Sprintf("the %d processes of kind %s did not all hold their bytes within %s", len(sizes), kind, liveStartBound)
		case <-r.ctx.Done():
			return liveDeadlineReason
		}
	}
	return ""
}

// startHeld starts one holder of a built-in scenario, a process the guard may end that holds n
// bytes, a python3 running liveHolderScript, takes its pid as the scenario's for the classifier as
// soon as it has started, and answers a channel closed once it says it holds them (heldLines). The
// test's cleanup kills it.
func (r *liveRun) startHeld(kind string, n int) (*liveChild, <-chan struct{}, error) {
	ready := make(chan struct{})
	var once sync.Once
	cmd := exec.Command(r.python, "-c", liveHolderScript, strconv.Itoa(n))
	onLine := r.heldLines(kind, cmd, false, func() { once.Do(func() { close(ready) }) })
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	child, err := startLiveChild(r.out, kind, cmd, onLine)
	if err != nil {
		return nil, nil, err
	}
	r.adopt(cmd.Process.Pid, kind)
	r.t.Cleanup(func() { child.end() })
	return child, ready, nil
}

// startGrower starts the built-in scenario's grower, the test binary again as a holder of no bytes
// that grows (holdMemory), as the run's scenario, in a process group of its own, with the sampler
// beside it (runScenario), so the waits for the guard's kill read its end as they read a liveRunEnv
// scenario's, and takes its pid as the scenario's for the classifier.
func (r *liveRun) startGrower() string {
	cmd := exec.Command(os.Args[0], "-test.run=^$", "-test.bench=^BenchmarkMemoryGuardLiveSandbox$", "-test.benchtime=1x")
	cmd.Env = append(os.Environ(), liveHolderEnv+"=1", liveHolderBytesEnv+"=0", liveHolderGrowEnv+"=1")
	onLine := r.heldLines("grower", cmd, true, func() {})
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if reason := r.runScenario("grower", cmd, onLine); reason != "" {
		return reason
	}
	r.adopt(cmd.Process.Pid, "grower")
	return ""
}

// heldLines is the function cmd's relay hands each line of the process's output, a built-in
// scenario's process of kind, the grower where grow is set: each line that says what the process
// holds is printed with the process's kind, pid and bytes, the grower's bytes are kept after each
// step (growth), and the first such line calls held.
func (r *liveRun) heldLines(kind string, cmd *exec.Cmd, grow bool, held func()) func(string) {
	return func(line string) {
		said, first, ok := liveHeldBytes(line)
		if !ok {
			return
		}
		if grow {
			r.mu.Lock()
			r.growth = append(r.growth, liveGrowth{at: time.Now(), bytes: said})
			r.mu.Unlock()
		}
		// The relay starts once cmd has started, so its Process is set.
		r.out.printf("process kind=%s pid=%d bytes=%d", kind, cmd.Process.Pid, said)
		if first {
			held()
		}
	}
}

// liveHeldBytes is the bytes a holder's line says it holds: its first, `held bytes=…`, or a
// grower's after a step, `grew bytes=…`; ok is false for any other line.
func liveHeldBytes(line string) (n uint64, first, ok bool) {
	text, first := strings.CutPrefix(line, "held bytes=")
	if !first {
		if text, ok = strings.CutPrefix(line, "grew bytes="); !ok {
			return 0, false, false
		}
	}
	n, err := strconv.ParseUint(text, 10, 64)
	return n, first, err == nil
}

// adopt takes pid as one of the built-in scenario's processes, of kind, for the classifier.
func (r *liveRun) adopt(pid int, kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ours[pid] = kind
}

// classify is the built-in scenarios' classifier: the test's own process protected and of
// liveRole, and each process the scenario started of liveRole and not protected, so each processes
// line names the spared process with its role and sums that role over the scenario's processes.
// Every other process, the go command that runs the test among them, is of no role and not
// protected, as the guard reads any process no classifier knows. A pid the scenario's process held
// keeps the role after that process has gone, which no scenario reads: each holder lives to the
// test's end, and the grower's end is the scenario's.
func (r *liveRun) classify(*Table) map[int]Class {
	r.mu.Lock()
	defer r.mu.Unlock()
	classes := make(map[int]Class, len(r.ours)+1)
	for pid := range r.ours {
		classes[pid] = Class{Role: liveRole}
	}
	classes[os.Getpid()] = Class{Role: liveRole, Protected: true}
	return classes
}

// awaitLine waits for a line of the guard's that match holds for, and answers its index among the
// watch's lines, or why none came: bound passed, the guard turned off, or the test's deadline.
func (r *liveRun) awaitLine(what string, bound time.Duration, match func(string) bool) (int, string) {
	timer := time.NewTimer(bound)
	defer timer.Stop()
	for {
		if i, ok := r.watch.findLine(match); ok {
			return i, ""
		}
		if r.guard.isDead() {
			return -1, liveGuardOffReason
		}
		select {
		case <-r.watch.notify:
		case <-timer.C:
			return -1, fmt.Sprintf("%s did not come within %s", what, bound)
		case <-r.ctx.Done():
			return -1, liveDeadlineReason
		}
	}
}

// awaitGrowerEnd waits for the grower to exit where k, the guard's first kill, ended it, then ends
// what of the scenario is left, which stops the sampler and prints the end line (finishScenario).
func (r *liveRun) awaitGrowerEnd(k watchedKill) string {
	if k.PID == r.scenario.cmd.Process.Pid {
		select {
		case <-r.scenario.done:
		case <-time.After(liveExitBound):
		case <-r.ctx.Done():
			return liveDeadlineReason
		}
	}
	_, reason := r.finishScenario()
	return reason
}

// runV2 runs v2 once its holders hold and the guard has started (runBuiltIn): it starts the
// grower, waits for the guard's first kill, the grower's end and the processes line of the first
// kill, stops the guard, so the line of a scan that ended after its last reading is written too
// (Guard.Run), and judges every line the guard wrote (liveJudgeV2). A run without that processes
// line, as main's package writes none, is judged all the same, and fails by name.
func (r *liveRun) runV2() string {
	if reason := r.startGrower(); reason != "" {
		return reason
	}
	k, reason := r.awaitFirstKill()
	if reason != "" {
		return reason
	}
	if reason := r.awaitGrowerEnd(k); reason != "" {
		return reason
	}
	if _, reason := r.awaitLine("the processes line of the first kill", liveKillLineBound, func(line string) bool {
		return strings.HasPrefix(line, liveProcessesPrefix+"trigger="+liveTriggerKill+" ")
	}); reason == liveDeadlineReason {
		return reason
	}
	r.stopGuard()
	k, _ = r.watch.firstKill()
	readings, lines := r.watch.kept()
	r.mu.Lock()
	growth := slices.Clone(r.growth)
	r.mu.Unlock()
	act := liveIssueActDefault
	if r.cfg.wire != nil {
		act = r.cfg.wire.ActPercent
	}
	return r.judge(liveJudgeV2(liveV2Run{
		limit: r.limit, act: act, interval: r.cfg.settings.Interval, self: os.Getpid(),
		holders: r.holders, smalls: r.smalls, grower: r.scenario.cmd.Process.Pid, bytes: r.bytes, growth: growth,
		live: 2 + len(r.holders) + len(r.smalls), readings: readings, lines: lines, kill: k,
	}))
}

// runV7 runs v7 once its holders hold and the guard has started (runBuiltIn): it waits for the
// guard to give the rise up with nothing to end, which it does at its first reading, with the
// spared bytes held at or above the mark; then it starts the grower, waits for the guard's first
// kill and the grower's end, stops the guard, and judges the kill (liveJudgeV7).
func (r *liveRun) runV7() string {
	if _, reason := r.awaitLine("the guard's stopped line of reason "+reasonNothingToEnd, r.cfg.bound, liveStoppedNothingToEnd); reason != "" {
		return reason
	}
	if reason := r.startGrower(); reason != "" {
		return reason
	}
	k, reason := r.awaitFirstKill()
	if reason != "" {
		return reason
	}
	if reason := r.awaitGrowerEnd(k); reason != "" {
		return reason
	}
	r.stopGuard()
	k, _ = r.watch.firstKill()
	readings, lines := r.watch.kept()
	return r.judge(liveJudgeV7(liveV7Run{limit: r.limit, grower: r.scenario.cmd.Process.Pid, readings: readings, lines: lines, kill: k}))
}

// judge prints each check of a built-in scenario's verdict on a line of its own, keeps the names of
// the ones that passed for the verdict line, and answers why the run fails, or "" where every
// check passed (liveVerdict).
func (r *liveRun) judge(checks []liveCheck) string {
	for _, c := range checks {
		result := "fail"
		if c.ok {
			result = "pass"
		}
		r.out.printf("check %s=%s %s", c.name, result, c.detail)
	}
	pass, fail := liveVerdict(checks)
	r.checks = pass
	return fail
}

// liveVerdict is a built-in scenario's verdict from its checks: where each held, pass is
// `checks=` and their names and fail is ""; else fail is every check that did not hold, each with
// what it read, then the names of the ones that held.
func liveVerdict(checks []liveCheck) (pass, fail string) {
	var passed, failed []string
	for _, c := range checks {
		if c.ok {
			passed = append(passed, c.name)
		} else {
			failed = append(failed, c.name+" ("+c.detail+")")
		}
	}
	if len(failed) == 0 {
		return "checks=" + strings.Join(passed, ","), ""
	}
	return "", "failed checks: " + strings.Join(failed, "; ") + "; passed checks: " + cmp.Or(strings.Join(passed, ","), "none")
}

// liveV2Run is what v2's verdict reads (liveJudgeV2): the limit, the act share the verdict holds
// the guard to and the guard's interval; the test's own pid, the holders', the small ones' and the
// grower's, with the bytes each but the grower said it holds, and the grower's after each of its
// steps; how many processes are of liveRole; and the guard's readings, lines and first kill.
type liveV2Run struct {
	limit    uint64
	act      int
	interval time.Duration
	self     int
	holders  []int
	smalls   []int
	grower   int
	bytes    map[int]uint64
	growth   []liveGrowth
	live     int
	readings []liveReading
	lines    []liveGuardLine
	kill     watchedKill
}

// liveParsed is one processes line of a run, read back, with its index among the run's lines.
type liveParsed struct {
	liveProcessesLine
	line int
}

// liveJudgeV2 is v2's verdict, one check for each part of v2, each failing by name with what it
// read, so a run of main's package, which writes no processes line and kills at its own mark of
// 85%, fails each part it misses:
//   - started_act_percent: the guard's started line gives the act share v2 holds it to (75);
//   - first_kill_reading: the first kill came at a reading from that share of the limit to 108 MB
//     above it;
//   - first_kill_time: within one of the guard's intervals of its first reading at or above its
//     mark, by the Observe seam (guardWatch);
//   - first_kill_ended_grower: the first kill's ended line names the grower;
//   - no_restart: the container did not restart, since the test is alive to judge;
//   - processes_lines_read: every processes line reads back;
//   - band_first: the first line of trigger band started at the first reading of the stay, at or
//     above 65% of the limit, in which the first kill came;
//   - band_apart: the band lines' scans started 10 s or more apart;
//   - kill_line: a line of trigger kill comes after the first kill's ended line;
//   - band_names: each band line names the spared process with its role, the three holders and the
//     grower;
//   - kill_names: the kill line names the spared process with its role and the three holders;
//   - sizes: each of those lines gives each of those processes a size within 5% of the bytes it
//     said it holds, the grower's between what it held at the scan's start and at the line;
//   - small_rest: each of those lines names none of the small ones, and its rest holds their count
//     and their bytes;
//   - role_sums: in each of those lines each role's sums, and no role's, are those of its
//     processes named and in the rest (liveRoleSums).
func liveJudgeV2(v liveV2Run) []liveCheck {
	var checks []liveCheck
	check := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, liveCheck{name: name, ok: ok, detail: fmt.Sprintf(format, args...)})
	}
	act, ended, endedAt := -1, liveEnded{}, -1
	var band, kills []liveParsed
	var unread []string
	for i, l := range v.lines {
		if a, ok := liveStartedAct(l.text); ok && act < 0 {
			act = a
		}
		if e, ok := liveParseEnded(l.text); ok && endedAt < 0 {
			ended, endedAt = e, i
		}
		switch p, ok, err := liveParseProcesses(l.text); {
		case !ok:
		case err != nil:
			unread = append(unread, fmt.Sprintf("line %d: %v", i, err))
		case p.trigger == liveTriggerBand:
			band = append(band, liveParsed{p, i})
		case p.trigger == liveTriggerKill:
			kills = append(kills, liveParsed{p, i})
		}
	}
	k := v.kill
	mark := share(v.limit, v.act)
	check("started_act_percent", act == v.act, "act_percent=%d want=%d", act, v.act)
	check("first_kill_reading", k.ReadingBytes >= mark && k.ReadingBytes <= mark+liveKillSlack,
		"reading=%d share=%.2f%% want=%d..%d", k.ReadingBytes, livePercent(k.ReadingBytes, v.limit), mark, mark+liveKillSlack)
	check("first_kill_time", k.decision >= 0 && k.decision <= v.interval,
		"decision_ms=%s interval_ms=%s", liveMS(k.decision), liveMS(v.interval))
	check("first_kill_ended_grower", endedAt >= 0 && ended.pid == v.grower && k.PID == v.grower,
		"ended_pid=%d ended_rule=%s kill_pid=%d grower=%d", ended.pid, cmp.Or(ended.rule, "none"), k.PID, v.grower)
	check("no_restart", true, "the test process is alive to write this verdict")
	check("processes_lines_read", len(unread) == 0, "unreadable=%d %s", len(unread), strings.Join(unread, "; "))

	bandStarts := bandStart(v.limit, v.act)
	stay := -1
	if k.reading >= 0 && k.reading < len(v.readings) && v.readings[k.reading].reading >= bandStarts {
		stay = k.reading
		for stay > 0 && v.readings[stay-1].reading >= bandStarts {
			stay--
		}
	}
	switch {
	case len(band) == 0:
		check("band_first", false, "no processes line of trigger=%s", liveTriggerBand)
	case stay < 0:
		check("band_first", false, "no reading of the guard's at the first kill at or above the band's start %d", bandStarts)
	default:
		first := band[0]
		check("band_first", slices.Contains(liveStartsOf(v.readings, first.liveProcessesLine), stay),
			"stay_first_reading=%d stay_first_at=%s band_reading=%d band_at=%s band_left_out=%d",
			v.readings[stay].reading, liveTime(v.readings[stay].at), first.reading, first.at.Format(time.RFC3339), first.leftOut)
	}
	apart, gaps := len(band) > 0, []string{}
	for i := 1; i < len(band); i++ {
		before, after := liveStartsOf(v.readings, band[i-1].liveProcessesLine), liveStartsOf(v.readings, band[i].liveProcessesLine)
		if len(before) == 0 || len(after) == 0 {
			apart = false
			gaps = append(gaps, "unknown")
			continue
		}
		// The least the gap can be: from the latest reading the earlier scan may have started at to
		// the earliest the later one may have.
		gap := v.readings[after[0]].at.Sub(v.readings[before[len(before)-1]].at)
		gaps = append(gaps, liveMS(gap))
		apart = apart && gap >= liveBandEvery
	}
	check("band_apart", apart, "band_lines=%d gaps_ms=[%s] want_ms=%s", len(band), strings.Join(gaps, ","), liveMS(liveBandEvery))
	killAt := slices.IndexFunc(kills, func(p liveParsed) bool { return endedAt >= 0 && p.line > endedAt })
	check("kill_line", killAt >= 0, "kill_lines=%d first_ended_line=%d", len(kills), endedAt)

	judged := slices.Clone(band)
	if killAt >= 0 {
		judged = append(judged, kills[killAt])
	}
	var bandNames, killNames, sizes, rests, sums []string
	var smallBytes uint64
	for _, pid := range v.smalls {
		smallBytes += v.bytes[pid]
	}
	for _, p := range judged {
		where := fmt.Sprintf("%s line %d", p.trigger, p.line)
		named := make(map[int]liveListed, len(p.processes))
		for _, e := range p.processes {
			named[e.PID] = e
		}
		want := append([]int{v.self}, v.holders...)
		if p.trigger == liveTriggerBand {
			want = append(want, v.grower)
		}
		missing := &bandNames
		if p.trigger == liveTriggerKill {
			missing = &killNames
		}
		for _, pid := range want {
			if _, ok := named[pid]; !ok {
				*missing = append(*missing, fmt.Sprintf("%s names no pid %d", where, pid))
			}
		}
		if e, ok := named[v.self]; ok && (e.Role == nil || *e.Role != liveRole) {
			*missing = append(*missing, fmt.Sprintf("%s names the spared pid %d with no role %s", where, v.self, liveRole))
		}
		for _, pid := range append([]int{v.self}, v.holders...) {
			if e, ok := named[pid]; ok && !liveWithin(e.Size, v.bytes[pid], v.bytes[pid]) {
				sizes = append(sizes, fmt.Sprintf("%s pid %d size %d said %d", where, pid, e.Size, v.bytes[pid]))
			}
		}
		if e, ok := named[v.grower]; ok && p.trigger == liveTriggerBand {
			started := p.at
			if starts := liveStartsOf(v.readings, p.liveProcessesLine); len(starts) > 0 {
				started = v.readings[starts[0]].at
			}
			low, high := liveGrowthAt(v.growth, started), liveGrowthAt(v.growth, v.lines[p.line].at)
			if !liveWithin(e.Size, low, high) {
				sizes = append(sizes, fmt.Sprintf("%s grower pid %d size %d said %d..%d", where, v.grower, e.Size, low, high))
			}
		}
		for _, pid := range v.smalls {
			if _, ok := named[pid]; ok {
				rests = append(rests, fmt.Sprintf("%s names the small pid %d", where, pid))
			}
		}
		if p.restCount < len(v.smalls) || p.restBytes*100 < smallBytes*(100-liveSizePercent) {
			rests = append(rests, fmt.Sprintf("%s rest_count=%d rest_bytes=%d, want at least %d small ones of %d bytes", where, p.restCount, p.restBytes, len(v.smalls), smallBytes))
		}
		for _, problem := range liveRoleSums(p.liveProcessesLine, v.live) {
			sums = append(sums, where+" "+problem)
		}
	}
	none := "no band or kill processes line to read"
	judgedAny := func(problems []string) (bool, string) {
		if len(judged) == 0 {
			return false, none
		}
		return len(problems) == 0, fmt.Sprintf("lines=%d problems=[%s]", len(judged), strings.Join(problems, "; "))
	}
	ok, detail := len(band) > 0 && len(bandNames) == 0, fmt.Sprintf("band_lines=%d problems=[%s]", len(band), strings.Join(bandNames, "; "))
	check("band_names", ok, "%s", detail)
	ok, detail = killAt >= 0 && len(killNames) == 0, fmt.Sprintf("kill_line=%t problems=[%s]", killAt >= 0, strings.Join(killNames, "; "))
	check("kill_names", ok, "%s", detail)
	ok, detail = judgedAny(sizes)
	check("sizes", ok, "%s", detail)
	ok, detail = judgedAny(rests)
	check("small_rest", ok, "%s", detail)
	ok, detail = judgedAny(sums)
	check("role_sums", ok, "%s", detail)
	return checks
}

// liveRoleSums is what does not add up in p's sums: each role's count and bytes, and no role's,
// must hold those of the processes p names of it, and what is left of them together must be p's
// rest; and liveRole's count must be live, the processes of that role the run started and the
// test's own, less those the scan could not read, and less one more in a line of trigger kill,
// whose scan may come after the grower the kill ended has gone.
func liveRoleSums(p liveProcessesLine, live int) []string {
	named := map[string]liveTotal{}
	var namedNone liveTotal
	for _, e := range p.processes {
		if e.Role == nil {
			namedNone.Count, namedNone.Bytes = namedNone.Count+1, namedNone.Bytes+e.Size
			continue
		}
		t := named[*e.Role]
		t.Count, t.Bytes = t.Count+1, t.Bytes+e.Size
		named[*e.Role] = t
	}
	var problems []string
	restCount, restBytes := 0, uint64(0)
	left := func(what string, total, of liveTotal) {
		if total.Count < of.Count || total.Bytes < of.Bytes {
			problems = append(problems, fmt.Sprintf("%s's total %d of %d bytes is below its named %d of %d", what, total.Count, total.Bytes, of.Count, of.Bytes))
			return
		}
		restCount += total.Count - of.Count
		restBytes += total.Bytes - of.Bytes
	}
	for _, role := range slices.Sorted(maps.Keys(p.roles)) {
		left("role "+role, p.roles[role], named[role])
	}
	for _, role := range slices.Sorted(maps.Keys(named)) {
		if _, ok := p.roles[role]; !ok {
			problems = append(problems, fmt.Sprintf("role %s is named and has no total", role))
		}
	}
	left("no role", p.noRole, namedNone)
	if restCount != p.restCount || restBytes != p.restBytes {
		problems = append(problems, fmt.Sprintf("the totals less the named leave %d of %d bytes, the rest is %d of %d", restCount, restBytes, p.restCount, p.restBytes))
	}
	low := live - p.unread
	if p.trigger == liveTriggerKill {
		low--
	}
	if got := p.roles[liveRole].Count; got < low || got > live {
		problems = append(problems, fmt.Sprintf("role %s counts %d, want %d..%d", liveRole, got, low, live))
	}
	return problems
}

// liveV7Run is what v7's verdict reads (liveJudgeV7): the limit, the grower's pid, and the guard's
// readings, lines and first kill.
type liveV7Run struct {
	limit    uint64
	grower   int
	readings []liveReading
	lines    []liveGuardLine
	kill     watchedKill
}

// liveJudgeV7 is v7's verdict, one check for each part of v7:
//   - gave_up_nothing_to_end: the guard gave the rise up with nothing to end before the grower
//     started, which the run waited for;
//   - since_stop_kill: the guard's first kill is the grower's, and its ended line names the
//     since-stop rule;
//   - since_stop_reading: it came at a reading no more than 1% of the limit plus one interval's
//     growth above the lowest reading since the give-up, the last stopped line before the kill's
//     ended line, whatever its reason, since each give-up starts the lowest again;
//     one interval's growth is the grower's step, or the largest rise between two of the guard's
//     readings from the give-up to the kill where that is more;
//   - no_restart: the container did not restart, since the test is alive to judge.
func liveJudgeV7(v liveV7Run) []liveCheck {
	var checks []liveCheck
	check := func(name string, ok bool, format string, args ...any) {
		checks = append(checks, liveCheck{name: name, ok: ok, detail: fmt.Sprintf(format, args...)})
	}
	k := v.kill
	ended, endedAt := liveEnded{}, -1
	for i, l := range v.lines {
		if e, ok := liveParseEnded(l.text); ok {
			ended, endedAt = e, i
			break
		}
	}
	gaveUp, nothingToEnd := -1, false
	for i := 0; i < len(v.lines) && (endedAt < 0 || i < endedAt); i++ {
		if liveIsStopped(v.lines[i].text) {
			gaveUp = i
		}
		nothingToEnd = nothingToEnd || liveStoppedNothingToEnd(v.lines[i].text)
	}
	check("gave_up_nothing_to_end", nothingToEnd, "stopped_line_of_reason=%q seen=%t", reasonNothingToEnd, nothingToEnd)
	check("since_stop_kill", endedAt >= 0 && ended.pid == v.grower && k.PID == v.grower && ended.rule == liveRuleSinceStop,
		"ended_pid=%d ended_rule=%s kill_pid=%d grower=%d want_rule=%s", ended.pid, cmp.Or(ended.rule, "none"), k.PID, v.grower, liveRuleSinceStop)
	from, to := -1, k.reading
	if gaveUp >= 0 {
		from = v.lines[gaveUp].reading
	}
	if from < 0 || to < from || to >= len(v.readings) {
		check("since_stop_reading", false, "no readings from the give-up (line %d, reading %d) to the kill (reading %d)", gaveUp, from, to)
	} else {
		lowest, rise := v.readings[from].reading, uint64(0)
		for i := from; i <= to; i++ {
			lowest = min(lowest, v.readings[i].reading)
			if i > from && v.readings[i].reading > v.readings[i-1].reading {
				rise = max(rise, v.readings[i].reading-v.readings[i-1].reading)
			}
		}
		step, growth := v.limit/100, max(uint64(liveGrowStep), rise)
		bound := lowest + step + growth
		check("since_stop_reading", k.ReadingBytes <= bound,
			"reading=%d lowest_since_give_up=%d step=%d interval_growth=%d largest_rise=%d bound=%d",
			k.ReadingBytes, lowest, step, growth, rise, bound)
	}
	check("no_restart", true, "the test process is alive to write this verdict")
	return checks
}

// liveStartedAct is the act share the guard's started line gives, read by the guard's own format
// (startedLine), and false for any other line.
func liveStartedAct(line string) (int, bool) {
	var act, floor int
	var wait, interval string
	var limit, reading uint64
	_, err := fmt.Sscanf(line, startedLine, &act, &floor, &wait, &interval, &limit, &reading)
	return act, err == nil
}

// liveEnded is what the guard's ended line says of the process it ended: its pid, its role, the
// rule that put it first, its size and the reading the kill was sent at.
type liveEnded struct {
	pid           int
	role, rule    string
	size, reading uint64
}

// liveParseEnded reads the guard's ended line (endedLine), and is false for any other line. It
// reads only the fields before `executable="`: the executable comes last and quoted, and its name
// may hold any text, a `rule=` among it.
func liveParseEnded(line string) (liveEnded, bool) {
	rest, ok := strings.CutPrefix(line, linePrefix+"ended ")
	if !ok {
		return liveEnded{}, false
	}
	rest, _, _ = strings.Cut(rest, ` executable="`)
	var e liveEnded
	for _, field := range strings.Fields(rest) {
		key, value, _ := strings.Cut(field, "=")
		switch key {
		case "pid":
			e.pid, _ = strconv.Atoi(value)
		case "role":
			e.role = value
		case "rule":
			e.rule = value
		case "size":
			e.size, _ = strconv.ParseUint(value, 10, 64)
		case "reading":
			e.reading, _ = strconv.ParseUint(value, 10, 64)
		}
	}
	return e, e.pid != 0
}

// liveIsStopped is whether line is a stopped line of the guard's, of any reason (stoppedLine), and
// liveStoppedNothingToEnd whether it is one of reason nothing to end (reasonNothingToEnd).
func liveIsStopped(line string) bool {
	return strings.HasPrefix(line, linePrefix+"stopped for this rise reason=")
}

func liveStoppedNothingToEnd(line string) bool {
	return strings.HasPrefix(line, linePrefix+"stopped for this rise reason="+reasonNothingToEnd+" reading=")
}

// liveProcessesLine is one processes line of the guard's as liveParseProcesses reads it back: its
// trigger, the time and the reading its scan started at, the limit, how many
// processes it names, its rest's count and bytes, its unread and left_out, and its three JSON
// fields.
type liveProcessesLine struct {
	trigger   string
	at        time.Time
	reading   uint64
	limit     uint64
	named     int
	restCount int
	restBytes uint64
	unread    int
	leftOut   int
	noRole    liveTotal
	roles     map[string]liveTotal
	processes []liveListed
}

// liveTotal is the count and the bytes of the processes of a role, or of no role, that a processes
// line sums.
type liveTotal struct {
	Count int    `json:"count"`
	Bytes uint64 `json:"bytes"`
}

// liveListed is one process a processes line names: Role nil for a process of no role, which the
// line writes null.
type liveListed struct {
	PID        int     `json:"pid"`
	Role       *string `json:"role"`
	Size       uint64  `json:"size"`
	Executable string  `json:"executable"`
}

// liveParseProcesses reads back one of the guard's processes lines; ok is false for any other line,
// and err says what of one does not read. The fields up to left_out are `key=value` words; the
// three after them are each one JSON value, no_role and roles objects and processes the list, which
// runs to the line's end, so a name's quotes, spaces and ` roles=` read back as they are.
func liveParseProcesses(line string) (p liveProcessesLine, ok bool, err error) {
	rest, ok := strings.CutPrefix(line, liveProcessesPrefix)
	if !ok {
		return p, false, nil
	}
	words, tail, found := strings.Cut(rest, " no_role=")
	if !found {
		return p, true, errors.New("no no_role field")
	}
	for _, field := range strings.Fields(words) {
		key, value, _ := strings.Cut(field, "=")
		var err error
		switch key {
		case "trigger":
			p.trigger = value
		case "at":
			p.at, err = time.Parse(time.RFC3339, value)
		case "reading":
			p.reading, err = strconv.ParseUint(value, 10, 64)
		case "limit":
			p.limit, err = strconv.ParseUint(value, 10, 64)
		case "named":
			p.named, err = strconv.Atoi(value)
		case "rest_count":
			p.restCount, err = strconv.Atoi(value)
		case "rest_bytes":
			p.restBytes, err = strconv.ParseUint(value, 10, 64)
		case "unread":
			p.unread, err = strconv.Atoi(value)
		case "left_out":
			p.leftOut, err = strconv.Atoi(value)
		}
		if err != nil {
			return p, true, fmt.Errorf("%s: %w", key, err)
		}
	}
	for _, field := range []struct {
		before string
		into   any
	}{{"", &p.noRole}, {" roles=", &p.roles}, {" processes=", &p.processes}} {
		var cut bool
		if tail, cut = strings.CutPrefix(tail, field.before); !cut {
			return p, true, fmt.Errorf("no %q after the field before it", strings.TrimSpace(field.before))
		}
		dec := json.NewDecoder(strings.NewReader(tail))
		if err := dec.Decode(field.into); err != nil {
			return p, true, fmt.Errorf("%q: %w", strings.TrimSpace(cmp.Or(field.before, "no_role=")), err)
		}
		tail = tail[dec.InputOffset():]
	}
	switch {
	case tail != "":
		return p, true, fmt.Errorf("%q after the processes list", tail)
	case p.named != len(p.processes):
		return p, true, fmt.Errorf("named=%d and the list names %d", p.named, len(p.processes))
	}
	return p, true, nil
}

// liveStartsOf is the index of each of readings that p's scan may have started at: of p's reading,
// in bytes, and taken in the second p's at names, since a processes line writes its start to the
// second (stamp).
func liveStartsOf(readings []liveReading, p liveProcessesLine) []int {
	var starts []int
	for i, r := range readings {
		if r.reading == p.reading && r.at.Truncate(time.Second).Equal(p.at) {
			starts = append(starts, i)
		}
	}
	return starts
}

// liveGrowthAt is what the grower last said it held at or before t, 0 before it said anything.
func liveGrowthAt(growth []liveGrowth, t time.Time) uint64 {
	var n uint64
	for _, g := range growth {
		if g.at.After(t) {
			break
		}
		n = g.bytes
	}
	return n
}

// liveWithin is whether size is within liveSizePercent of low below and of high above.
func liveWithin(size, low, high uint64) bool {
	return size*100 >= low*(100-liveSizePercent) && size*100 <= high*(100+liveSizePercent)
}

func livePercent(n, limit uint64) float64 { return 100 * float64(n) / float64(limit) }

// liveSetBool sets the bool field name of the struct v points to, and answers whether the struct
// has such a field. The built-in scenarios set the guard's Config.IssuePod through it by name
// (startGuard): v2's and v7's negative controls build this file in main's package, whose Config has
// no such field, so the file cannot name it, and there it sets nothing and answers false.
func liveSetBool(v any, name string, to bool) bool {
	field := reflect.ValueOf(v).Elem().FieldByName(name)
	if !field.IsValid() || field.Kind() != reflect.Bool || !field.CanSet() {
		return false
	}
	field.SetBool(to)
	return true
}
