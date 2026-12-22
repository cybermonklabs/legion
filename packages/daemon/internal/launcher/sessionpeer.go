package launcher

import (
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

// ptraceScopeFile is Yama's ptrace_scope, which says which processes may attach to another with
// ptrace. A test points it at a file of its own.
var ptraceScopeFile = "/proc/sys/kernel/yama/ptrace_scope"

// peerProc is the /proc that a generation's session peer check reads the process table from
// (sessionPeer). A test points it at a fake /proc.
var peerProc = "/proc"

// launcherExecutable is the launcher's own executable, which a role's shim runs (roleShim), as
// /proc/self/exe names it. A test that runs its role's shim from a copy of its binary, outside
// the /tmp that role-init covers, answers that copy instead.
var launcherExecutable = func() (string, error) { return os.Readlink("/proc/self/exe") }

// requireTraceScope refuses a gVisor pod's generation that would use the session writer token
// unless Yama's ptrace_scope (ptraceScopeFile) reads an integer of 1 or more. The session peer
// check admits the agent's own process, or a Claude Code generation's bridge, and no descendant of
// it, Claude Code and its commands among them. That holds only while no descendant can act as the
// agent: take its admitted connection (pidfd_getfd), read or write its memory (/proc/<pid>/mem,
// process_vm_writev) or trace it. Each of these needs ptrace attach access, and a scope of 1 or
// more refuses that access to a descendant. A scope of 0, a file that cannot be read and text that
// is not an integer each leave that open, so each refuses the start.
// The error names the file and what it read. A microVM guest has no Yama, and there the check
// refuses an agent that is still dumpable in its place (sessionPeer.requireNotDumpable).
func requireTraceScope() error {
	raw, err := os.ReadFile(ptraceScopeFile)
	if err != nil {
		return fmt.Errorf("the session writer token needs %s to read 1 or more, and it cannot be read: %v", ptraceScopeFile, err)
	}
	text := strings.TrimSpace(string(raw))
	if scope, err := strconv.Atoi(text); err != nil || scope < 1 {
		return fmt.Errorf("the session writer token needs %s to read 1 or more, and it reads %q:"+
			" a process of the role could then trace the agent and use its connection to the session database", ptraceScopeFile, text)
	}
	return nil
}

// PiLegionRoot is the packed pi-legion the worker image carries, this launcher's own release,
// whose package.json names its extension, skills and the daemon API contract it speaks: the root
// every pod loads Legion's extension from (internal/runtime/sandbox's legionPlugin).
const PiLegionRoot = "/opt/legion/pi-legion"

// AgentPreloadModule is pi-legion's preload module, which makes a microVM role's agent not
// dumpable (packages/pi-legion/preload/not-dumpable.ts), at the path the worker image carries it
// under PiLegionRoot.
const AgentPreloadModule = PiLegionRoot + "/preload/not-dumpable.ts"

// agentPreloadEnv is what a generation of this launcher is told of the agent's preload. Where the
// generation runs under role-init in a microVM pod (preloads), shimwire.AgentPreloadVariable names
// AgentPreloadModule, over whatever the start command carried, and the role's shim hands the module
// to the agent's exec alone (shimwire.PreloadedAgentEnv), so the agent is not dumpable before its
// first connection to the session socket: a microVM guest has no Yama, and the session peer check
// refuses an agent that is still dumpable in its place (sessionPeer.requireNotDumpable). A Claude
// Code generation's shim hands the same variables to the exec of `legion claude-bridge`, which Bun
// never runs, so the bridge reads shimwire.NotDumpableParentVariable and makes itself not dumpable
// (cmd/legion's becomeNotDumpable). Anywhere else, a gVisor pod and the controller's single-role
// form, the variable is taken out of the environment, so a value the daemon's start command or the
// launcher's own environment carried preloads nothing. shimwire.NotDumpableParentVariable is the
// shim's to set, and is taken out in both.
func agentPreloadEnv(env []string, preloads bool) []string {
	env = shimwire.WithoutEnv(env, shimwire.AgentPreloadVariable, shimwire.NotDumpableParentVariable)
	if !preloads {
		return env
	}
	return append(env, shimwire.AgentPreloadVariable+"="+AgentPreloadModule)
}

// sessionPeer is the Admit of one generation's session proxy when the session database names a
// writer audience (sessionproxy.Config.Admit): it decides which process may use the socket.
// It admits the launcher's own process, because the resume lookups (resumable, and sessionByID for
// a start that names its session by its id alone) and a Claude Code keeper (claudeKeeper) connect
// from it. Beside the launcher it admits one process of the generation: the agent of an Oh My Pi
// generation, and the bridge of a Claude Code one (`legion claude-bridge`, whose journal store
// connects from it), never Claude Code or anything else the bridge runs.
//
// The check finds that process in the process table, never from the process that connects: the
// generation's role-init (the manager's active child), its shim (roleShim), and the oldest direct
// child of the shim that runs the executable the start names (AgentExecutable). A command the
// agent runs, and Claude Code with every command it runs, is a descendant of that child and never
// a direct child of the shim, because a shim under role-init never makes itself a subreaper, so an
// orphan goes to role-init: only the controller pod's single-role shim is told to (reapingShim),
// and that form runs no session peer check. An orphan that runs `legion worker-shim` is younger
// than the real shim, and roleShim takes the oldest: a task's working copy's detached CodeGraph
// build, which the role-init takes over once the role's `legion working-copy` that started it
// exits, is one. The shim's other children (the secrets renewer, the jj of a workspace read, the
// CodeGraph warm-up) run other executables, and Oh My Pi's own helpers are the agent's children.
// While a start wrapper (`/bin/sh -c … legion-start`, and a Claude Code start's plugin selector
// after it) runs, the shim's child runs another executable, so nothing is pinned until the last
// wrapper's exec.
//
// The first connection whose check finds the process pins it, by its pid and its start time, under
// the check's own lock. Every later connection must come from that pid, and the pid must still
// have that start time, so a process that takes the pid after the pinned one ends is refused. In a
// microVM pod the pinned process must also not be dumpable, at each of its connections
// (requireNotDumpable). A table that cannot be read, a missing role-init, shim or pinned process,
// and a peer that is not the pin each refuse the connection, with an error that says why: the
// proxy logs it as the refusal's reason. The check never admits on an error.
type sessionPeer struct {
	m          *manager
	generation uint64
	// launcher is this process's pid.
	launcher int
	// role names the admitted process in each refusal: "agent", or "bridge" for a Claude Code
	// generation.
	role string
	// proc is the /proc the table is read from (peerProc). shim is the launcher's own executable,
	// which a role's shim runs, and agent is the executable that the start's AgentExecutable runs
	// after its exec.
	proc, shim, agent string

	// mu holds the pin: found is whether a check found the process, and pid and start are its pid
	// and start time.
	mu    sync.Mutex
	found bool
	pid   int
	start uint64
}

// newSessionPeer is the session peer check of command's generation, whose environment is env. A
// Claude Code start is one whose environment names claudelaunch.SessionVariable, as newClaudeKeeper
// reads it. Every start must name the executable of the process it admits as an absolute path
// (shimwire.LauncherStart.AgentExecutable): the agent's, or for a Claude Code start the bridge's,
// the `legion` the daemon's agent command runs. It is resolved once, here, and the launcher's own
// executable must be readable: without either no process could be admitted, so the start is
// refused rather than every connection of the generation, which for a Claude Code start would
// leave its journal on the pod's disk alone.
func newSessionPeer(m *manager, command shimwire.LauncherStart, env []string) (*sessionPeer, error) {
	p := &sessionPeer{m: m, generation: command.Generation, launcher: os.Getpid(), role: "agent", proc: peerProc}
	start := "an Oh My Pi start"
	if shimwire.EnvValue(env, claudelaunch.SessionVariable) != "" {
		p.role, start = "bridge", "a Claude Code start"
	}
	agent, err := resolveSessionExecutable(command.AgentExecutable, start, p.role)
	if err != nil {
		return nil, err
	}
	shim, err := launcherExecutable()
	if err != nil {
		return nil, fmt.Errorf("read the launcher's own executable, which a role's shim runs: %v", err)
	}
	p.shim, p.agent = shim, agent
	return p, nil
}

// resolveAgentExecutable returns the executable the start's Oh My Pi process runs after exec, by
// which the pod's classifier marks the agent (child.agent). A Claude Code start, identified by
// claudelaunch.SessionVariable, returns "", nil: the executable it names is its bridge's, a Legion
// process that the classifier marks no agent. An Oh My Pi start must name an absolute path in
// shimwire.LauncherStart.AgentExecutable.
func resolveAgentExecutable(command shimwire.LauncherStart, env []string) (string, error) {
	if shimwire.EnvValue(env, claudelaunch.SessionVariable) != "" {
		return "", nil
	}
	return resolveSessionExecutable(command.AgentExecutable, "an Oh My Pi start", "agent")
}

// resolveSessionExecutable is the executable that named, a start's AgentExecutable, runs after its
// exec, its links resolved (lookpath.ResolveSessionAgent). start and role name the start and the
// process in its errors: one that names none, and one that names a relative path.
func resolveSessionExecutable(named, start, role string) (string, error) {
	switch {
	case named == "":
		return "", fmt.Errorf("%s with the session writer token must name the %s's executable (agentExecutable), and this start names none", start, role)
	case !filepath.IsAbs(named):
		return "", fmt.Errorf("the %s's executable %q is not an absolute path", role, named)
	}
	resolved, err := lookpath.ResolveSessionAgent(named)
	if err != nil {
		return "", fmt.Errorf("resolve the %s's executable: %v", role, err)
	}
	return resolved, nil
}

// admit is the check itself (sessionproxy.Config.Admit).
func (p *sessionPeer) admit(peer sessionproxy.Peer) error {
	if peer.PID == p.launcher {
		return nil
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
		return fmt.Errorf("pid %d is not the %s of generation %d, which is pid %d", peer.PID, p.role, p.generation, p.pid)
	}
	start, err := memoryguard.ReadStartTime(p.proc, p.pid)
	if err != nil {
		return fmt.Errorf("read the start time of the %s of generation %d, pid %d: %v", p.role, p.generation, p.pid, err)
	}
	if start != p.start {
		return fmt.Errorf("pid %d is another process now: it started at %d, and the %s of generation %d started at %d",
			p.pid, start, p.role, p.generation, p.start)
	}
	if p.m.cfg.MicroVM {
		return p.requireNotDumpable()
	}
	return nil
}

// requireNotDumpable refuses the pinned process of a microVM pod's generation while it is still
// dumpable. A microVM guest has no Yama (requireTraceScope), so a process of the role, which runs
// as the pinned process's uid in its user namespace, could act as it through ptrace access to it:
// take its admitted connection (pidfd_getfd), read or write its memory or trace it. A process that
// is not dumpable refuses that access to every caller without CAP_SYS_PTRACE in its user
// namespace, which the role's processes lack (roleUID) and the launcher, which owns that
// namespace, holds, so the launcher still reads every file findAgent reads of it. pi-legion's
// preload makes the agent not dumpable (agentPreloadEnv), and the bridge makes itself so before
// its first connection. Such a process has its per-process files, status among them, owned by
// root, while its /proc/<pid> directory keeps the process's owner (task_dump_owner,
// fs/proc/base.c), so the process is not dumpable where the owners of the two differ. Both are read
// at each connection: an exec makes a process dumpable again and keeps its pid and its start time.
// The error names both paths and what each is owned by.
func (p *sessionPeer) requireNotDumpable() error {
	dir := filepath.Join(p.proc, strconv.Itoa(p.pid))
	status := filepath.Join(dir, "status")
	dirOwner, err := ownerOf(dir)
	if err != nil {
		return fmt.Errorf("read the owner of the %s of generation %d, pid %d: %v", p.role, p.generation, p.pid, err)
	}
	statusOwner, err := ownerOf(status)
	if err != nil {
		return fmt.Errorf("read the owner of the %s of generation %d, pid %d: %v", p.role, p.generation, p.pid, err)
	}
	if statusOwner == dirOwner {
		return fmt.Errorf("the %s of generation %d, pid %d, is still dumpable: %s is owned by uid %d and %s by uid %d,"+
			" where a process that is not dumpable has its status owned by root: a process of the role could then act as the %s"+
			" and use its connection to the session database", p.role, p.generation, p.pid, status, statusOwner, dir, dirOwner, p.role)
	}
	return nil
}

// ownerOf is the uid that owns path, a link followed. On every Unix build os.Stat answers a
// *syscall.Stat_t; anything else is refused, naming what it answered, rather than read as uid 0.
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

// findAgent is the generation's admitted process in the process table, its agent or its bridge:
// the oldest direct child of the shim of roleInit that runs the start's executable.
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
