//go:build linux

package memoryguard

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	liveEnv            = "LEGION_MEMORY_GUARD_LIVE"
	liveGuardEnv       = "LEGION_MEMORY_GUARD_LIVE_GUARD"
	liveSettingsEnv    = "LEGION_MEMORY_GUARD_LIVE_SETTINGS"
	liveRunEnv         = "LEGION_MEMORY_GUARD_LIVE_RUN"
	liveExpectEnv      = "LEGION_MEMORY_GUARD_LIVE_EXPECT"
	liveSecondsEnv     = "LEGION_MEMORY_GUARD_LIVE_SECONDS"
	liveCPUSecondsEnv  = "LEGION_MEMORY_GUARD_LIVE_CPU_SECONDS"
	liveScenarioEnv    = "LEGION_MEMORY_GUARD_LIVE_SCENARIO"
	liveSparedBytesEnv = "LEGION_MEMORY_GUARD_LIVE_SPARED_BYTES"
	liveIssuePodEnv    = "LEGION_MEMORY_GUARD_LIVE_ISSUE_POD"
	liveHolderEnv      = "LEGION_MEMORY_GUARD_LIVE_HOLDER"
	liveHolderBytesEnv = "LEGION_MEMORY_GUARD_LIVE_HOLDER_BYTES"
	liveHolderGrowEnv  = "LEGION_MEMORY_GUARD_LIVE_HOLDER_GROW"
)

const (
	liveProc              = "/proc"
	liveCgroup            = "/sys/fs/cgroup/memory"
	liveHolderBytes       = 256 << 20
	liveIdleSleeps        = 50
	liveSampleEvery       = 100 * time.Millisecond
	liveSecondsDefault    = 120
	liveCPUSecondsDefault = 60
	liveStartBound        = time.Minute
	liveExitBound         = time.Minute
	liveReportGrace       = 5 * time.Second
	liveFallBound         = shimwire.MemoryGuardWaitMax * time.Second
	liveDeadlineMargin    = 15 * time.Second
	liveRelayLineBytes    = 1024
	liveStamp             = "2006-01-02T15:04:05.000Z07:00"

	liveDeadlineReason = "the test binary's deadline came first: run with a longer -timeout"
	liveGuardOffReason = "the guard turned off for good; its off line says why"
)

const (
	liveV2Scenario      = "v2-processes"
	liveV7Scenario      = "v7-after-stop"
	liveRole            = "live"
	liveIssueActDefault = 75
	liveSmalls          = 100
	liveSmallBytes      = 2 << 20
	liveGrowStep        = 64 << 20
	liveGrowEvery       = 250 * time.Millisecond
	liveKillSlack       = 108_000_000
	liveSizePercent     = 5
	liveV7SparedPercent = 77
	liveV7Holders       = 2
	liveV7HolderBytes   = 50 << 20
	liveKillLineBound   = 30 * time.Second
	liveProcessesPrefix = linePrefix + "processes "
	liveTriggerBand     = "band"
	liveTriggerKill     = "kill"
	liveRuleSinceStop   = "since-stop"
	liveBandEvery       = 10 * time.Second
)

var liveV2HolderBytes = []int{200 << 20, 400 << 20, 800 << 20}

const liveHolderScript = `import mmap, sys, time
n = int(sys.argv[1])
m = mmap.mmap(-1, n, flags=mmap.MAP_PRIVATE)
for o in range(0, n, mmap.PAGESIZE):
    m[o] = 1
print("held bytes=%d" % n, flush=True)
while True:
    time.sleep(3600)
`

// TestMemoryGuardLiveSandbox runs the real guard, with the pidfd kill and the wall clock, on this
// machine's own /proc and memory cgroup, against one scenario: liveRunEnv's, or a built-in one
// (liveScenarioEnv). INFRA-3557's Jobs run it in gVisor pods of each size, and its lines are the
// record the act share's default is set from; builds Jobs run the built-in scenarios at a pull
// request's head and, as their negative controls, in main's package with this file copied in,
// which is why the file names nothing main's package lacks (liveSetBool, liveIssueActDefault). In a
// scenario of liveRunEnv's the guard has no classifier, so it protects the test process alone, as
// the launcher protects itself; a built-in scenario's classifier protects the test process too, and
// gives it and the scenario's processes a role (classify).
//
// Every line goes straight to stdout, one write each and none buffered, starts `live: ` and ends
// with its time (`at=`), so a pod the kernel ends keeps every line written before the end. The
// last line is `live: verdict PASS` or `live: verdict FAIL reason=…`, except in a run the kernel
// ends, which is what the guard off is expected to end in. A built-in scenario prints each check of
// its verdict on a `live: check` line before it, and its verdict line names them: `live: verdict
// PASS checks=…`, or `live: verdict FAIL reason=failed checks: …`, each failed check with what it
// read, then the ones that passed.
func TestMemoryGuardLiveSandbox(t *testing.T) {
	if os.Getenv(liveHolderEnv) == "1" {
		holdMemory()
	}
	if os.Getenv(liveEnv) != "1" {
		t.Skip("the live test runs only where " + liveEnv + "=1: it drives the guard on this machine's own memory")
	}
	out := &liveLog{}
	r := &liveRun{t: t, out: out}
	if reason := r.run(); reason != "" {
		out.printf("verdict FAIL reason=%s", reason)
		t.Fatal(reason)
	}
	if r.checks != "" {
		out.printf("verdict PASS %s", r.checks)
		return
	}
	out.printf("verdict PASS")
}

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

type liveConfig struct {
	guardOn   bool
	settings  Settings
	wire      *shimwire.LauncherMemoryGuard
	run       string
	expect    string
	bound     time.Duration
	cpuWindow time.Duration
	scenario  string
	spared    uint64
	issuePod  bool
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

type liveLog struct{ mu sync.Mutex }

func (l *liveLog) printf(format string, args ...any) {
	l.write(fmt.Sprintf(format, args...) + " at=" + liveTime(time.Now()))
}

func (l *liveLog) write(text string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = os.Stdout.WriteString("live: " + text + "\n")
}

func liveTime(t time.Time) string { return t.UTC().Format(liveStamp) }

func liveMS(d time.Duration) string {
	if d < 0 {
		return "none"
	}
	return strconv.FormatFloat(float64(d)/float64(time.Millisecond), 'f', 1, 64)
}

type liveRun struct {
	t      *testing.T
	out    *liveLog
	cfg    liveConfig
	ctx    context.Context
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

	holders, smalls []int
	bytes           map[int]uint64
	mu              sync.Mutex
	ours            map[int]string
	growth          []liveGrowth
	checks          string
}

func (r *liveRun) run() string {
	cfg, err := readLiveConfig()
	if err != nil {
		return err.Error()
	}
	r.cfg = cfg
	ctx, cancel := liveDeadline(r.t)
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

func liveDeadline(t *testing.T) (context.Context, context.CancelFunc) {
	if deadline, ok := t.Deadline(); ok {
		return context.WithDeadline(context.Background(), deadline.Add(-liveDeadlineMargin))
	}
	return context.WithCancel(context.Background())
}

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

func (r *liveRun) startHelpers() string {
	ready := make(chan struct{})
	var once sync.Once
	cmd := exec.Command(os.Args[0], "-test.run=^TestMemoryGuardLiveSandbox$")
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
	stopped := false
	r.stopGuard = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		testwait.Receive(r.t, "the guard's Run to return after its context ended", done)
	}
}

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

func liveCPU() (user, sys time.Duration, err error) {
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		return 0, 0, err
	}
	return time.Duration(usage.Utime.Nano()), time.Duration(usage.Stime.Nano()), nil
}

func (r *liveRun) startScenario() string {
	cmd := exec.Command("/bin/sh", "-c", r.cfg.run)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	return r.runScenario("scenario", cmd, nil)
}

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

func liveSIGKILL(state *os.ProcessState) bool {
	status, ok := state.Sys().(syscall.WaitStatus)
	return ok && status.Signaled() && status.Signal() == syscall.SIGKILL
}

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

func (r *liveRun) teardown() {
	if r.scenario != nil {
		r.finishScenario()
	}
	if r.stopGuard != nil {
		r.stopGuard()
	}
}

type liveChild struct {
	cmd   *exec.Cmd
	group bool
	done  chan struct{}
	state *os.ProcessState
}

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

type guardWatch struct {
	act    int
	notify chan struct{}
	keep   bool

	mu        sync.Mutex
	last      time.Time
	longest   time.Duration
	riseStart time.Time
	killed    []watchedKill
	readings  []liveReading
	lines     []liveGuardLine
}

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

func (w *guardWatch) line(text string) {
	if !w.keep {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.lines = append(w.lines, liveGuardLine{text: text, reading: len(w.readings) - 1, at: time.Now()})
	w.poke()
}

func (w *guardWatch) findLine(match func(string) bool) (int, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.lines, func(l liveGuardLine) bool { return match(l.text) })
	return i, i >= 0
}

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

type liveSampler struct {
	out    *liveLog
	root   int
	smaps  []byte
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

func (s *liveSampler) highestField() string {
	if s.samples == 0 {
		return "none"
	}
	return `"` + s.highestText + `"`
}

type liveProcess struct {
	pid                    int
	anonymous, size, vmRSS uint64
}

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

type liveReading struct {
	at             time.Time
	reading, limit uint64
}

type liveGuardLine struct {
	text    string
	reading int
	at      time.Time
}

type liveGrowth struct {
	at    time.Time
	bytes uint64
}

type liveCheck struct {
	name   string
	ok     bool
	detail string
}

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

func (r *liveRun) startHolders() string {
	if r.cfg.scenario != liveV2Scenario {
		return r.startBatch("holder", slices.Repeat([]int{liveV7HolderBytes}, liveV7Holders), &r.holders)
	}
	if reason := r.startBatch("holder", liveV2HolderBytes, &r.holders); reason != "" {
		return reason
	}
	return r.startBatch("small", slices.Repeat([]int{liveSmallBytes}, liveSmalls), &r.smalls)
}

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

func (r *liveRun) startGrower() string {
	cmd := exec.Command(os.Args[0], "-test.run=^TestMemoryGuardLiveSandbox$")
	cmd.Env = append(os.Environ(), liveHolderEnv+"=1", liveHolderBytesEnv+"=0", liveHolderGrowEnv+"=1")
	onLine := r.heldLines("grower", cmd, true, func() {})
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
	if reason := r.runScenario("grower", cmd, onLine); reason != "" {
		return reason
	}
	r.adopt(cmd.Process.Pid, "grower")
	return ""
}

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
		r.out.printf("process kind=%s pid=%d bytes=%d", kind, cmd.Process.Pid, said)
		if first {
			held()
		}
	}
}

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

func (r *liveRun) adopt(pid int, kind string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.ours[pid] = kind
}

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

type liveParsed struct {
	liveProcessesLine
	line int
}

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

type liveV7Run struct {
	limit    uint64
	grower   int
	readings []liveReading
	lines    []liveGuardLine
	kill     watchedKill
}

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

func liveStartedAct(line string) (int, bool) {
	var act, floor int
	var wait, interval string
	var limit, reading uint64
	_, err := fmt.Sscanf(line, startedLine, &act, &floor, &wait, &interval, &limit, &reading)
	return act, err == nil
}

type liveEnded struct {
	pid           int
	role, rule    string
	size, reading uint64
}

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

func liveIsStopped(line string) bool {
	return strings.HasPrefix(line, linePrefix+"stopped for this rise reason=")
}

func liveStoppedNothingToEnd(line string) bool {
	return strings.HasPrefix(line, linePrefix+"stopped for this rise reason="+reasonNothingToEnd+" reading=")
}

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

type liveTotal struct {
	Count int    `json:"count"`
	Bytes uint64 `json:"bytes"`
}

type liveListed struct {
	PID        int     `json:"pid"`
	Role       *string `json:"role"`
	Size       uint64  `json:"size"`
	Executable string  `json:"executable"`
}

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

func liveStartsOf(readings []liveReading, p liveProcessesLine) []int {
	var starts []int
	for i, r := range readings {
		if r.reading == p.reading && r.at.Truncate(time.Second).Equal(p.at) {
			starts = append(starts, i)
		}
	}
	return starts
}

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

func liveWithin(size, low, high uint64) bool {
	return size*100 >= low*(100-liveSizePercent) && size*100 <= high*(100+liveSizePercent)
}

func livePercent(n, limit uint64) float64 { return 100 * float64(n) / float64(limit) }

func liveSetBool(v any, name string, to bool) bool {
	field := reflect.ValueOf(v).Elem().FieldByName(name)
	if !field.IsValid() || field.Kind() != reflect.Bool || !field.CanSet() {
		return false
	}
	field.SetBool(to)
	return true
}
