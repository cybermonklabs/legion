package launcher

import (
	"cmp"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const ptraceScopeFile = "/proc/sys/kernel/yama/ptrace_scope"

func (c Config) traceScopeFile() string { return cmp.Or(c.ptraceScopeFile, ptraceScopeFile) }

const peerProc = "/proc"

func (c Config) ownExecutable() (string, error) {
	if c.launcherExecutable != nil {
		return c.launcherExecutable()
	}
	return os.Readlink("/proc/self/exe")
}

func requireTraceScope(path string) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the session writer token needs %s to read 1 or more, and it cannot be read: %v", path, err)
	}
	text := strings.TrimSpace(string(raw))
	if scope, err := strconv.Atoi(text); err != nil || scope < 1 {
		return fmt.Errorf("the session writer token needs %s to read 1 or more, and it reads %q:"+
			" a process of the role could then trace the agent and use its connection to the session database", path, text)
	}
	return nil
}

const PiLegionRoot = "/opt/legion/pi-legion"

const AgentPreloadModule = imageFiles + "bin/not-dumpable.ts"

func CheckAgentPreload(module string) error {
	file, err := os.Open(module)
	if err != nil {
		return fmt.Errorf("the module that a microVM pod preloads into its agent cannot be read: %w", err)
	}
	return file.Close()
}

func agentPreloadEnv(env []string, preloads bool) []string {
	env = shimwire.WithoutEnv(env, shimwire.AgentPreloadVariable, shimwire.NotDumpableParentVariable)
	if !preloads {
		return env
	}
	return append(env, shimwire.AgentPreloadVariable+"="+AgentPreloadModule)
}

type sessionPeer struct {
	m                 *manager
	generation        uint64
	launcher          int
	launcherOnly      bool
	overACP           bool // the launcher speaks to the agent itself, so no shim is between it and role-init
	proc, shim, agent string
	// lifetime is the generation's; its end cancels an admission that waits for the report.
	lifetime *sessionproxy.Generation

	mu    sync.Mutex
	found bool
	pid   int
	start uint64
}

func newSessionPeer(m *manager, command shimwire.LauncherStart, env []string) (*sessionPeer, error) {
	agent, err := resolveAgentExecutable(command, env)
	if err != nil {
		return nil, err
	}
	return sessionPeerForAgent(m, command.Generation, agent, command.Agent != nil)
}

// sessionPeerForAgent is the session peer of a generation whose agent runs agent, "" for none. overACP says
// that the start is an order through ACP (LauncherStart.Agent), whose agent role-init starts with no shim.
func sessionPeerForAgent(m *manager, generation uint64, agent string, overACP bool) (*sessionPeer, error) {
	p := &sessionPeer{m: m, generation: generation, launcher: cmp.Or(m.cfg.selfPID, os.Getpid()), proc: cmp.Or(m.cfg.peerProc, peerProc)}
	if agent == "" {
		p.launcherOnly = true
		return p, nil
	}
	if overACP {
		p.overACP, p.agent = true, agent
		return p, nil
	}
	shim, err := m.cfg.ownExecutable()
	if err != nil {
		return nil, fmt.Errorf("read the launcher's own executable, which a role's shim runs: %v", err)
	}
	p.shim, p.agent = shim, agent
	return p, nil
}

// resolveAgentExecutable gives the file that the process of Oh My Pi runs, or "" for another program, whose
// session only the launcher writes.
func resolveAgentExecutable(command shimwire.LauncherStart, env []string) (string, error) {
	executable, named := command.AgentExecutable, "start with the session writer token must name the agent's executable (agentExecutable), and this start names none"
	switch order := command.Agent; {
	case order != nil && order.Program == shimwire.AgentProgramOhMyPi:
		executable, named = order.Executable, "order must name Oh My Pi's own file (agent.executable), and this one names none"
	case order != nil, shimwire.EnvValue(env, claudelaunch.SessionVariable) != "":
		return "", nil
	}
	switch {
	case executable == "":
		return "", errors.New("an Oh My Pi " + named)
	case !filepath.IsAbs(executable):
		return "", fmt.Errorf("the agent's executable %q is not an absolute path", executable)
	}
	agent, err := lookpath.ResolveSessionAgent(executable)
	if err != nil {
		return "", fmt.Errorf("resolve the agent's executable: %v", err)
	}
	return agent, nil
}

func (p *sessionPeer) admit(peer sessionproxy.Peer) error {
	if peer.PID == p.launcher {
		return nil
	}
	if p.launcherOnly {
		return fmt.Errorf("generation %d does not run Oh My Pi, so only the launcher writes its session", p.generation)
	}
	active, err := p.activeGeneration()
	if err != nil {
		return err
	}
	if active.report == nil {
		return p.admitLegacy(peer, active)
	}
	return p.admitReported(peer, active)
}

func (p *sessionPeer) activeGeneration() (*child, error) {
	p.m.mu.Lock()
	active := p.m.child
	p.m.mu.Unlock()
	switch {
	case active == nil:
		return nil, fmt.Errorf("generation %d runs no process", p.generation)
	case active.generation != p.generation:
		return nil, fmt.Errorf("the role runs generation %d, not generation %d", active.generation, p.generation)
	}
	return active, nil
}

// admitReported admits by the generation's report. A pending report holds the first client of the
// shim's subtree until the report decides, the client's ceiling passes (reportWindow from this
// admission's entry, or the report's deadline once armed, whichever is earlier), or the generation
// ends. A refused report admits no process. Every other state, a report that committed, one that fell
// back and one still pending at the client's ceiling, admits the held slot's prepared child alone,
// checked again on every admission by its PID descriptor while it is the slot's child and runs the
// agent's executable; a slot that prepared no child admits no process.
func (p *sessionPeer) admitReported(peer sessionproxy.Peer, active *child) error {
	state := active.report.state
	clock := p.m.cfg.launchClockOr()
	entry, err := clock()
	if err != nil {
		return fmt.Errorf("read the monotonic clock for pid %d's admission: %v", peer.PID, err)
	}
	ceiling := entry + reportWindow.Nanoseconds()
	eligible, expired := false, false
	var ended <-chan struct{}
	if p.lifetime != nil {
		ended = p.lifetime.Context().Done()
	}
	for {
		select {
		case <-ended:
			return fmt.Errorf("generation %d ended before its launch report admitted pid %d", p.generation, peer.PID)
		default:
		}
		snap := state.Snapshot()
		switch snap.decision {
		case decisionReported:
			return p.admitHeld(peer, snap, "")
		case decisionRefused:
			return fmt.Errorf("generation %d's launch report was refused, so no process is its agent: %s", p.generation, snap.reason)
		case decisionFallback:
			return p.admitHeld(peer, snap, "'s launch report fell back ("+snap.reason+")")
		}
		if expired {
			return p.admitHeld(peer, snap, fmt.Sprintf("'s launch had not reported its agent when pid %d's wait for it ended", peer.PID))
		}
		if !eligible {
			if err := p.inShimSubtree(peer.PID, active); err != nil {
				return err
			}
			eligible = true
			if waiting := p.m.cfg.launchAdmitWait; waiting != nil {
				waiting(p.generation, peer.PID)
			}
		}
		limit := ceiling
		if snap.armed && snap.deadline < limit {
			limit = snap.deadline
		}
		now, err := clock()
		if err != nil {
			return fmt.Errorf("read the monotonic clock for pid %d's admission: %v", peer.PID, err)
		}
		if now >= limit {
			expired = true
			continue
		}
		wait := time.NewTimer(time.Duration(limit - now))
		select {
		case <-snap.changed:
		case <-wait.C:
		case <-ended:
		}
		wait.Stop()
	}
}

// admitHeld is the rule of a reporting generation whose report was not refused: the held slot's
// prepared child alone, checked by its PID descriptor as the slot's child that runs the agent's
// executable. No other process is taken in its place: not a direct child of the shim that runs the
// agent's executable, nor another child of the slot.
func (p *sessionPeer) admitHeld(peer sessionproxy.Peer, snap launchSnapshot, context string) error {
	if err := snap.checkReported(p.proc, peer.PID, p.agent); err != nil {
		return fmt.Errorf("generation %d%s: %v", p.generation, context, err)
	}
	if p.m.cfg.MicroVM {
		return p.requireNotDumpable(peer.PID)
	}
	return nil
}

// inShimSubtree requires pid to descend from the generation's shim and, for an isolated controller,
// to run in the user namespace the launcher holds for it, before the client may wait for the report.
func (p *sessionPeer) inShimSubtree(pid int, active *child) error {
	shim := active.pid
	if p.m.namespaced {
		t, err := memoryguard.Scan(p.proc)
		if err != nil {
			return fmt.Errorf("read the process table: %v", err)
		}
		init, ok := t.Get(active.pid)
		if !ok {
			return fmt.Errorf("the role-init of generation %d, pid %d, is not in the process table", p.generation, active.pid)
		}
		found := roleShim(t, init, p.shim)
		if found == nil {
			return fmt.Errorf("the role-init of generation %d, pid %d, has no shim", p.generation, active.pid)
		}
		shim = found.PID
	}
	for at, steps := pid, 0; ; steps++ {
		if at == shim {
			break
		}
		_, parent, _, _, ok, err := readStat(p.proc, at)
		if err != nil || !ok || parent <= 1 || steps > 64 {
			return fmt.Errorf("pid %d is not in the subtree of generation %d's shim, pid %d", pid, p.generation, shim)
		}
		at = parent
	}
	// The generation's end closes the held namespace under m.mu, so the look holds it.
	p.m.mu.Lock()
	defer p.m.mu.Unlock()
	held := active.signer
	if active.space != nil && p.m.spaces[active.space] {
		held = active.space.user
	}
	if active.isolated && held != nil {
		in, err := inUserNamespaceOf(p.proc, pid, held)
		if err != nil || !in {
			return fmt.Errorf("pid %d does not run in generation %d's user namespace (%v)", pid, p.generation, err)
		}
	}
	return nil
}

// admitLegacy is the rule of a launch without a report: the shim's direct child that runs the agent's
// executable, found once and held by its start time.
func (p *sessionPeer) admitLegacy(peer sessionproxy.Peer, active *child) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.found {
		agent, err := p.findAgent(active.pid)
		if err != nil {
			return err
		}
		p.found, p.pid, p.start = true, agent.PID, agent.StartTime
	}
	if peer.PID != p.pid {
		return fmt.Errorf("pid %d is not the agent of generation %d, which is pid %d", peer.PID, p.generation, p.pid)
	}
	start, err := memoryguard.ReadStartTime(p.proc, p.pid)
	if err != nil {
		return fmt.Errorf("read the start time of the agent of generation %d, pid %d: %v", p.generation, p.pid, err)
	}
	if start != p.start {
		return fmt.Errorf("pid %d is another process now: it started at %d, and the agent of generation %d started at %d",
			p.pid, start, p.generation, p.start)
	}
	if p.m.cfg.MicroVM {
		return p.requireNotDumpable(p.pid)
	}
	return nil
}

func (p *sessionPeer) requireNotDumpable(pid int) error {
	dir := filepath.Join(p.proc, strconv.Itoa(pid))
	status := filepath.Join(dir, "status")
	dirOwner, err := ownerOf(dir)
	if err != nil {
		return fmt.Errorf("read the owner of the agent of generation %d, pid %d: %v", p.generation, pid, err)
	}
	statusOwner, err := ownerOf(status)
	if err != nil {
		return fmt.Errorf("read the owner of the agent of generation %d, pid %d: %v", p.generation, pid, err)
	}
	if statusOwner == dirOwner {
		return fmt.Errorf("the agent of generation %d, pid %d, is still dumpable: %s is owned by uid %d and %s by uid %d,"+
			" where a process that is not dumpable has its status owned by root: a process of the role could then act as the agent"+
			" and use its connection to the session database", p.generation, pid, status, statusOwner, dir, dirOwner)
	}
	return nil
}

func ownerOf(path string) (uint32, error) {
	info, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok {
		return stat.Uid, nil
	}
	return 0, fmt.Errorf("stat %s answered %T, not the *syscall.Stat_t of a Unix build", path, info.Sys())
}

func (p *sessionPeer) findAgent(roleInit int) (*memoryguard.Process, error) {
	t, err := memoryguard.Scan(p.proc)
	if err != nil {
		return nil, fmt.Errorf("read the process table: %v", err)
	}
	init, ok := t.Get(roleInit)
	if !ok {
		return nil, fmt.Errorf("the role-init of generation %d, pid %d, is not in the process table", p.generation, roleInit)
	}
	if p.overACP {
		if agent := roleAgent(t, init, p.agent); agent != nil {
			return agent, nil
		}
		return nil, fmt.Errorf("the role-init of generation %d, pid %d, has no direct child that runs %s", p.generation, roleInit, p.agent)
	}
	shim := roleShim(t, init, p.shim)
	if shim == nil {
		return nil, fmt.Errorf("the role-init of generation %d, pid %d, has no shim", p.generation, roleInit)
	}
	if agent := roleAgent(t, shim, p.agent); agent != nil {
		return agent, nil
	}
	return nil, fmt.Errorf("the shim of generation %d, pid %d, has no direct child that runs %s", p.generation, shim.PID, p.agent)
}
