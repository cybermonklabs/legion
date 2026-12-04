package launcher

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// newMemoryGuard builds the pod's memory guard from the classifier, the sink and the log the
// launcher gives it (serveMemoryGuard). It is memoryguard.New, held in a package variable so that a
// test can point the guard the launcher built at a fake /proc, cgroup directory, clock and
// Signaler, which memoryguard.Config takes, and keep the classifier and the sink the launcher gave
// it.
var newMemoryGuard = memoryguard.New

// newGuest builds a microVM pod's guest watch from the classifier, the sink and the log the
// launcher gives it (serveMemoryGuard). It is memoryguard.NewGuest, held in a package variable as
// newMemoryGuard is, so that a test can point the watch the launcher built at a fake /proc, cgroup
// directory and clock.
var newGuest = memoryguard.NewGuest

// guestSessionDrain is the guest watch's SessionDrain: how long after a role's session process
// leaves /proc a SIGKILL the role's processes show can still be its role-init's. The guest watch
// runs in a microVM pod, whose role-init is the child subreaper of the role's processes rather
// than the init of a PID namespace of the role's own. Once the shim has exited, role-init writes
// the shim's status, sends SIGTERM to every process of its subtree and drains for
// roleNamespaceDrain, asking whether any is left every namespaceReapPoll, so it sees the drain's
// end up to one poll and one pass over the container's /proc late, and then sends SIGKILL to each
// process left in its subtree, again until none is left (runRoleShim, roleinit_linux.go;
// killDescendants, process_linux.go). That lands milliseconds past the drain; the rest of the
// second is a margin for role-init running late under the memory pressure that raises the counter.
// A wider bound costs kills of that role left unnamed in a burst that starts within it after the
// departure, and a wrong name only within the one limit of the guest watch's rule ("What the sign
// does not show" in docs/kubernetes.md).
const guestSessionDrain = roleNamespaceDrain + time.Second

// controllerSessionDrain is the guest watch's SessionDrain in the controller's pod, whose launcher
// runs it in a microVM (INFRA-4567); stopGrace is Run's StopGrace, which Run has defaulted. The
// controller's pod has no role-init: once the shim has exited, the launcher, PID 1, drains the
// exited generation itself (cleanExitedGeneration, process.go): it sends SIGTERM over the
// container's processes, waits up to stopGrace for them to go, and then sends SIGKILL to each one
// left. So a SIGKILL the controller's processes show can be that drain's up to stopGrace after its
// session process leaves /proc, and the second past it is the margin guestSessionDrain gives
// role-init's kill to land.
func controllerSessionDrain(stopGrace time.Duration) time.Duration { return stopGrace + time.Second }

// containerInit is whether this launcher is its container's first process, PID 1 of the
// container's PID namespace, the one rule that also starts the orphan reaper (Run). Either form's
// classifier holds only there: PID 1 sees every process of the container and owns each one no
// role-init does (in the controller's pod, every one), the test database's postmaster is
// reparented to it, and a process under no role-init is no issue pod role's. A launcher run
// anywhere else (a test of cmd/legion, a launcher run by hand) shares its /proc with processes the
// classifier knows nothing of, and would end them. The clone's git lock sweep runs behind the same
// rule (serveGitLockSweep), since a pass removes a lock no process it sees holds open, and so
// does the pod's cache trimmer (serveVolumeTrim), since a sweep may delete a cache entry that no
// process it sees is using. It is a package variable so that a test of the guard, of the sweep
// or of the trimmer can stand its test process in for PID 1.
var containerInit = func() bool { return os.Getpid() == 1 }

// maxWaitingMemoryKills is the most reports of the guard's kills a role keeps while no connection
// can carry them. A role whose daemon stays away does not make PID 1 hold a report for every kill
// it makes in the meantime, and the guard's own line in the container's log keeps what a dropped
// report would have told the role.
const maxWaitingMemoryKills = 32

// serveMemoryGuard runs the pod's one memory watch and each role's sender of that watch's kill
// reports until ctx ends, and answers a channel closed once all of them have returned, so Run can
// wait for it as it waits for the test database's ticker (serveTestPG). Both of the launcher's
// forms run one, each with the classifier and the line writer of its form. An issue pod's
// (INFRA-3557) knows each process's role by the role-init above it (podClassifier), and its lines
// are the launcher's own, behind no role's prefix (roleLog.linef), because it watches every role's
// processes and the launcher's together. The controller pod's (INFRA-3531) has one role, which
// owns every process of the container (controllerClassifier), and its lines are that role's own
// (manager.logf): the container's log, where no line carries a prefix. Where the session database
// names a writer audience, the controller's pod runs the roles-dir form instead, whose role-init
// starts the controller's generation as it starts an issue pod role's, so its watch there is that
// form's: podClassifier, the roles log's lines and the role-init's drain, until the controller's
// first acknowledgement hands it the controller pod's settings (serve).
//
// The pod's kind is told by its role, not by the launcher's form: the controller's pod is the
// single-role form, or the roles-dir form whose one role is the controller (claim.RoleController,
// Config.Roles), and every other roles-dir launcher is an issue pod's. The guard of the
// controller's pod runs with memoryguard.Config.IssuePod false, in either form, and an issue pod's
// with it true, so the rules an issue pod's guard alone has never reach the controller's.
//
// The watch runs only where the launcher is the container's first process (containerInit). Any
// other launcher logs one line, through its form's writer, and runs none: no manager then holds a
// guard, so serve hands no settings on and no report is ever queued.
//
// Under gVisor the watch is the memory guard (INFRA-3557), which ends a process before the host
// kernel ends the whole sandbox. It runs at its pod's defaults from the start, before any role
// connects, so the pod is guarded while the daemon is away: an issue pod's at memoryguard.Defaults,
// an act share of 75; the controller pod's at an act share of 85, each what the daemon's
// configuration sends that kind of pod by default, in the single-role form at
// memoryguard.ControllerDefaults, with its wait of 1 second after a kill (INFRA-3531, R4), and in
// the roles-dir form at memoryguard.ControllerRolesDirStart, with an issue pod's wait of 5. Each
// role's acknowledgement then hands it the daemon's settings (serve). In a microVM pod
// (Config.runsGuest, the pod as built), an issue pod's (INFRA-3729) or the controller's
// (INFRA-4567), the pod's own kernel stops one process, so the guard is never built and no
// acknowledgement's settings reach one: the launcher logs one off line, through its form's writer,
// and runs the guest watch (memoryguard.Guest), which steers that kernel to the processes the guard
// would end, by its form's classifier, and reports each process it stopped through its form's sink,
// each report carrying one of the kernel's two causes, which serve sends where the acknowledgement
// carried KernelKills; the daemon sets it on the controller's acknowledgement as on an issue pod's.
// The watch's SessionDrain is its form's: guestSessionDrain in the roles-dir form, whose role-init
// drains a role, and controllerSessionDrain in the single-role form, whose launcher drains the one
// generation itself.
// A kill of a process in a role is reported to that role's manager, which sends it on that role's
// connection (queueMemoryKill). In the roles-dir form a kill of a process of no role, which has
// the watch's own `ended` line as a role's has, is reported to the pod's one queue of such reports
// (noRoleReports), which sends each once, marked as of no role, on the connection of a role whose
// acknowledgement says the daemon behind it knows that report (noRoleKills), so in an issue pod
// the daemon counts every kill a line of the pod's log names. In the single-role form every
// process is the controller's, so every kill is reported to its one manager. The controller's
// roles-dir form runs the issue pod's path, and the daemon never tells the controller's launcher
// that it knows a report of no role, so each such report there is dropped with a line.
func serveMemoryGuard(ctx context.Context, cfg Config, managers []*manager, pids *pidGuard) <-chan struct{} {
	done := make(chan struct{})
	singleRole := cfg.RolesDir == ""
	controllerPod := singleRole || slices.Equal(cfg.Roles, []string{string(claim.RoleController)})
	logf := managers[0].logf
	if !singleRole {
		logf = managers[0].log.linef
	}
	if !containerInit() {
		logf("launcher: memory guard: off reason=the launcher is pid %d, not the container's first process, so it neither sees nor owns every process of the container",
			os.Getpid())
		close(done)
		return done
	}
	var classify memoryguard.Classifier
	var sink func(memoryguard.Kill)
	var noRole *killReportQueue
	start := memoryguard.Defaults()
	switch {
	case singleRole:
		start = memoryguard.ControllerDefaults()
	case controllerPod:
		start = memoryguard.ControllerRolesDirStart()
	}
	drain := guestSessionDrain
	if singleRole {
		classify = newControllerClassifier(managers[0], pids).classify
		sink = func(k memoryguard.Kill) { managers[0].queueMemoryKill(k.LauncherMemoryKill) }
		drain = controllerSessionDrain(cfg.StopGrace)
	} else {
		byRole := make(map[string]*manager, len(managers))
		for _, m := range managers {
			byRole[m.role] = m
		}
		noRole = newNoRoleReports(managers, logf)
		for _, m := range managers {
			m.noRoleReports = noRole
		}
		classify = newPodClassifier(cfg.RolesDir, managers, pids).classify
		sink = func(k memoryguard.Kill) {
			if m := byRole[k.Role]; m != nil {
				m.queueMemoryKill(k.LauncherMemoryKill)
				return
			}
			noRole.queue(k.LauncherMemoryKill)
		}
	}
	var watch func(context.Context)
	if cfg.runsGuest() {
		logf("launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process")
		watch = newGuest(memoryguard.GuestConfig{Classify: classify, Sink: sink, Logf: logf, SessionDrain: drain}).Run
	} else {
		guard := newMemoryGuard(memoryguard.Config{Classify: classify, Sink: sink, Logf: logf, Start: start, IssuePod: !controllerPod})
		for _, m := range managers {
			m.memoryGuard = guard
		}
		watch = guard.Run
	}
	var running sync.WaitGroup
	for _, m := range managers {
		m.memoryReports.wake = make(chan struct{}, 1)
		running.Add(1)
		go func() {
			defer running.Done()
			m.memoryReports.sendUntil(ctx)
		}()
	}
	if noRole != nil {
		running.Add(1)
		go func() {
			defer running.Done()
			noRole.sendUntil(ctx)
		}()
	}
	running.Add(1)
	go func() {
		defer running.Done()
		watch(ctx)
	}()
	go func() {
		running.Wait()
		close(done)
	}()
	return done
}

// The arguments the classifier knows Legion's and the agents' own processes by. Each is matched
// only at the place in the tree its process holds (podClassifier.classify,
// controllerClassifier.classify), never on its own.
const (
	// shimArgument is a role's shim, `legion worker-shim`.
	shimArgument = "worker-shim"
	// ompHelperPrefix starts the first argument of each helper Oh My Pi starts from its own
	// executable. ompEvalKernel is the one such helper the guard may end: the kernel of Oh My
	// Pi's JavaScript eval tool runs the code the agent writes, as a Python kernel does, so its
	// memory is the agent's work and not Oh My Pi's own.
	ompHelperPrefix = "__omp_worker_"
	ompEvalKernel   = "__omp_worker_js_eval_process"
	// claudeBridgeArgument is a Claude Code role's agent, `legion claude-bridge -- claude …`
	// (claudelaunch.Argv), whose child is `claude`; claudeMCPServerSuffix ends the first
	// argument of Claude Code's MCP server, `bun <plugin dir>/dist/envoy-channel.js`
	// (claudelaunch.MCPConfig).
	claudeBridgeArgument  = "claude-bridge"
	claudeMCPServerSuffix = "/claude-envoy/dist/envoy-channel.js"
)

// podClassifier is the issue pod's memoryguard.Classifier: which processes the guard must spare,
// and whose role each process is. A process is known by its place in the process tree first and by
// its executable and arguments second, so a program that copies the name of one of these processes
// (an `omp` or a `worker-shim` the agent's own command runs) is not spared for it.
//
// It spares, outside every role, the launcher itself, each process the launcher holds (pidGuard:
// the test database's script, the leak-check install's run of the check, each cache trimmer
// sweep's deleter) with its descendants, and the test database's server with its backends, since
// ending one backend makes the postmaster end and restart every backend, which stops every role's
// test database at once. In each role it spares the role-init itself, not its
// descendants; the shim, the oldest direct child of the role-init that is this binary run as
// `worker-shim` (an orphan the role leaves is adopted by the role-init too); every direct child of
// the shim but the CodeGraph warm-up (codegraphWarmUp), which is the agent before and after its
// start wrapper execs it, the secrets renewer and the working copy's adoption, and never an orphan,
// since a shim under role-init adopts none (only the controller pod's single-role shim reaps
// orphans, reapingShim, and its classifier tells them from the shim's own, shimOwnChildren); Oh My
// Pi's helpers but its eval kernel, each reached from the agent through a chain of helpers; and a
// Claude Code role's `claude` and its MCP server. The warm-up and all it starts may be ended: the
// shim starts it during the agent's session load (warmCodegraph, internal/shim), its end ends no
// session, and the next start runs it again or finds the index its last build left.
//
// A process is the role's whose role-init is its ancestor by the parent chain, else the role's
// whose role-init shares its PID namespace where that namespace is not the launcher's own, else no
// role's. The ancestor comes first because a process can make a PID namespace of its own inside a
// role (a sandboxed Chromium does), which the namespace alone would read as no role's; in a gVisor
// pod, where each role-init is the init of a PID namespace of the role's own, the namespace
// catches a role's process reparented out of the role-init's subtree. A microVM pod's role-init
// runs in the launcher's PID namespace (roleNamespaceAttr), which the launcher's own processes, a
// `kubectl exec` shell and the orphans PID 1 adopts share with every role, so there the ancestor
// alone decides: role-init is the child subreaper of the role's processes, so none leaves its
// subtree while it lives, and a process outside every role-init's subtree is no role's.
//
// It marks as a session process (memoryguard.Class.Session), whose end ends its role's session,
// each role-init, its shim, and every direct child of the shim: the agent (a Claude Code role's
// bridge), and the shim's other children, which no place in the tree tells from it (the secrets
// renewer, the working copy's adoption, the CodeGraph warm-up). That superset of the agent costs
// kills left unnamed, and a wrong name only within the one limit of the guest watch's rule ("What
// the sign does not show" in docs/kubernetes.md). Nothing below the agent is one: an Oh My Pi
// helper can end alone.
//
// It marks as the agent (memoryguard.Class.Agent) one process of each role at most, by the session
// peer's rule (sessionPeer.findAgent, roleAgent): the oldest direct child of the role's shim that
// runs the agent executable of the role's running generation (child.agent), the start's
// AgentExecutable with its links resolved. So a start wrapper that has not exec'd yet runs
// another executable and is no agent, and once it has the agent is that process. A Claude Code
// start has no agent executable, and so no agent: its shim's child is `legion claude-bridge`, a
// Legion process, and the `claude` the bridge runs is Claude Code's, not Oh My Pi's. Nothing else
// is an agent: not the CodeGraph warm-up, the secrets renewer, the working copy's adoption, an Oh My
// Pi helper, its eval kernel, a process the launcher holds, the test database, a role-init, a shim,
// a command, nor a command or an orphan that runs the agent's executable, which is never the
// shim's direct child; a process whose executable does not read is none either. The agent stays
// protected, as every direct child of the shim but the warm-up is.
//
// It keeps nothing a scan changes: each role-init is read under its manager's lock and the
// launcher's own children under the pid guard's lock, at each scan, so the guard's loop and its
// hourly scan may ask it at the same time.
type podClassifier struct {
	// launcher is this process, and exe its executable as /proc/self/exe reads it, once: a role's
	// shim is this same binary.
	launcher int
	exe      string
	// testPGData is the test database's data directory, where its postmaster and every backend
	// run, both as the launcher names it and with the links in the roles directory's path
	// resolved, since a cwd link reads the resolved path (the image's /var/run is a link to
	// /run).
	testPGData []string
	managers   []*manager
	pids       *pidGuard
}

// newPodClassifier is the classifier of the pod whose roles directory is rolesDir, whose roles
// managers serve and whose launcher holds pids.
func newPodClassifier(rolesDir string, managers []*manager, pids *pidGuard) *podClassifier {
	exe, _ := os.Readlink("/proc/self/exe")
	data := filepath.Join(testPGDir(rolesDir), "data")
	paths := []string{data}
	if resolved, err := filepath.EvalSymlinks(rolesDir); err == nil {
		if again := filepath.Join(testPGDir(resolved), "data"); again != data {
			paths = append(paths, again)
		}
	}
	return &podClassifier{launcher: os.Getpid(), exe: exe, testPGData: paths, managers: managers, pids: pids}
}

// runningRole is one role's running generation: the role-init that is the first process of its
// namespaces, and the generation's agent executable (child.agent), "" where it has none.
type runningRole struct {
	pid   int
	role  string
	agent string
}

// classify is the classifier itself (memoryguard.Classifier).
func (c *podClassifier) classify(t *memoryguard.Table) map[int]memoryguard.Class {
	c.pids.mu.Lock()
	held := c.pids.held()
	c.pids.mu.Unlock()
	var inits []runningRole
	for _, m := range c.managers {
		m.mu.Lock()
		if m.child != nil {
			inits = append(inits, runningRole{pid: m.child.pid, role: m.role, agent: m.child.agent})
		}
		m.mu.Unlock()
	}

	protected := map[int]bool{c.launcher: true}
	session := map[int]bool{}
	agents := map[int]bool{}
	// The launcher's own children and the test database, each with every process under it.
	whole := held
	for _, p := range t.Children(c.launcher) {
		if filepath.Base(p.Exe) == "postgres" && c.isTestPG(t, p.PID) {
			whole = append(whole, p.PID)
		}
	}
	protectTrees(t, whole, protected)

	// A role-init in the launcher's own PID namespace, a microVM pod's, gives no role by its
	// namespace: every process of the pod is in it.
	launcherNamespace := ""
	if launcher, ok := t.Get(c.launcher); ok {
		launcherNamespace = launcher.PIDNamespace
	}
	byInit := make(map[int]string, len(inits))
	byNamespace := make(map[string]string, len(inits))
	for _, ri := range inits {
		init, ok := t.Get(ri.pid)
		if !ok {
			continue
		}
		byInit[init.PID] = ri.role
		if init.PIDNamespace != "" && init.PIDNamespace != launcherNamespace {
			byNamespace[init.PIDNamespace] = ri.role
		}
		protected[init.PID] = true
		session[init.PID] = true
		shim := roleShim(t, init, c.exe)
		if shim == nil {
			continue
		}
		protected[shim.PID] = true
		session[shim.PID] = true
		for _, agent := range t.Children(shim.PID) {
			session[agent.PID] = true
			if codegraphWarmUp(agent) {
				continue
			}
			protectAgent(t, agent, protected)
		}
		if agent := roleAgent(t, shim, ri.agent); agent != nil && !codegraphWarmUp(agent) {
			agents[agent.PID] = true
		}
	}

	processes := t.Processes()
	classes := make(map[int]memoryguard.Class, len(processes))
	for _, p := range processes {
		role, found := ancestorRole(t, p, byInit, len(processes))
		if !found {
			role = byNamespace[p.PIDNamespace]
		}
		if class := (memoryguard.Class{Role: role, Protected: protected[p.PID], Session: session[p.PID], Agent: agents[p.PID]}); class != (memoryguard.Class{}) {
			classes[p.PID] = class
		}
	}
	return classes
}

// protectTrees spares each of roots and every process under it. It takes each pid once: the scan
// reads one process at a time, so a pid reused between two reads can make the parent links a loop.
func protectTrees(t *memoryguard.Table, roots []int, protected map[int]bool) {
	for seen := map[int]bool{}; len(roots) > 0; {
		pid := roots[0]
		roots = roots[1:]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		protected[pid] = true
		for _, child := range t.Children(pid) {
			roots = append(roots, child.PID)
		}
	}
}

// controllerClassifier is the controller pod's memoryguard.Classifier (INFRA-3531): which
// processes the guard must spare, and whose role each process is. The controller's pod has no
// role-init: the launcher is PID 1 of the controller's container, and its generation is the shim
// itself, started in the container's own namespaces (manager.command). A process is known by its
// place in the tree first and by its executable and arguments second, as podClassifier knows one,
// so a program that copies the name or the arguments of a protected one anywhere else in the tree
// (an `omp` copy or a helper's argument under another executable below the agent, a `worker-shim`
// that is not the manager's generation) is not spared for it.
//
// It spares the launcher itself; each process the launcher holds (pidGuard) with its descendants;
// the shim, the manager's running generation, only while that process
// is this binary run as `worker-shim`, since the manager keeps its generation's pid until its wait
// is done with it, and once the shim is reaped the kernel may give that pid to another process;
// and each of the shim's own children with what is the agent's own under it (protectAgent): the
// agent before and after its start wrapper execs it, Oh My Pi's helpers but its eval kernel, and
// the secrets renewer and its keygen, which are Legion's own by construction (shimOwnChildren). A
// command the agent runs is the agent's child, never the shim's; one it leaves behind becomes the
// shim's child, since this pod's shim reaps orphans (reapingShim), and stays the controller's work
// as it was when the launcher adopted it.
//
// Every process of the container is the controller's, protected or not: no other role runs
// there, so a kill of an orphan the launcher or the shim adopted, or of a process a `kubectl exec`
// started under no shim, is reported to the controller as a kill of its agent's command is, and
// every line of the guard's names the manager's role.
//
// It marks as a session process (memoryguard.Class.Session) the shim and each of the shim's own
// children, as podClassifier marks a role's (the controller's pod has no role-init): the agent
// and the shim's other children, which no place in the tree tells from it. Only the guest watch
// reads the mark, which a microVM controller pod's launcher runs over this classifier
// (serveMemoryGuard, INFRA-4567); the guard a gVisor controller pod's launcher runs ignores it.
//
// It keeps nothing a scan changes: the shim's pid is read under the manager's lock and the
// launcher's own children under the pid guard's lock, at each scan, so the guard's loop and its
// hourly scan may ask it at the same time.
type controllerClassifier struct {
	// launcher is this process, and exe its executable as /proc/self/exe reads it, once: the shim
	// is this same binary.
	launcher int
	exe      string
	manager  *manager
	pids     *pidGuard
}

// newControllerClassifier is the classifier of the controller's pod, whose one role m serves and
// whose launcher holds pids.
func newControllerClassifier(m *manager, pids *pidGuard) *controllerClassifier {
	exe, _ := os.Readlink("/proc/self/exe")
	return &controllerClassifier{launcher: os.Getpid(), exe: exe, manager: m, pids: pids}
}

// classify is the classifier itself (memoryguard.Classifier).
func (c *controllerClassifier) classify(t *memoryguard.Table) map[int]memoryguard.Class {
	c.pids.mu.Lock()
	held := c.pids.held()
	c.pids.mu.Unlock()
	shimPID := 0
	c.manager.mu.Lock()
	if c.manager.child != nil {
		shimPID = c.manager.child.pid
	}
	c.manager.mu.Unlock()

	protected := map[int]bool{c.launcher: true}
	session := map[int]bool{}
	protectTrees(t, held, protected)
	if shim, ok := t.Get(shimPID); ok && isShim(c.exe, shim) {
		protected[shim.PID] = true
		session[shim.PID] = true
		for _, agent := range shimOwnChildren(t, shim) {
			session[agent.PID] = true
			protectAgent(t, agent, protected)
		}
	}

	processes := t.Processes()
	classes := make(map[int]memoryguard.Class, len(processes))
	for _, p := range processes {
		classes[p.PID] = memoryguard.Class{Role: c.manager.role, Protected: protected[p.PID], Session: session[p.PID]}
	}
	return classes
}

// shimOwnChildren are the direct children of shim that the shim started itself. The controller
// pod's single-role shim, the one shim this classifier reads, reaps orphans (reapOrphansFlag,
// which reapingShim gives it), so it also has for direct children the orphans its tree leaves,
// which nothing in the tree tells from its own but their age and their executable: its own are
// the agent, the oldest direct child that is not the secrets binary, since an orphan descends from
// the agent's commands and so is younger than the agent, and the secrets keygen and renewer, the
// executable the shim's shimwire.AgentSecretsBinFlag names run as shimwire.AgentSecretsKeygen or
// shimwire.AgentSecretsRenew. Any other direct child is an orphan the shim adopted. An orphan that
// runs that executable as either task is taken for the shim's own: that is the rule's cost.
func shimOwnChildren(t *memoryguard.Table, shim *memoryguard.Process) []*memoryguard.Process {
	children := t.Children(shim.PID)
	options := shim.Args
	if end := slices.Index(options, "--"); end >= 0 {
		options = options[:end]
	}
	secrets := flagValue(options, "--"+shimwire.AgentSecretsBinFlag)
	resolved := secrets
	if secrets != "" {
		if path, err := filepath.EvalSymlinks(secrets); err == nil {
			resolved = path
		}
	}
	var own []*memoryguard.Process
	agent := false
	for _, p := range children {
		task := argument(p, 1)
		switch {
		case secrets != "" && p.Exe != "" && (p.Exe == secrets || p.Exe == resolved) && (task == shimwire.AgentSecretsKeygen || task == shimwire.AgentSecretsRenew):
			own = append(own, p)
		case !agent:
			agent = true
			own = append(own, p)
		}
	}
	return own
}

// flagValue is the value of the flag name among a command's options, written as `name value` or
// `name=value`, and "" where they hold none.
func flagValue(options []string, name string) string {
	for i, option := range options {
		if option == name && i+1 < len(options) {
			return options[i+1]
		}
		if value, ok := strings.CutPrefix(option, name+"="); ok {
			return value
		}
	}
	return ""
}

// protectAgent spares agent, a direct child of the shim (a role's in an issue pod, the one
// generation in the controller's), and what runs under it that is the agent's own rather than its
// work: under a Claude Code bridge, `claude` and its MCP server; under Oh My Pi, every helper
// reached from the agent through a chain of helpers, since a helper starts helpers of its own (the
// daemon broker starts the LSP multiplexer). What a helper runs that is no helper (the
// multiplexer's gopls), the eval kernel wherever it runs with all it starts, and a helper's name
// under the agent's command, which no chain of helpers reaches, stay the agent's work.
func protectAgent(t *memoryguard.Table, agent *memoryguard.Process, protected map[int]bool) {
	protected[agent.PID] = true
	if argument(agent, 1) == claudeBridgeArgument {
		for _, p := range t.Children(agent.PID) {
			protected[p.PID] = true
			for _, server := range t.Children(p.PID) {
				if strings.HasSuffix(argument(server, 1), claudeMCPServerSuffix) {
					protected[server.PID] = true
				}
			}
		}
		return
	}
	// The walk goes down from the agent through helpers alone and takes each pid once: the scan
	// reads one process at a time, so a pid reused between two reads can make the parent links a
	// loop.
	parents := []int{agent.PID}
	for seen := map[int]bool{agent.PID: true}; len(parents) > 0; {
		parent := parents[0]
		parents = parents[1:]
		for _, p := range t.Children(parent) {
			if !seen[p.PID] && ompHelper(agent, p) {
				seen[p.PID] = true
				protected[p.PID] = true
				parents = append(parents, p.PID)
			}
		}
	}
}

// codegraphWarmUp is whether p, a direct child of a role's shim, is the CodeGraph warm-up rather
// than the agent: the image's `codegraph` command (runCodegraph, internal/workspace), a shell
// script that execs its bundled node on lib/dist/bin/codegraph.js, so the warm-up reads as that
// script under its shell until the exec (argument 1 is the script, or argument 0 where it runs as
// itself) and as node on codegraph.js after it. Each is matched by a whole base name, `codegraph`
// or `codegraph.js`, never by a part of one, so an agent whose arguments name the CodeGraph plugin
// (`pi-codegraph`) is not taken for the warm-up. `codegraph.js` counts only in a process whose
// argument 0 is node: the script's exec puts it after node's own flags (argument 4 at
// /opt/codegraph/bin/codegraph's exec), so no place in the arguments tells it, and an agent's
// command line holds words a deployment writes, its role's model after `--model` among them,
// which may end in `/codegraph.js`.
func codegraphWarmUp(p *memoryguard.Process) bool {
	node := filepath.Base(argument(p, 0)) == "node"
	for i, arg := range p.Args {
		if base := filepath.Base(arg); (base == "codegraph" && i <= 1) || (base == "codegraph.js" && node) {
			return true
		}
	}
	return false
}

// isTestPG is whether pid, a direct child of the launcher whose executable is a postgres, runs in
// the test database's data directory, as the postmaster `pg_ctl` leaves behind does.
func (c *podClassifier) isTestPG(t *memoryguard.Table, pid int) bool {
	cwd, err := t.Cwd(pid)
	return err == nil && slices.Contains(c.testPGData, cwd)
}

// roleShim is the shim of the role whose role-init is init: the oldest direct child of init that
// is exe run as `worker-shim` (isShim), where exe is the launcher's own executable, since a role's
// shim is the launcher's binary. Any younger one is an orphan of the role's that the role-init
// adopted, as the init of a gVisor role's PID namespace or the child subreaper of a microVM role's
// processes, and whatever it calls itself it is the role's work. It is the one rule for the shim:
// the pod's classifier (podClassifier.classify) and a generation's session peer check
// (sessionPeer) both call it. With no exe, which a launcher that cannot read its own executable
// has, no process is the shim.
func roleShim(t *memoryguard.Table, init *memoryguard.Process, exe string) *memoryguard.Process {
	for _, p := range t.Children(init.PID) {
		if isShim(exe, p) {
			return p
		}
	}
	return nil
}

// roleAgent is the agent of the role whose shim is shim: the oldest direct child of shim whose
// executable, as its exe link reads it, is exe, the generation's agent executable with its links
// resolved (resolveAgentExecutable). It is the one rule for the agent, the session peer's. With no
// exe, which a Claude Code start and a start that names no agent executable have, no process is the
// agent, and neither is a process whose exe link did not read.
func roleAgent(t *memoryguard.Table, shim *memoryguard.Process, exe string) *memoryguard.Process {
	if exe == "" {
		return nil
	}
	for _, p := range t.Children(shim.PID) {
		if p.Exe == exe {
			return p
		}
	}
	return nil
}

// isShim is whether p is a role's shim: exe, the launcher's own executable where it could be read,
// run as `worker-shim`.
func isShim(exe string, p *memoryguard.Process) bool {
	return exe != "" && p.Exe == exe && argument(p, 1) == shimArgument
}

// ompHelper is whether p, a child of agent (a direct child of the shim) or of one of agent's
// helpers, is one of Oh My Pi's own helpers: the agent's executable run with a helper's first
// argument other than the eval kernel's.
func ompHelper(agent, p *memoryguard.Process) bool {
	first := argument(p, 1)
	return p.Exe != "" && p.Exe == agent.Exe && strings.HasPrefix(first, ompHelperPrefix) && first != ompEvalKernel
}

// argument is p's argument i, "" where it has none.
func argument(p *memoryguard.Process, i int) string {
	if i < len(p.Args) {
		return p.Args[i]
	}
	return ""
}

// ancestorRole is the role whose role-init is p or one of p's ancestors by the parent chain. A
// chain longer than the table's processes is one a pid reused between two reads of the scan made
// into a loop, and has no role-init.
func ancestorRole(t *memoryguard.Table, p *memoryguard.Process, byInit map[int]string, bound int) (string, bool) {
	for q, steps := p, 0; q != nil && steps <= bound; steps++ {
		if role, ok := byInit[q.PID]; ok {
			return role, true
		}
		q, _ = t.Get(q.PPID)
	}
	return "", false
}

// queueMemoryKill queues a role's report without waiting for its connection.
func (m *manager) queueMemoryKill(report shimwire.LauncherMemoryKill) {
	m.memoryReports.queue(report)
}

// killReportQueue is one queue of the memory guard's kill reports that wait for a connection that
// can carry them, oldest first, at most maxWaitingMemoryKills of them: a role's own
// (manager.memoryReports, newRoleReports), or an issue pod's one queue of the reports of processes
// of no role (newNoRoleReports). It sends one report at a time, on the connection its carrier
// selects, and writes its own lines, each named by its label.
type killReportQueue struct {
	label killReportLabel
	// carrier is called under mu: it gives the connection the head goes on, or no connection
	// and the reason that none of the connections up can carry a report, or neither while no
	// connection is up.
	carrier func() (*shimwire.Writer, string)
	// refuses is called under mu with the carrier, for the head the carrier's connection would
	// carry: the reason that connection cannot carry this one report, though it carries others,
	// or "" where it can. It is nil where a connection that carries one report carries each.
	refuses func(report shimwire.LauncherMemoryKill) string
	// logf writes one line, which linef formats.
	logf func(format string, args ...any)
	// wake tells the sender (sendUntil) that a report was queued. It is nil where no sender
	// runs (serveMemoryGuard).
	wake chan struct{}
	// send lets one sendWaiting write at a time, so the reports go in order.
	send sync.Mutex
	// mu guards kills and sending. It is the role's own lock for a role's queue, which also
	// guards the connection the carrier reads, so the carrier and the head are selected
	// together.
	mu *sync.Mutex
	// kills are the reports no connection has carried yet, oldest first, and sending is the
	// sequence of the one whose write is underway, 0 while none is.
	kills   []shimwire.LauncherMemoryKill
	sending uint64
}

// killReportLabel is what a queue's lines say of the reports it holds. A role's queue writes no
// role, since the role's prefix in the log names it. The pod's queue of the reports of processes
// of no role (noRole) writes role=none after the pid, and marks each report it queues as of no
// role (shimwire.LauncherMemoryKill.NoRole).
type killReportLabel struct {
	// noRole is whether the queue holds the reports of processes of no role.
	noRole bool
	// kept is why a full queue drops its oldest report, and next is the connection that carries
	// a report whose write failed.
	kept, next string
}

// role is what the lines write after the pid: " role=none" for the queue of no role, and nothing
// for a role's.
func (l killReportLabel) role() string {
	if l.noRole {
		return " role=none"
	}
	return ""
}

var (
	roleReportLabel = killReportLabel{
		kept: "reports already wait for a connection, the most a role keeps",
		next: "the next connection carries it",
	}
	noRoleReportLabel = killReportLabel{
		noRole: true,
		kept:   "reports of no role already wait for a connection, the most the pod keeps",
		next:   "the next connection that can carry it does",
	}
)

// newRoleReports is the queue of the kill reports of m's processes: under m's lock, with m's
// connection as its carrier (manager.reportCarrier), each report checked against it
// (manager.reportRefuses), and its lines in m's log.
func newRoleReports(m *manager) killReportQueue {
	return killReportQueue{label: roleReportLabel, carrier: m.reportCarrier, refuses: m.reportRefuses, logf: m.logf, mu: &m.mu}
}

// queue takes the watch's report of a process it stopped, marks it as of no role where the queue
// holds those, and wakes the queue's sender. It is the watch's sink, and runs on the watch's loop,
// so it never waits for a connection: where the queue is full it drops the oldest report, or the
// next oldest while a write of the head is underway, since that write may still succeed.
func (q *killReportQueue) queue(report shimwire.LauncherMemoryKill) {
	report.NoRole = q.label.noRole
	q.mu.Lock()
	var dropped shimwire.LauncherMemoryKill
	full := len(q.kills) >= maxWaitingMemoryKills
	if full {
		i := 0
		if q.kills[0].Sequence == q.sending {
			i = 1
		}
		dropped = q.kills[i]
		q.kills = slices.Delete(q.kills, i, i+1)
	}
	q.kills = append(q.kills, report)
	q.mu.Unlock()
	if full {
		q.linef("launcher: memory guard: report dropped sequence=%d pid=%d%s reason=%d %s",
			dropped.Sequence, dropped.PID, q.label.role(), maxWaitingMemoryKills, q.label.kept)
	}
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// sendUntil sends the waiting reports each time the watch queues one, until ctx ends. A new
// connection also sends them (manager.openMemoryReports).
func (q *killReportQueue) sendUntil(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.wake:
			q.sendWaiting()
		}
	}
}

// sendWaiting writes the waiting reports, oldest first: it selects the carrier with the head under
// the queue's lock and writes outside it. A failed write leaves the head for the next connection.
// Where no connection that is up can carry a report (the carrier gives a reason), each waiting
// report is dropped with a line; where none is up, they wait. A head the carrier's connection
// cannot carry alone (refuses gives a reason) is dropped with a line, and the reports behind it
// still go on that connection.
func (q *killReportQueue) sendWaiting() {
	q.send.Lock()
	defer q.send.Unlock()
	for {
		q.mu.Lock()
		if len(q.kills) == 0 {
			q.mu.Unlock()
			return
		}
		writer, reason := q.carrier()
		if writer == nil {
			if reason == "" {
				q.mu.Unlock()
				return
			}
			dropped := q.kills
			q.kills = nil
			q.mu.Unlock()
			for _, report := range dropped {
				q.linef("launcher: memory guard: report dropped sequence=%d pid=%d%s reason=%s", report.Sequence, report.PID, q.label.role(), reason)
			}
			return
		}
		report := q.kills[0]
		if q.refuses != nil {
			if reason := q.refuses(report); reason != "" {
				q.kills = slices.Delete(q.kills, 0, 1)
				q.mu.Unlock()
				q.linef("launcher: memory guard: report dropped sequence=%d pid=%d%s reason=%s", report.Sequence, report.PID, q.label.role(), reason)
				continue
			}
		}
		q.sending = report.Sequence
		q.mu.Unlock()
		err := writer.WriteFrame(report)
		q.mu.Lock()
		q.sending = 0
		if err == nil {
			q.kills = slices.Delete(q.kills, 0, 1)
		}
		q.mu.Unlock()
		if err != nil {
			q.linef("launcher: memory guard: report unsent sequence=%d pid=%d%s reason=%v; %s", report.Sequence, report.PID, q.label.role(), err, q.label.next)
			return
		}
	}
}

// linef writes one line of the queue's through logf. It formats the line itself, so go vet checks
// each format the queue writes against its arguments, which it cannot do through a func value.
func (q *killReportQueue) linef(format string, args ...any) {
	q.logf("%s", fmt.Sprintf(format, args...))
}

// openMemoryReports attaches writer for this role's kill reports after its state frame and flushes
// queued reports (plus noRoleReports when present). carried (MemoryGuard or KernelKills), noRole
// (NoRoleKills) and agentKills (AgentKills) come from shimwire.LauncherHelloAck; reports that an
// active connection cannot carry are dropped with a log line rather than sent.
func (m *manager) openMemoryReports(writer *shimwire.Writer, carried, noRole, agentKills bool) {
	m.mu.Lock()
	m.reportWriter, m.reportsCarried, m.reportsNoRole, m.reportsAgentKills = writer, carried, noRole, agentKills
	m.mu.Unlock()
	m.memoryReports.sendWaiting()
	if m.noRoleReports != nil {
		m.noRoleReports.sendWaiting()
	}
}

// reportCarrier is the role's queue's carrier (newRoleReports), which the queue calls under mu:
// the role's connection where its acknowledgement says the daemon behind it knows the report, and
// while a connection that does not is up, the reason it cannot carry one. An older acknowledgement
// carries no kill reports.
func (m *manager) reportCarrier() (*shimwire.Writer, string) {
	if m.reportWriter == nil || m.reportsCarried {
		return m.reportWriter, ""
	}
	if m.cfg.runsGuest() {
		return nil, "this connection's acknowledgement carries no kernelKills, so the daemon behind it may not know the report"
	}
	return nil, "this connection's acknowledgement carries no memory guard settings, so the daemon behind it may not know the report"
}

// reportRefuses is the role's queue's check of each report against the connection its carrier
// gives (newRoleReports), which the queue calls under mu with the carrier. A report of the role's
// agent (shimwire.MemoryKillCauseGuardAgent) goes only on a connection whose own acknowledgement
// carried AgentKills: a daemon built before that cause refuses it
// (shimwire.LauncherMemoryKill.Validate) and would tell the role nothing. On any other connection
// it is dropped, with the line every report dropped for its connection's acknowledgement has, and
// the reports behind it that the connection carries still go. Each report is checked against the
// connection that sends it, so one queued across a reconnect goes by the new connection's
// acknowledgement.
func (m *manager) reportRefuses(report shimwire.LauncherMemoryKill) string {
	if report.Cause == shimwire.MemoryKillCauseGuardAgent && !m.reportsAgentKills {
		return "this connection's acknowledgement carries no agentKills, so the daemon behind it may not know the report"
	}
	return ""
}

// newNoRoleReports builds the pod's shared queue for shimwire.LauncherMemoryKill.NoRole reports
// (capacity maxWaitingMemoryKills). Reports wait while no role connection is up, send once oldest
// first on the first manager in managers whose connection supports NoRoleKills
// (shimwire.LauncherHelloAck.NoRoleKills), or drop with a log line via logf when connections are up
// but none carries NoRoleKills. The queue's lock always precedes any manager lock (noRoleCarrier).
func newNoRoleReports(managers []*manager, logf func(format string, args ...any)) *killReportQueue {
	return &killReportQueue{
		label:   noRoleReportLabel,
		carrier: func() (*shimwire.Writer, string) { return noRoleCarrier(managers) },
		logf:    logf,
		wake:    make(chan struct{}, 1),
		mu:      new(sync.Mutex),
	}
}

// noRoleCarrier is the carrier of the pod's queue of no role (newNoRoleReports): the first
// connection of managers that knows reports of no role, or the reason to drop the reports where
// connections are up but none knows them. With no connection up it gives no reason.
func noRoleCarrier(managers []*manager) (*shimwire.Writer, string) {
	up := false
	for _, m := range managers {
		m.mu.Lock()
		writer, noRole := m.reportWriter, m.reportsNoRole
		m.mu.Unlock()
		if writer == nil {
			continue
		}
		if noRole {
			return writer, ""
		}
		up = true
	}
	if up {
		return nil, "no connection's acknowledgement says the daemon behind it knows a report of a process of no role (noRoleKills)"
	}
	return nil, ""
}
