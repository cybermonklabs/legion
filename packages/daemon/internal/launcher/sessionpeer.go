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

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// Yama's ptrace_scope determines which processes may attach to another with ptrace.
const ptraceScopeFile = "/proc/sys/kernel/yama/ptrace_scope"

func (c Config) traceScopeFile() string { return cmp.Or(c.ptraceScopeFile, ptraceScopeFile) }

const peerProc = "/proc"

// Role-init covers /tmp, so tests that copy their binary outside it must identify that copy as
// the launcher's executable for the shim check.
func (c Config) ownExecutable() (string, error) {
	if c.launcherExecutable != nil {
		return c.launcherExecutable()
	}
	return os.Readlink("/proc/self/exe")
}

// requireTraceScope refuses a gVisor pod's generation that would use the session writer token
// unless Yama's ptrace_scope, the file at path (Config.traceScopeFile), reads an integer of 1 or
// more. The session peer check admits the agent's own process and no descendant of it. That holds
// only while no descendant can act as the agent: take its admitted connection (pidfd_getfd), read
// or write its memory (/proc/<pid>/mem, process_vm_writev) or trace it. Each of these needs ptrace
// attach access, and a scope of 1 or more refuses that access to a descendant. A scope of 0, a file
// that cannot be read and text that is not an integer each leave that open, so each refuses the
// start. The error names the file and what it read. A microVM guest has no Yama, and there the
// check refuses an agent that is still dumpable in its place (sessionPeer.requireNotDumpable).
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

const AgentPreloadModule = PiLegionRoot + "/preload/not-dumpable.ts"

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
	claude            bool
	proc, shim, agent string

	mu    sync.Mutex
	found bool
	pid   int
	start uint64
}

func newSessionPeer(m *manager, command shimwire.LauncherStart, env []string) (*sessionPeer, error) {
	p := &sessionPeer{m: m, generation: command.Generation, launcher: os.Getpid(), proc: cmp.Or(m.cfg.peerProc, peerProc)}
	agent, err := resolveAgentExecutable(command, env)
	if err != nil {
		return nil, err
	}
	if agent == "" {
		p.claude = true
		return p, nil
	}
	shim, err := m.cfg.ownExecutable()
	if err != nil {
		return nil, fmt.Errorf("read the launcher's own executable, which a role's shim runs: %v", err)
	}
	p.shim, p.agent = shim, agent
	return p, nil
}

func resolveAgentExecutable(command shimwire.LauncherStart, env []string) (string, error) {
	if shimwire.EnvValue(env, claudelaunch.SessionVariable) != "" {
		return "", nil
	}
	switch {
	case command.AgentExecutable == "":
		return "", errors.New("an Oh My Pi start with the session writer token must name the agent's executable (agentExecutable), and this start names none")
	case !filepath.IsAbs(command.AgentExecutable):
		return "", fmt.Errorf("the agent's executable %q is not an absolute path", command.AgentExecutable)
	}
	agent, err := lookpath.ResolveSessionAgent(command.AgentExecutable)
	if err != nil {
		return "", fmt.Errorf("resolve the agent's executable: %v", err)
	}
	return agent, nil
}

func (p *sessionPeer) admit(peer sessionproxy.Peer) error {
	if peer.PID == p.launcher {
		return nil
	}
	if p.claude {
		return fmt.Errorf("generation %d is a Claude Code one, whose session only the launcher writes", p.generation)
	}
	p.m.mu.Lock()
	active := p.m.child
	p.m.mu.Unlock()
	switch {
	case active == nil:
		return fmt.Errorf("generation %d runs no process", p.generation)
	case active.generation != p.generation:
		return fmt.Errorf("the role runs generation %d, not generation %d", active.generation, p.generation)
	}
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
		return p.requireNotDumpable()
	}
	return nil
}

func (p *sessionPeer) requireNotDumpable() error {
	dir := filepath.Join(p.proc, strconv.Itoa(p.pid))
	status := filepath.Join(dir, "status")
	dirOwner, err := ownerOf(dir)
	if err != nil {
		return fmt.Errorf("read the owner of the agent of generation %d, pid %d: %v", p.generation, p.pid, err)
	}
	statusOwner, err := ownerOf(status)
	if err != nil {
		return fmt.Errorf("read the owner of the agent of generation %d, pid %d: %v", p.generation, p.pid, err)
	}
	if statusOwner == dirOwner {
		return fmt.Errorf("the agent of generation %d, pid %d, is still dumpable: %s is owned by uid %d and %s by uid %d,"+
			" where a process that is not dumpable has its status owned by root: a process of the role could then act as the agent"+
			" and use its connection to the session database", p.generation, p.pid, status, statusOwner, dir, dirOwner)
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
	shim := roleShim(t, init, p.shim)
	if shim == nil {
		return nil, fmt.Errorf("the role-init of generation %d, pid %d, has no shim", p.generation, roleInit)
	}
	if agent := roleAgent(t, shim, p.agent); agent != nil {
		return agent, nil
	}
	return nil, fmt.Errorf("the shim of generation %d, pid %d, has no direct child that runs %s", p.generation, shim.PID, p.agent)
}
