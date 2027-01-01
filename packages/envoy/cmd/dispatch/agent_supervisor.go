package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	rtmetrics "runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"

	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/metrics"
)

const (
	agentRunSlots       = 4
	agentParallelism    = 4
	agentNice           = 10
	agentMemoryPeriod   = 50 * time.Millisecond
	agentFirstRestart   = time.Second
	agentLongestRestart = 30 * time.Second
	agentHealthyLife    = time.Minute
	agentRenewalLimit   = 30 * time.Second
	agentExitGrace      = 2 * time.Second
	agentStopGrace      = 5 * time.Second
	agentKillWindow     = time.Hour
	agentKillsToHalve   = 2
	agentExitedTime     = 10 * time.Second
)

type agentListener interface {
	Path() string
	Secret() []byte
	SetCloseStandardInput(closeIn func())
	Stop()
	Close(c clock.Clock, by time.Time)
	SetRunSlots(slots int)
	LastRenewal() time.Time
	Health() (agentwire.Health, bool)
	AgentExited(ctx context.Context, stopping bool) (bool, error)
}

var _ agentListener = (*going.AgentListener)(nil)

type agentBounds struct {
	slots          int
	parallelism    int
	memoryLimit    int64
	ceiling        int64
	readPeriod     time.Duration
	firstRestart   time.Duration
	longestRestart time.Duration
	healthyLife    time.Duration
	renewalLimit   time.Duration
	exitGrace      time.Duration
	stopGrace      time.Duration
	killWindow     time.Duration
}

var agentDefaultBounds = agentBoundsFor(memorybudget.SplitOf(0))

func agentBoundsFor(memory memorybudget.Split) agentBounds {
	return agentBounds{
		slots:          agentRunSlots,
		parallelism:    agentParallelism,
		memoryLimit:    memory.AgentLimit,
		ceiling:        memory.AgentCeiling,
		readPeriod:     agentMemoryPeriod,
		firstRestart:   agentFirstRestart,
		longestRestart: agentLongestRestart,
		healthyLife:    agentHealthyLife,
		renewalLimit:   agentRenewalLimit,
		exitGrace:      agentExitGrace,
		stopGrace:      agentStopGrace,
		killWindow:     agentKillWindow,
	}
}

type agentSupervisor struct {
	listener    agentListener
	executable  string
	environment []string
	bounds      agentBounds
	clock       clock.Clock
	log         *slog.Logger
	memoryKills *metrics.Counter

	shownSlots   atomic.Int64
	childStarted atomic.Int64
	done         chan struct{}

	kills        []time.Time
	halvedUntil  time.Time
	stopDeadline time.Time
}

type agentChild struct {
	cmd     *exec.Cmd
	pid     int
	started time.Time
	done    chan struct{}

	mu     sync.Mutex
	exited bool
}

func (state *startupState) startAgent() {
	if !state.background.PlansChanges() {
		return
	}
	executable, err := os.Executable()
	if err != nil {
		slog.Error("dispatch: find this program to start the agent", "error", err)
		return
	}
	listener, err := state.background.ListenPlanner("")
	if err != nil {
		slog.Error("dispatch: listen for the agent", "error", err)
		return
	}
	supervisor := newAgentSupervisor(listener, executable, agentModelSettings(state.env), agentBoundsFor(state.memory), clock.Real(), slog.Default())
	registerAgentMetrics(state.met, supervisor)
	state.agent = supervisor
	go supervisor.run(state.ctx)
}

func (state *startupState) waitAgent() {
	if state.agent != nil {
		<-state.agent.done
	}
}

func agentModelSettings(env settingValues) []string {
	names := append(settingsSet(env, commandBarModelSpec.prefix), deploymentQuotasSetting, "DISPATCH_TEST_MODEL_URL", "DISPATCH_TEST_HOOKS", clockOffsetSetting)
	var settings []string
	for _, name := range names {
		if value := env.get(name); strings.TrimSpace(value) != "" {
			settings = append(settings, name+"="+value)
		}
	}
	return settings
}

func newAgentSupervisor(listener agentListener, executable string, models []string, bounds agentBounds, c clock.Clock, log *slog.Logger) *agentSupervisor {
	environment := append([]string{agentwire.SocketSetting + "=" + listener.Path()}, models...)
	environment = append(environment,
		"GOMEMLIMIT="+strconv.FormatInt(bounds.memoryLimit, 10),
		"GOMAXPROCS="+strconv.Itoa(bounds.parallelism))
	if runtime.GOOS != "linux" {
		log.Warn("dispatch: the agent's memory is not read on this system, so no ceiling holds it", "system", runtime.GOOS)
	}
	return &agentSupervisor{listener: listener, executable: executable, environment: environment, bounds: bounds,
		clock: c, log: log, done: make(chan struct{})}
}

func (s *agentSupervisor) run(ctx context.Context) {
	defer close(s.done)
	if err := privateAgentDirectory(s.listener.Path()); err != nil {
		s.log.Error("dispatch: the agent is not started", "error", err)
		s.listener.Close(clock.Real(), time.Now().Add(s.bounds.stopGrace))
		return
	}
	s.setSlots(s.bounds.slots)
	wait := s.bounds.firstRestart
	for ctx.Err() == nil {
		child, err := s.start()
		if err != nil {
			s.log.Error("dispatch: start the agent", "error", err, "wait", wait)
		} else {
			s.supervise(ctx, child)
			if time.Since(child.started) >= s.bounds.healthyLife {
				wait = s.bounds.firstRestart
			}
		}
		if !s.pause(ctx, wait) {
			break
		}
		wait = min(2*wait, s.bounds.longestRestart)
	}
	s.listener.Close(clock.Real(), s.stopBy())
}

func privateAgentDirectory(socket string) error {
	dir := filepath.Dir(socket)
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("read the agent socket's directory: %w", err)
	}
	if perm := info.Mode().Perm(); !info.IsDir() || perm&0o077 != 0 {
		return fmt.Errorf("the agent socket's directory %s has mode %v, and only this user may open it", dir, perm)
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); ok && int(owner.Uid) != os.Getuid() {
		return fmt.Errorf("the agent socket's directory %s belongs to user %d, not to this user", dir, owner.Uid)
	}
	return nil
}

func (s *agentSupervisor) start() (*agentChild, error) {
	cmd := exec.Command(s.executable, agentwire.Subcommand)
	cmd.Env = slices.Clone(s.environment)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.SysProcAttr = agentProcessAttributes()
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	child := &agentChild{cmd: cmd, done: make(chan struct{})}
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		_ = cmd.Wait()
		child.mu.Lock()
		child.exited = true
		child.mu.Unlock()
		close(child.done)
	}()
	if err := <-started; err != nil {
		_ = stdin.Close()
		return nil, err
	}
	child.pid, child.started = cmd.Process.Pid, time.Now()
	s.childStarted.Store(child.started.Unix())
	s.log.Info("dispatch: the agent process started", "pid", child.pid)
	child.renice()
	if _, err := io.WriteString(stdin, agentwire.StartLine(s.listener.Secret())); err != nil {
		s.log.Warn("dispatch: give the agent its secret", "error", err, "pid", child.pid)
	}
	s.listener.SetCloseStandardInput(func() { _ = stdin.Close() })
	return child, nil
}

func (c *agentChild) killGroup() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.exited {
		_ = syscall.Kill(-c.pid, syscall.SIGKILL)
	}
}

func (c *agentChild) renice() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.exited {
		_ = syscall.Setpriority(syscall.PRIO_PGRP, c.pid, agentNice)
	}
}

func (c *agentChild) state() string {
	select {
	case <-c.done:
		return c.cmd.ProcessState.String()
	default:
		return "running"
	}
}

func (s *agentSupervisor) supervise(ctx context.Context, child *agentChild) {
	memory, stopping := s.watch(ctx, child)
	s.childStarted.Store(0)
	deadline := time.Now().Add(agentExitedTime)
	if stopping {
		deadline = s.stopBy()
	}
	exiting, cancel := context.WithDeadline(context.WithoutCancel(ctx), deadline)
	defer cancel()
	alone, err := s.listener.AgentExited(exiting, stopping)
	if err != nil {
		s.log.Warn("dispatch: give back the runs of the agent that exited", "error", err)
	}
	if !stopping {
		s.log.Warn("dispatch: the agent exited, and it starts again", "pid", child.pid, "state", child.state(),
			"lived", time.Since(child.started).Round(time.Millisecond), "one_run_alone", alone)
	}
	if memory && !alone {
		s.killedForMemory()
	}
}

func (s *agentSupervisor) watch(ctx context.Context, child *agentChild) (memory, stopping bool) {
	ticker := time.NewTicker(s.bounds.readPeriod)
	defer ticker.Stop()
	for {
		select {
		case <-child.done:
			return false, ctx.Err() != nil
		case <-ctx.Done():
			s.stop(child)
			return false, true
		case <-ticker.C:
		}
		s.restoreSlots()
		child.renice()
		if used, err := agentMemory(child.pid); err == nil && used > s.bounds.ceiling {
			s.kill(ctx, child)
			s.memoryKills.Inc()
			s.log.Error("dispatch: agent killed for memory", "memory_bytes", used, "ceiling_bytes", s.bounds.ceiling, "pid", child.pid)
			return true, ctx.Err() != nil
		}
		last := s.listener.LastRenewal()
		if last.Before(child.started) {
			last = child.started
		}
		if time.Since(last) > s.bounds.renewalLimit {
			s.kill(ctx, child)
			s.log.Error("dispatch: agent killed for missing its renewals", "last_renewal", last, "limit", s.bounds.renewalLimit, "pid", child.pid)
			return false, ctx.Err() != nil
		}
	}
}

func (s *agentSupervisor) kill(ctx context.Context, child *agentChild) {
	child.killGroup()
	select {
	case <-child.done:
	case <-ctx.Done():
		s.stop(child)
	}
}

func (s *agentSupervisor) stop(child *agentChild) {
	deadline := s.stopBy()
	s.listener.Stop()
	if waitAtMost(child.done, min(s.bounds.exitGrace, time.Until(deadline))) {
		return
	}
	s.log.Warn("dispatch: the agent did not exit when its standard input closed, so it is killed", "pid", child.pid)
	child.killGroup()
	if !waitAtMost(child.done, time.Until(deadline)) {
		s.log.Error("dispatch: the agent did not end before the server's stop", "pid", child.pid)
	}
}

func (s *agentSupervisor) stopBy() time.Time {
	if s.stopDeadline.IsZero() {
		s.stopDeadline = time.Now().Add(s.bounds.stopGrace)
	}
	return s.stopDeadline
}

func waitAtMost(done <-chan struct{}, wait time.Duration) bool {
	timer := time.NewTimer(max(wait, 0))
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

func (s *agentSupervisor) pause(ctx context.Context, wait time.Duration) bool {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		s.restoreSlots()
		return true
	}
}

func (s *agentSupervisor) setSlots(slots int) {
	s.shownSlots.Store(int64(slots))
	s.listener.SetRunSlots(slots)
}

func (s *agentSupervisor) killedForMemory() {
	now := s.clock.Now()
	s.kills = append(slices.DeleteFunc(s.kills, func(at time.Time) bool { return now.Sub(at) >= s.bounds.killWindow }), now)
	if len(s.kills) < agentKillsToHalve {
		return
	}
	s.kills = s.kills[:0]
	s.halvedUntil = now.Add(s.bounds.killWindow)
	slots := max(1, int(s.shownSlots.Load())/2)
	s.setSlots(slots)
	s.log.Warn("dispatch: the agent was killed for memory twice in an hour with no run alone, so it works on fewer runs for an hour",
		"slots", slots, "until", s.halvedUntil)
}

func (s *agentSupervisor) restoreSlots() {
	if s.halvedUntil.IsZero() || s.clock.Now().Before(s.halvedUntil) {
		return
	}
	s.halvedUntil = time.Time{}
	s.setSlots(s.bounds.slots)
	s.log.Info("dispatch: the agent works on its normal number of runs again", "slots", s.bounds.slots)
}

func agentMemory(pid int) (int64, error) {
	file, err := os.Open("/proc/" + strconv.Itoa(pid) + "/smaps_rollup")
	if err != nil {
		return 0, err
	}
	defer file.Close()
	lines := bufio.NewScanner(file)
	for lines.Scan() {
		rest, found := strings.CutPrefix(lines.Text(), "Pss:")
		if !found {
			continue
		}
		fields := strings.Fields(rest)
		if len(fields) != 2 || fields[1] != "kB" {
			return 0, fmt.Errorf("read the agent's memory: the line Pss:%s has no size in kB", rest)
		}
		kilobytes, err := strconv.ParseInt(fields[0], 10, 64)
		if err != nil {
			return 0, fmt.Errorf("read the agent's memory: %w", err)
		}
		return kilobytes << 10, nil
	}
	if err := lines.Err(); err != nil {
		return 0, err
	}
	return 0, errors.New("read the agent's memory: smaps_rollup has no Pss line")
}

func registerAgentMetrics(met *metrics.Registry, s *agentSupervisor) {
	health := func(read func(agentwire.Health) int64) func() (int64, bool) {
		return func() (int64, bool) {
			figures, ok := s.listener.Health()
			return read(figures), ok
		}
	}
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_goroutines", "Goroutines in the agent process, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return int64(h.Goroutines) }))
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_heap_live_bytes", "Bytes of live heap in the agent process at its last collection, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return clampedInt64(h.HeapLiveBytes) }))
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_memory_total_bytes", "Bytes of memory that the agent process's Go runtime holds from the system, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return clampedInt64(h.TotalBytes) }))
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_memory_limit_bytes", "The agent process's Go memory limit in bytes, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return clampedInt64(h.MemoryLimitBytes) }))
	met.NewGaugeFunc("envoy_dispatch_agent_memory_ceiling_bytes", "The agent process's memory ceiling in bytes: the server kills the agent above it, before the kernel acts on the container.",
		func() int64 { return s.bounds.ceiling })
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_runs_working", "Runs that the agent works on now, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return int64(h.Working) }))
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_stuck_goroutines", "Goroutines of the agent that its watchdog found stuck, as its last renewal said. No sample while no agent runs.",
		health(func(h agentwire.Health) int64 { return int64(h.StuckGoroutines) }))
	met.NewGaugeFunc("envoy_dispatch_agent_run_slots", "Runs that the agent may work on at once. It is half for an hour after two kills for memory in an hour that no run alone caused.",
		func() int64 { return s.shownSlots.Load() })
	met.NewOptionalGaugeFunc("envoy_dispatch_agent_start_time_seconds", "Unix time in seconds when the agent process that runs now started. No sample while no agent runs.",
		func() (int64, bool) { started := s.childStarted.Load(); return started, started != 0 })
	s.memoryKills = met.NewCounter("envoy_dispatch_agent_memory_kills_total", "Times that this server killed its agent process because the agent's memory was above its ceiling.")
	s.memoryKills.Declare()
}

func registerProcessMetrics(met *metrics.Registry) {
	read := func(name string) func() int64 {
		return func() int64 {
			sample := []rtmetrics.Sample{{Name: name}}
			rtmetrics.Read(sample)
			if sample[0].Value.Kind() != rtmetrics.KindUint64 {
				return 0
			}
			return clampedInt64(sample[0].Value.Uint64())
		}
	}
	met.NewGaugeFunc("envoy_dispatch_api_goroutines", "Goroutines in this server process.", read("/sched/goroutines:goroutines"))
	met.NewGaugeFunc("envoy_dispatch_api_heap_live_bytes", "Bytes of live heap in this server process at its last collection.", read("/gc/heap/live:bytes"))
	met.NewGaugeFunc("envoy_dispatch_api_memory_total_bytes", "Bytes of memory that this server process's Go runtime holds from the system.", read("/memory/classes/total:bytes"))
	met.NewGaugeFunc("envoy_dispatch_api_memory_limit_bytes", "This server process's Go memory limit in bytes.", read("/gc/gomemlimit:bytes"))
	met.NewGaugeFunc("envoy_dispatch_api_start_time_seconds", "Unix time in seconds when this server process started.", func() int64 { return processStarted.Unix() })
}

func clampedInt64(value uint64) int64 {
	return int64(min(value, math.MaxInt64))
}
