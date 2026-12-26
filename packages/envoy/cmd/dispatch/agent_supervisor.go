package main

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
)

const (
	agentMemoryEvery    = 50 * time.Millisecond
	agentRenewalsMissed = 30 * time.Second
	agentRestartFirst   = time.Second
	agentRestartMost    = 30 * time.Second
	agentQuickExit      = time.Minute
	agentKillWindow     = time.Hour
	agentMaxProcs       = 4
	agentNice           = 10
	lowerPriorityPasses = 10
	agentExitGrace      = 2 * time.Second
	agentExitedTimeout  = 10 * time.Second
	agentExitRecordWait = 500 * time.Millisecond
)

var errAgentStopping = errors.New("the server is stopping its agent")

type agentEnd interface {
	Path() string
	Secret() []byte
	SetCloseStandardInput(closeIn func())
	LastRenewal() time.Time
	Health() (agentwire.Health, bool)
	SetRunSlots(slots int)
	AgentExited(ctx context.Context, stopping bool) (bool, error)
	Stop()
	Close(c clock.Clock, by time.Time)
}

type agentSupervisor struct {
	end            agentEnd
	command        []string
	env            []string
	limits         agentMemory
	after          func(time.Duration) <-chan time.Time
	renewalsMissed time.Duration

	memoryKills atomic.Int64

	mu          sync.Mutex
	stopping    chan struct{}
	stdin       io.Closer
	process     *os.Process
	started     time.Time
	slots       int
	slotsUntil  time.Time
	restore     *time.Timer
	unexplained time.Time

	gone          chan struct{}
	goneOnce      sync.Once
	done          chan struct{}
	records       context.Context
	cancelRecords context.CancelFunc
}

func startAgentSupervisor(end agentEnd, command, env []string, limits agentMemory) *agentSupervisor {
	s := newAgentSupervisor(end, command, env, limits)
	go s.run()
	return s
}

func agentExecutable() (string, error) {
	if runtime.GOOS != "linux" {
		return os.Executable()
	}
	const self = "/proc/self/exe"
	if _, err := os.Stat(self); err != nil {
		return "", err
	}
	return self, nil
}

func newAgentSupervisor(end agentEnd, command, env []string, limits agentMemory) *agentSupervisor {
	records, cancelRecords := context.WithCancel(context.Background())
	s := &agentSupervisor{end: end, command: command, env: env, limits: limits, after: time.After,
		renewalsMissed: agentRenewalsMissed, stopping: make(chan struct{}), slots: limits.Slots,
		gone: make(chan struct{}), done: make(chan struct{}), records: records, cancelRecords: cancelRecords}
	end.SetRunSlots(limits.Slots)
	end.SetCloseStandardInput(s.closeStandardInput)
	return s
}

type agentTestHooks struct {
	Loop     bool
	Watchdog time.Duration
}

func agentProcs() int {
	return min(agentMaxProcs, runtime.GOMAXPROCS(0))
}

func agentEnvironment(chat modelGroup, socket string, limits agentMemory, trustFile string, hooks agentTestHooks) []string {
	env := []string{
		"DISPATCH_AGENT_SOCKET=" + socket,
		"DISPATCH_AGENT_SLOTS=" + strconv.Itoa(limits.Slots),
		"GOMAXPROCS=" + strconv.Itoa(agentProcs()),
		"GOMEMLIMIT=" + strconv.FormatInt(limits.AgentLimit, 10),
	}
	set := func(name, value string) {
		if value != "" {
			env = append(env, name+"="+value)
		}
	}
	set("SSL_CERT_FILE", trustFile)
	if hooks.Loop {
		set("DISPATCH_TEST_HOOKS", "1")
		set("DISPATCH_TEST_AGENT_HOOKS", "1")
		if hooks.Watchdog > 0 {
			set("DISPATCH_TEST_AGENT_WATCHDOG", hooks.Watchdog.String())
		}
	}
	prefix := commandBarModelSpec.prefix
	set(prefix+"KIND", chat.Kind)
	set(prefix+"DEPLOYMENT", chat.Deployment)
	set(prefix+"TOKENS_PER_MINUTE", strconv.Itoa(chat.TokensPerMinute))
	if chat.StandIn {
		set("DISPATCH_TEST_MODEL_URL", chat.Endpoint)
	} else {
		set(prefix+"ENDPOINT", chat.Endpoint)
		set(prefix+"KEY_FILE", chat.KeyFile)
	}
	return env
}

func nextAgentRestart(previous, ran time.Duration) time.Duration {
	if previous == 0 || ran >= agentQuickExit {
		return agentRestartFirst
	}
	return min(2*previous, agentRestartMost)
}

func (s *agentSupervisor) run() {
	defer close(s.done)
	defer s.closeGone()
	var wait time.Duration
	for {
		started := time.Now()
		cmd, err := s.start()
		if errors.Is(err, errAgentStopping) {
			return
		}
		var ran time.Duration
		if err != nil {
			slog.Error("dispatch: start the agent process", "error", err)
		} else {
			killedForMemory := s.watch(cmd, started)
			ran = time.Since(started)
			s.exited(killedForMemory)
		}
		select {
		case <-s.stopping:
			return
		default:
		}
		wait = nextAgentRestart(wait, ran)
		slog.Warn("dispatch: the agent process exited; it starts again", "after", wait, "ran", ran.Round(time.Millisecond), "exit", exitOf(cmd))
		select {
		case <-s.after(wait):
		case <-s.stopping:
			return
		}
	}
}

func exitOf(cmd *exec.Cmd) string {
	if cmd == nil || cmd.ProcessState == nil {
		return "not started"
	}
	return cmd.ProcessState.String()
}

func (s *agentSupervisor) start() (*exec.Cmd, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.stopping:
		return nil, errAgentStopping
	default:
	}
	cmd := exec.Command(s.command[0], s.command[1:]...)
	cmd.Env = s.env
	output := struct{ io.Writer }{os.Stderr}
	cmd.Stdout, cmd.Stderr = output, output
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	if _, err := stdin.Write(s.end.Secret()); err != nil {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
		return nil, fmt.Errorf("give the agent its secret: %w", err)
	}
	s.stdin, s.process, s.started = stdin, cmd.Process, time.Now()
	lowerPriority(cmd.Process.Pid)
	slog.Info("dispatch: started the agent process", "pid", cmd.Process.Pid, "ceiling", s.limits.Ceiling,
		"gomemlimit", s.limits.AgentLimit, "slots", s.slots)
	return cmd, nil
}

func (s *agentSupervisor) watch(cmd *exec.Cmd, started time.Time) bool {
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()
	pid := cmd.Process.Pid
	ticker := time.NewTicker(agentMemoryEvery)
	defer ticker.Stop()
	killed, killedForMemory := false, false
	for {
		select {
		case <-exited:
			return killedForMemory
		case <-ticker.C:
		}
		if killed {
			continue
		}
		if memory, err := residentMemory(pid); err == nil && memory > s.limits.Ceiling {
			_ = cmd.Process.Kill()
			killed, killedForMemory = true, true
			slog.Warn("dispatch: agent killed for memory", "pid", pid, "memory", memory, "ceiling", s.limits.Ceiling)
			s.memoryKills.Add(1)
			continue
		}
		renewed := s.end.LastRenewal()
		if renewed.Before(started) {
			renewed = started
		}
		if since := time.Since(renewed); since > s.renewalsMissed {
			_ = cmd.Process.Kill()
			killed = true
			slog.Warn("dispatch: agent killed: it renewed nothing for 30s", "pid", pid, "since_renewal", since.Round(time.Millisecond))
		}
	}
}

func (s *agentSupervisor) exited(killedForMemory bool) {
	s.mu.Lock()
	s.stdin, s.process = nil, nil
	var stopping bool
	select {
	case <-s.stopping:
		stopping = true
	default:
	}
	s.mu.Unlock()
	if stopping {
		s.closeGone()
	}
	ctx, cancel := context.WithTimeout(s.records, agentExitedTimeout)
	defer cancel()
	alone, err := s.end.AgentExited(ctx, stopping)
	if err != nil {
		slog.Error("dispatch: free the runs of the agent process that exited; their leases run out instead", "error", err)
		return
	}
	if killedForMemory && !alone {
		s.noteUnexplainedKill(time.Now())
	}
}

func (s *agentSupervisor) noteUnexplainedKill(now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.unexplained
	s.unexplained = now
	if previous.IsZero() || now.Sub(previous) > agentKillWindow {
		return
	}
	s.slots = max(1, s.slots/2)
	s.slotsUntil = now.Add(agentKillWindow)
	s.end.SetRunSlots(s.slots)
	if s.restore != nil {
		s.restore.Stop()
	}
	s.restore = time.AfterFunc(agentKillWindow, s.restoreSlots)
	slog.Warn("dispatch: the agent was killed for memory twice within an hour with no run alone to blame; its slots are halved for an hour",
		"slots", s.slots)
}

func (s *agentSupervisor) restoreSlots() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if time.Now().Before(s.slotsUntil) {
		return
	}
	s.slots = s.limits.Slots
	s.end.SetRunSlots(s.slots)
	slog.Info("dispatch: the agent's slots are whole again", "slots", s.slots)
}

func (s *agentSupervisor) closeStandardInput() {
	s.mu.Lock()
	select {
	case <-s.stopping:
		s.mu.Unlock()
		return
	default:
	}
	close(s.stopping)
	stdin, process := s.stdin, s.process
	s.mu.Unlock()
	if process == nil {
		s.closeGone()
	}
	if stdin != nil {
		_ = stdin.Close()
		slog.Info("dispatch: closed the agent's standard input", "pid", process.Pid)
	}
}

func (s *agentSupervisor) closeGone() {
	s.goneOnce.Do(func() { close(s.gone) })
}

// Stop is the first half of the agent's shutdown, after the HTTP drain: the server's end stops,
// which closes the agent's standard input (closeStandardInput).
func (s *agentSupervisor) Stop() {
	s.end.Stop()
}

// Close is the second half: the server's end closes once the calls in flight have ended or by
// passes; the agent process, whose standard input Stop closed, is waited for agentExitGrace, then
// killed through the process the supervisor started (os.Process.Kill), which signals nothing once
// that process is reaped, and waited for as long again; and the record of its exit, the database
// write that frees the runs it held, is waited for agentExitRecordWait, then cancelled, so the
// runs keep their leases, which run out. After the calls in flight, then, the agent's part of the
// shutdown is the agent's exit and at most agentExitRecordWait, whether the database answers or
// not. Every one of those waits, by included, runs on c, the clock of the shutdown it is part of
// (shutdown), so a test moves a fake clock through them as it moves the rest of the shutdown.
func (s *agentSupervisor) Close(c clock.Clock, by time.Time) {
	defer s.cancelRecords()
	s.end.Close(c, by)
	if !closedWithin(c, s.gone, agentExitGrace) {
		s.mu.Lock()
		process := s.process
		s.mu.Unlock()
		if process != nil {
			slog.Warn("dispatch: the agent did not exit when its standard input closed; it is killed", "pid", process.Pid)
			_ = process.Kill()
		}
		if !closedWithin(c, s.gone, agentExitGrace) {
			slog.Warn("dispatch: the agent process had not exited when the shutdown went on")
		}
	}
	if !closedWithin(c, s.done, agentExitRecordWait) {
		s.cancelRecords()
		if !closedWithin(c, s.done, agentExitGrace) {
			slog.Warn("dispatch: the record of the agent's exit had not ended when the shutdown went on")
		}
	}
	s.mu.Lock()
	if s.restore != nil {
		s.restore.Stop()
	}
	s.mu.Unlock()
}

func closedWithin(c clock.Clock, ch <-chan struct{}, within time.Duration) bool {
	timer := c.NewTimer(within)
	defer timer.Stop()
	select {
	case <-ch:
		return true
	case <-timer.C():
		return false
	}
}

func (s *agentSupervisor) running() (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started, s.process != nil
}

func (s *agentSupervisor) runSlots() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.slots
}

var lowerPriorityRefused atomic.Bool

func lowerPriority(pid int) {
	idle := true
	for range lowerPriorityPasses {
		changed := false
		for _, id := range threadsOf(pid) {
			lowered, err := lowerThread(id, idle)
			switch {
			case errors.Is(err, unix.ESRCH):
			case err != nil && idle:
				if !lowerPriorityRefused.Swap(true) {
					slog.Warn("dispatch: the kernel refused the agent's threads SCHED_IDLE; they run at nice 10", "pid", pid, "thread", id, "error", err)
				}
				idle, changed = false, true
			case err != nil:
				slog.Warn("dispatch: lower the agent's priority", "pid", pid, "thread", id, "error", err)
				return
			case lowered:
				changed = true
			}
		}
		if !changed {
			return
		}
	}
}

func threadsOf(pid int) []int {
	tasks, _ := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "task"))
	ids := make([]int, 0, len(tasks))
	for _, task := range tasks {
		if id, err := strconv.Atoi(task.Name()); err == nil {
			ids = append(ids, id)
		}
	}
	return ids
}

func lowerThread(id int, idle bool) (bool, error) {
	if idle {
		policy, err := threadPolicy(id)
		if err != nil {
			return false, err
		}
		if policy == schedIdle {
			return false, nil
		}
		return true, setThreadIdle(id)
	}
	if priority, err := unix.Getpriority(unix.PRIO_PROCESS, id); err != nil || 20-priority == agentNice {
		return false, err
	}
	return true, unix.Setpriority(unix.PRIO_PROCESS, id, agentNice)
}

func residentMemory(pid int) (int64, error) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return 0, err
	}
	return vmRSS(data)
}

func vmRSS(status []byte) (int64, error) {
	scanner := bufio.NewScanner(bytes.NewReader(status))
	for scanner.Scan() {
		value, found := bytes.CutPrefix(scanner.Bytes(), []byte("VmRSS:"))
		if !found {
			continue
		}
		fields := bytes.Fields(value)
		if len(fields) != 2 || string(fields[1]) != "kB" {
			return 0, fmt.Errorf("VmRSS reads %q, not a count of kB", value)
		}
		kibibytes, err := strconv.ParseInt(string(fields[0]), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("VmRSS reads %q, not a count of kB", value)
		}
		return kibibytes << 10, nil
	}
	return 0, errors.New("the status holds no VmRSS line")
}
