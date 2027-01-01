package launcher

import (
	"cmp"
	"context"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const guestSessionDrain = roleNamespaceDrain + time.Second

func controllerSessionDrain(stopGrace time.Duration) time.Duration { return stopGrace + time.Second }

func (c Config) firstProcess() bool {
	if c.containerInit != nil {
		return c.containerInit()
	}
	return os.Getpid() == 1
}

func (c Config) buildMemoryGuard(guard memoryguard.Config) *memoryguard.Guard {
	if c.newMemoryGuard != nil {
		return c.newMemoryGuard(guard)
	}
	return memoryguard.New(guard)
}

func (c Config) buildGuest(guest memoryguard.GuestConfig) *memoryguard.Guest {
	if c.newGuest != nil {
		return c.newGuest(guest)
	}
	return memoryguard.NewGuest(guest)
}

func (c Config) buildCensus(census memoryguard.CensusConfig) *memoryguard.Census {
	if c.newCensus != nil {
		return c.newCensus(census)
	}
	return memoryguard.NewCensus(census)
}

const maxWaitingMemoryKills = 32

func serveMemoryGuard(ctx context.Context, cfg Config, managers []*manager, pids *pidGuard) <-chan struct{} {
	done := make(chan struct{})
	singleRole := cfg.RolesDir == ""
	controllerPod := singleRole || slices.Equal(cfg.Roles, []string{string(claim.RoleController)})
	logf := managers[0].logf
	if !singleRole {
		logf = managers[0].log.linef
	}
	if !cfg.firstProcess() {
		logf("launcher: memory guard: off reason=the launcher is pid %d, not the container's first process, so it neither sees nor owns every process of the container",
			os.Getpid())
		close(done)
		return done
	}
	var classify memoryguard.Classifier
	var sink func(memoryguard.Kill)
	start := memoryguard.Defaults()
	switch {
	case singleRole:
		start = memoryguard.ControllerDefaults()
	case controllerPod:
		start = memoryguard.ControllerRolesDirStart()
	}
	drain := guestSessionDrain
	if singleRole {
		classify = newControllerClassifier(managers[0], pids, cfg.selfPID).classify
		sink = func(k memoryguard.Kill) { managers[0].queueMemoryKill(k.LauncherMemoryKill) }
		drain = controllerSessionDrain(cfg.StopGrace)
	} else {
		byRole := make(map[string]*manager, len(managers))
		for _, m := range managers {
			byRole[m.role] = m
		}
		classify = newPodClassifier(cfg.RolesDir, managers, pids, cfg.selfPID).classify
		sink = func(k memoryguard.Kill) {
			if m := byRole[k.Role]; m != nil {
				m.queueMemoryKill(k.LauncherMemoryKill)
			}
		}
	}
	var watch, census func(context.Context)
	if cfg.runsGuest() {
		logf("launcher: memory guard: off reason=the pod runs in a microVM, whose own kernel stops one process")
		watch = cfg.buildGuest(memoryguard.GuestConfig{Classify: classify, Sink: sink, Logf: logf, SessionDrain: drain, Self: cfg.selfPID}).Run
	} else {
		guard := cfg.buildMemoryGuard(memoryguard.Config{Classify: classify, Sink: sink, Logf: logf, Start: start, IssuePod: !controllerPod, Self: cfg.selfPID})
		for _, m := range managers {
			m.memoryGuard = guard
		}
		watch = guard.Run
		if !controllerPod {
			census = cfg.buildCensus(memoryguard.CensusConfig{Classify: classify, Logf: logf, Self: cfg.selfPID}).Run
		}
	}
	var running sync.WaitGroup
	for _, m := range managers {
		m.memoryWake = make(chan struct{}, 1)
		running.Add(1)
		go func() {
			defer running.Done()
			m.sendMemoryKillsUntil(ctx)
		}()
	}
	running.Add(1)
	go func() {
		defer running.Done()
		watch(ctx)
	}()
	if census != nil {
		running.Add(1)
		go func() {
			defer running.Done()
			census(ctx)
		}()
	}
	go func() {
		running.Wait()
		close(done)
	}()
	return done
}

const (
	shimArgument          = "worker-shim"
	ompHelperPrefix       = "__omp_worker_"
	ompEvalKernel         = "__omp_worker_js_eval_process"
	claudeBridgeArgument  = "claude-bridge"
	claudeMCPServerSuffix = "/claude-envoy/dist/envoy-channel.js"
)

type podClassifier struct {
	launcher            int
	exe                 string
	testPGData          []string
	testPGBootstrapUser string
	managers            []*manager
	pids                *pidGuard
}

func newPodClassifier(rolesDir string, managers []*manager, pids *pidGuard, self int) *podClassifier {
	exe, _ := os.Readlink("/proc/self/exe")
	data := filepath.Join(testPGDir(rolesDir), "data")
	paths := []string{data}
	if resolved, err := filepath.EvalSymlinks(rolesDir); err == nil {
		if again := filepath.Join(testPGDir(resolved), "data"); again != data {
			paths = append(paths, again)
		}
	}
	classifier := &podClassifier{launcher: cmp.Or(self, os.Getpid()), exe: exe, testPGData: paths, managers: managers, pids: pids}
	if account, err := user.LookupId(strconv.Itoa(os.Geteuid())); err == nil {
		classifier.testPGBootstrapUser = account.Username
	}
	return classifier
}

type runningRole struct {
	pid     int
	role    string
	agent   string
	program bool
	proc    string
	report  *launchState
}

func (c *podClassifier) classify(t *memoryguard.Table) map[int]memoryguard.Class {
	c.pids.mu.Lock()
	trees, servers := c.pids.trees(), c.pids.servers()
	c.pids.mu.Unlock()
	var inits []runningRole
	for _, m := range c.managers {
		m.mu.Lock()
		if m.child != nil {
			inits = append(inits, runningRole{pid: m.child.pid, role: m.role, agent: m.child.agent, program: m.child.runEnded != nil,
				proc: cmp.Or(m.cfg.peerProc, peerProc), report: m.child.reportState()})
		}
		m.mu.Unlock()
	}

	protected := map[int]bool{c.launcher: true}
	session := map[int]bool{}
	agents := map[int]bool{}
	whole := trees
	for _, p := range t.Children(c.launcher) {
		if filepath.Base(p.Exe) == "postgres" && c.isTestPG(t, p.PID) {
			whole = append(whole, p.PID)
		}
	}
	testPGRoots := whole[len(trees):]
	protectTrees(t, whole, protected)
	protectServers(t, servers, protected)

	launcherNamespace := ""
	if launcher, ok := t.Get(c.launcher); ok {
		launcherNamespace = launcher.PIDNamespace
	}
	byInit := make(map[int]string, len(inits))
	byNamespace := make(map[string]string, len(inits))
	for _, pid := range trees {
		if p, ok := t.Get(pid); ok {
			if role := commandRole(p); role != "" {
				byInit[pid] = role
			}
		}
	}
	var warmUps []int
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
		if ri.program {
			if children := t.Children(init.PID); len(children) > 0 {
				protectAdapter(t, children[0], protected, session)
			}
			continue
		}
		shim := roleShim(t, init, c.exe)
		if shim == nil {
			continue
		}
		protected[shim.PID] = true
		session[shim.PID] = true
		for _, agent := range t.Children(shim.PID) {
			session[agent.PID] = true
			if codegraphWarmUp(agent) {
				warmUps = append(warmUps, agent.PID)
				continue
			}
			protectAgent(t, agent, protected)
		}
		switch agent, slot, decided := reportedIdentity(t, shim, ri.report, ri.proc, ri.agent); {
		case agent != nil:
			// The report names the agent: it alone has the agent's bits, and its slot keeps the shim's.
			protected[slot.PID], session[slot.PID] = true, true
			session[agent.PID], agents[agent.PID] = true, true
			protectAgent(t, agent, protected)
		case decided:
			// A refused report, or a reported agent no longer live as itself, names no agent: no other
			// process takes its bits.
		default:
			if agent := roleAgent(t, shim, ri.agent); agent != nil && !codegraphWarmUp(agent) {
				agents[agent.PID] = true
			}
		}
	}
	processes := t.Processes()
	for _, p := range processes {
		if codegraphBuild(p) {
			warmUps = append(warmUps, p.PID)
		}
	}

	var sets map[int]int
	if len(warmUps) > 0 {
		sets = make(map[int]int)
		var under []int
		for _, warmUp := range warmUps {
			under = append(under[:0], warmUp)
			for next := 0; next < len(under); next++ {
				pid := under[next]
				if sets[pid] != 0 || protected[pid] {
					continue
				}
				sets[pid] = warmUp
				for _, child := range t.Children(pid) {
					under = append(under, child.PID)
				}
			}
		}
	}
	classes := make(map[int]memoryguard.Class, len(processes))
	for _, p := range processes {
		role, found := ancestorRole(t, p, byInit, len(processes))
		if !found {
			role = byNamespace[p.PIDNamespace]
		}
		testPGClient := false
		if slices.Contains(testPGRoots, p.PPID) {
			postmaster, _ := t.Get(p.PPID)
			testPGClient = postmaster.Exe == p.Exe && c.testPGClientTitle(argument(p, 0))
		}
		if class := (memoryguard.Class{Role: role, Protected: protected[p.PID], Session: session[p.PID],
			Agent: agents[p.PID], WarmUp: sets[p.PID], TestPGClient: testPGClient}); class != (memoryguard.Class{}) {
			classes[p.PID] = class
		}
	}
	return classes
}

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

func protectServers(t *memoryguard.Table, servers []int, protected map[int]bool) {
	for _, pid := range servers {
		protected[pid] = true
		for _, child := range t.Children(pid) {
			if serverPrograms[filepath.Base(child.Exe)] {
				protected[child.PID] = true
			}
		}
	}
}

var serverPrograms = map[string]bool{"watchman": true, "jj": true}

type controllerClassifier struct {
	launcher int
	exe      string
	manager  *manager
	pids     *pidGuard
}

func newControllerClassifier(m *manager, pids *pidGuard, self int) *controllerClassifier {
	exe, _ := os.Readlink("/proc/self/exe")
	return &controllerClassifier{launcher: cmp.Or(self, os.Getpid()), exe: exe, manager: m, pids: pids}
}

func (c *controllerClassifier) classify(t *memoryguard.Table) map[int]memoryguard.Class {
	c.pids.mu.Lock()
	trees, servers := c.pids.trees(), c.pids.servers()
	c.pids.mu.Unlock()
	childPID, program, agentExe, report := 0, false, "", (*launchState)(nil)
	c.manager.mu.Lock()
	if c.manager.child != nil {
		childPID, program = c.manager.child.pid, c.manager.child.runEnded != nil
		agentExe, report = c.manager.child.agent, c.manager.child.reportState()
	}
	namespaced := c.manager.namespaced
	proc := cmp.Or(c.manager.cfg.peerProc, peerProc)
	c.manager.mu.Unlock()

	protected := map[int]bool{c.launcher: true}
	session := map[int]bool{}
	protectTrees(t, trees, protected)
	protectServers(t, servers, protected)
	if child, ok := t.Get(childPID); ok && program {
		protectAdapter(t, child, protected, session)
	} else if ok && isShim(c.exe, child) {
		protected[child.PID] = true
		session[child.PID] = true
		for _, agent := range shimOwnChildren(t, child) {
			session[agent.PID] = true
			protectAgent(t, agent, protected)
		}
		c.classifyReported(t, child, report, proc, agentExe, protected, session)
	} else if ok && namespaced {
		// A controller in the roles-directory layout runs role-init: its report names processes below
		// the verified shim under it.
		if shim := roleShim(t, child, c.exe); shim != nil {
			c.classifyReported(t, shim, report, proc, agentExe, protected, session)
		}
	}

	processes := t.Processes()
	classes := make(map[int]memoryguard.Class, len(processes))
	for _, p := range processes {
		classes[p.PID] = memoryguard.Class{Role: c.manager.role, Protected: protected[p.PID], Session: session[p.PID]}
	}
	return classes
}

// classifyReported gives a controller's reported agent and its slot the session and protection bits
// while the report's identity is live as itself.
func (c *controllerClassifier) classifyReported(t *memoryguard.Table, shim *memoryguard.Process, report *launchState, proc, agentExe string, protected, session map[int]bool) {
	if agent, slot, _ := reportedIdentity(t, shim, report, proc, agentExe); agent != nil {
		protected[slot.PID], session[slot.PID] = true, true
		session[agent.PID] = true
		protectAgent(t, agent, protected)
	}
}

// reportedIdentity reads a generation's report decision afresh for one scan. A live report names its
// agent and slot, where the slot is the shim's child in the table and the agent is the slot's child
// that runs the agent's executable. decided is true when the report decided and names no live agent:
// it was refused, or its agent died or changed, and no other process may take the agent's bits. A
// pending report, a report that fell back, and a launch without a report decide nothing here.
func reportedIdentity(t *memoryguard.Table, shim *memoryguard.Process, report *launchState, proc, agentExe string) (agent, slot *memoryguard.Process, decided bool) {
	if report == nil {
		return nil, nil, false
	}
	snap := report.Snapshot()
	switch snap.decision {
	case decisionRefused:
		return nil, nil, true
	case decisionReported:
	default:
		return nil, nil, false
	}
	agentPID, slotPID, live := snap.liveIdentity(proc, agentExe)
	if !live {
		return nil, nil, true
	}
	slot, found := t.Get(slotPID)
	if !found || slot.PPID != shim.PID {
		return nil, nil, true
	}
	agent, found = t.Get(agentPID)
	if !found || agent.PPID != slot.PID || agent.Exe != agentExe {
		return nil, nil, true
	}
	return agent, slot, true
}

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

func commandRole(p *memoryguard.Process) string {
	if !slices.Contains(p.Args, "--"+OwnHomeFlag) {
		return ""
	}
	return flagValue(p.Args, "--role")
}

func protectAdapter(t *memoryguard.Table, adapter *memoryguard.Process, protected, session map[int]bool) {
	protected[adapter.PID], session[adapter.PID] = true, true
	protectClaude(t, adapter, protected)
}

func protectClaude(t *memoryguard.Table, parent *memoryguard.Process, protected map[int]bool) {
	for _, p := range t.Children(parent.PID) {
		protected[p.PID] = true
		for _, server := range t.Children(p.PID) {
			if strings.HasSuffix(argument(server, 1), claudeMCPServerSuffix) {
				protected[server.PID] = true
			}
		}
	}
}

func protectAgent(t *memoryguard.Table, agent *memoryguard.Process, protected map[int]bool) {
	protected[agent.PID] = true
	if argument(agent, 1) == claudeBridgeArgument {
		protectClaude(t, agent, protected)
		return
	}
	if argument(agent, 1) == "codex-bridge" && argument(agent, 2) == "--" && argument(agent, 4) == "app-server" {
		binary := argument(agent, 3)
		for _, p := range t.Children(agent.PID) {
			if filepath.IsAbs(binary) && p.Exe == binary && argument(p, 1) == "app-server" {
				protected[p.PID] = true
			}
		}
		return
	}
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

func codegraphWarmUp(p *memoryguard.Process) bool {
	node := filepath.Base(argument(p, 0)) == "node"
	for i, arg := range p.Args {
		if base := filepath.Base(arg); (base == "codegraph" && i <= 1) || (base == "codegraph.js" && node) {
			return true
		}
	}
	return false
}

func codegraphBuild(p *memoryguard.Process) bool {
	return argument(p, 1) == shimArgument && argument(p, 2) == "host" && argument(p, 3) == shimwire.OpWarmCodegraphPodRun
}

func (c *podClassifier) isTestPG(t *memoryguard.Table, pid int) bool {
	cwd, err := t.Cwd(pid)
	return err == nil && slices.Contains(c.testPGData, cwd)
}

func (c *podClassifier) testPGClientTitle(title string) bool {
	title, ok := strings.CutPrefix(title, "postgres: ")
	if !ok || strings.HasPrefix(title, "autovacuum worker ") || strings.HasPrefix(title, "walsender ") {
		return false
	}
	user, rest, _ := strings.Cut(title, " ")
	database, rest, _ := strings.Cut(rest, " ")
	host, activity, _ := strings.Cut(rest, " ")
	if user == "" || database == "" ||
		strings.IndexFunc(user, unicode.IsSpace) >= 0 || strings.IndexFunc(database, unicode.IsSpace) >= 0 {
		return false
	}
	if host == "[local]" {
		if c.testPGBootstrapUser == "" || user == c.testPGBootstrapUser {
			return false
		}
	} else if !testPGLoopbackHost(host) {
		return false
	}
	for word := range strings.FieldsSeq(activity) {
		if word == "[local]" || testPGLoopbackHost(word) {
			return false
		}
	}
	return true
}

func testPGLoopbackHost(host string) bool {
	port, ok := strings.CutPrefix(host, "127.0.0.1(")
	if !ok {
		return false
	}
	port, ok = strings.CutSuffix(port, ")")
	if !ok {
		return false
	}
	n, err := strconv.ParseUint(port, 10, 16)
	return err == nil && n != 0
}

func roleShim(t *memoryguard.Table, init *memoryguard.Process, exe string) *memoryguard.Process {
	for _, p := range t.Children(init.PID) {
		if isShim(exe, p) {
			return p
		}
	}
	return nil
}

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

func isShim(exe string, p *memoryguard.Process) bool {
	return exe != "" && p.Exe == exe && argument(p, 1) == shimArgument
}

func ompHelper(agent, p *memoryguard.Process) bool {
	first := argument(p, 1)
	return p.Exe != "" && p.Exe == agent.Exe && strings.HasPrefix(first, ompHelperPrefix) && first != ompEvalKernel
}

func argument(p *memoryguard.Process, i int) string {
	if i < len(p.Args) {
		return p.Args[i]
	}
	return ""
}

func ancestorRole(t *memoryguard.Table, p *memoryguard.Process, byInit map[int]string, bound int) (string, bool) {
	for q, steps := p, 0; q != nil && steps <= bound; steps++ {
		if role, ok := byInit[q.PID]; ok {
			return role, true
		}
		q, _ = t.Get(q.PPID)
	}
	return "", false
}

func (m *manager) queueMemoryKill(report shimwire.LauncherMemoryKill) {
	var dropped *shimwire.LauncherMemoryKill
	m.mu.Lock()
	if len(m.memoryKills) == maxWaitingMemoryKills {
		i := 0
		if m.memoryKills[0].Sequence == m.memorySending {
			i = 1
		}
		oldest := m.memoryKills[i]
		dropped = &oldest
		m.memoryKills = slices.Delete(m.memoryKills, i, i+1)
	}
	m.memoryKills = append(m.memoryKills, report)
	m.mu.Unlock()
	if dropped != nil {
		m.logf("launcher: memory guard: report dropped sequence=%d pid=%d reason=%d reports already wait for a connection, the most a role keeps",
			dropped.Sequence, dropped.PID, maxWaitingMemoryKills)
	}
	select {
	case m.memoryWake <- struct{}{}:
	default:
	}
}

func (m *manager) sendMemoryKillsUntil(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-m.memoryWake:
			m.sendMemoryKills()
		}
	}
}

func (m *manager) openMemoryReports(writer *shimwire.Writer, carried, agentKills bool) {
	m.mu.Lock()
	m.reportWriter, m.reportsCarried, m.reportsAgentKills = writer, carried, agentKills
	m.mu.Unlock()
	m.sendMemoryKills()
}

func (m *manager) sendMemoryKills() {
	m.memorySend.Lock()
	defer m.memorySend.Unlock()
	for {
		m.mu.Lock()
		writer, carried, agentKills := m.reportWriter, m.reportsCarried, m.reportsAgentKills
		if writer == nil || len(m.memoryKills) == 0 {
			m.mu.Unlock()
			return
		}
		if !carried {
			dropped := m.memoryKills
			m.memoryKills = nil
			m.mu.Unlock()
			member := "memory guard settings"
			if m.cfg.runsGuest() {
				member = "kernelKills"
			}
			for _, report := range dropped {
				m.logMemoryKillDropped(report, member)
			}
			return
		}
		report := m.memoryKills[0]
		if report.Cause == shimwire.MemoryKillCauseGuardAgent && !agentKills {
			m.memoryKills = slices.Delete(m.memoryKills, 0, 1)
			m.mu.Unlock()
			m.logMemoryKillDropped(report, "agentKills")
			continue
		}
		m.memorySending = report.Sequence
		m.mu.Unlock()
		err := writer.WriteFrame(report)
		m.mu.Lock()
		m.memorySending = 0
		if err == nil {
			m.memoryKills = slices.Delete(m.memoryKills, 0, 1)
		}
		m.mu.Unlock()
		if err != nil {
			m.logf("launcher: memory guard: report unsent sequence=%d pid=%d reason=%v; the next connection carries it",
				report.Sequence, report.PID, err)
			return
		}
	}
}

func (m *manager) logMemoryKillDropped(report shimwire.LauncherMemoryKill, member string) {
	m.logf("launcher: memory guard: report dropped sequence=%d pid=%d reason=this connection's acknowledgement carries no %s, so the daemon behind it may not know the report",
		report.Sequence, report.PID, member)
}
