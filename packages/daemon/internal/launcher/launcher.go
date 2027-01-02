package launcher

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/memoryguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/redial"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const WorkspaceRecreatedVariable = "LEGION_WORKSPACE_RECREATED"

// Config is how Run serves `legion launcher`. With Actor, the launcher is PID 1 of an Agent
// Substrate actor (`legion launcher --actor`): it reads the actor's name and UID from the SystemInfo
// files in ActorMetadata in place of a sandbox and a pod UID, says hello on its actor link and for
// each role with the actor token that ActorTokenURL's token route answers, over TLS that trusts
// ActorTokenCAFile where it is set, takes its workspace and roles from the daemon's adoption, and
// takes SIGTERM as a drain it reports on the actor link rather than a stop. It keeps an actor token
// until two thirds of its life, from its iat to its exp, have passed by the wall clock, so a clock
// that stood still while the actor was suspended keeps no token past its renewal, and each
// reconnect fetches a fresh one; each fetch reads ActorTokenCAFile again and follows no redirect.
// Terms carries the SIGTERMs that the caller caught from the process's start, before Run could,
// which an actor's launcher reports as drains in place of catching SIGTERM itself; a Go program
// that has not yet caught SIGTERM dies of it, even as PID 1.
type Config struct {
	Connect, Token, Sandbox, Role, PodUID, PrivateDir string
	StreamCAFile                                      string
	RolesDir                                          string
	Roles                                             []string
	TestPostgres                                      bool
	TestPostgresDisk                                  bool
	MicroVM                                           bool
	Metadata                                          *MetadataConfig
	Stdout, Stderr                                    io.Writer
	StopGrace                                         time.Duration
	SessionDatabase                                   ompsessions.Database
	SessionDialer                                     func(ctx context.Context, signer sessionproxy.Signer) (sessionproxy.Dialer, error)
	LeakCheckDir                                      string
	EnvoyProgram                                      string
	ProbeAddress                                      string
	Workspace                                         string
	StateHome                                         string
	GHDir                                             string
	WatchmanDir                                       string
	Pool                                              bool
	Actor                                             bool
	ActorMetadata, ActorTokenURL, ActorTokenCAFile    string
	Terms                                             <-chan os.Signal
	actorTokens                                       *actorTokenSource
	actorSignals                                      func(chan<- os.Signal) func()
	selfPID                                           int

	// ReapOrphans is for a launcher that has no namespaces for its role. It becomes the parent of every
	// orphan of what it starts, so that it can end all of an agent run, and can tell when nothing of it is
	// left. The first process of a container is that parent already, so it always does this.
	ReapOrphans bool

	// PaneDispatch gives Dispatch with the login of the tmux pane that the launcher runs in. The agent's own
	// commands have the same one, and it lasts longer than a run. It is nil in a pod.
	PaneDispatch func(session string) (*dispatch.HTTPClient, error)

	// DispatchContract is the version of the daemon's contract that each request to Dispatch names.
	DispatchContract int

	containerInit                                        func() bool
	newMemoryGuard                                       func(memoryguard.Config) *memoryguard.Guard
	newGuest                                             func(memoryguard.GuestConfig) *memoryguard.Guest
	newCensus                                            func(memoryguard.CensusConfig) *memoryguard.Census
	podTrimmer                                           func(context.Context, *trimmer)
	roleHome, roleHomeMounts, roleFixedRoot, roleTempDir string
	ghExtensions                                         string
	volumeCommandBound                                   time.Duration
	roleHomeLayers                                       string
	roleInitLaunch                                       roleInitLauncher
	trimDeleteLaunch                                     trimDeleteLauncher
	workspaceReadLaunch                                  workspaceReadLauncher
	gitLock                                              gitLockConfig
	peerProc, ptraceScopeFile                            string
	launcherExecutable                                   func() (string, error)
	forgetCodegraphBuild                                 func(dir, run string) error
	resumeLookup                                         resumeLookup
	keeperSaved                                          func()
	probeServed                                          func(address string)
	runAgent                                             func(context.Context, agentrun.Settings, agentrun.Program, agentrun.Host, agentrun.Daemon, agentrun.Dispatch) error
	leakCheckTag                                         string
	credentialPoll                                       time.Duration
	redialClock                                          redialClock
	watchmanLaunch                                       func(WatchmanConfig) ([]string, []string, error)
	watchmanRestartDelay                                 time.Duration
	testPG                                               testPGConfig

	// Bootstrap is the installed agent-start's hand-off, which the launcher's entry takes from its
	// environment.
	Bootstrap Bootstrap
	// reporter decides whether an agent entry has the installed launch reporting files, and returns
	// the verified outer wrapper. Tests set it; the default checks the root-owned installation.
	reporter                               func(entry string) (outer string, ok bool, err error)
	recordedHelperPath, recordedReaderPath string
	// isolateShim puts a reporting controller's shim in a user namespace of its generation.
	isolateShim func(attr *syscall.SysProcAttr) error
	// holdShim opens the user namespace of an isolated controller's shim.
	holdShim func(pid int) (*os.File, error)
	// launchReceiveGate runs in a reporting generation's receiver before its first read.
	launchReceiveGate func(generation uint64)
	// launchClock is the monotonic clock a reporting generation's decision reads, in nanoseconds:
	// launchreport.MonotonicNow where nil. Tests move it to cross a report's deadline.
	launchClock func() (int64, error)
	// launchTaken runs in a reporting generation's receiver after each packet it read, before the
	// generation's decision takes that packet.
	launchTaken func(generation uint64, kind launchreport.Kind)
	// launchAdmitWait is told when an admission of pid starts to wait for its generation's report.
	launchAdmitWait func(generation uint64, pid int)
	// sessionStep is told of each step a connection to a generation's session proxy reaches, on that
	// connection's goroutine, before the proxy goes on.
	sessionStep func(generation uint64, step sessionproxy.Step, peer sessionproxy.Peer)
	// sweepFault, when it returns an error, fails one look for what a generation left, before the
	// look itself runs.
	sweepFault func(generation uint64) error
}

func (c Config) cover() RoleCover {
	cover := RoleCover{RolesDir: c.RolesDir, Home: Home, HomeMounts: HomeMountsDir, FixedRoot: c.fixedRoot(), TempDir: c.tempDir(), HomeLayers: c.homeLayers()}
	if c.roleHome != "" {
		cover.Home = c.roleHome
	}
	if c.roleHomeMounts != "" {
		cover.HomeMounts = c.roleHomeMounts
	}
	if _, virtual := inVirtualRoot(c.Workspace); virtual {
		cover.AdminDir = vwsAdminDir
	}
	return cover
}

func (c Config) roleStateHomes() string {
	if c.StateHome != "" {
		return c.StateHome
	}
	return RoleStateHomeRoot
}

const reconnectDelay = time.Second

func reconnectPause(n int) time.Duration {
	pause := reconnectDelay
	for i := 1; i < n && pause < shimwire.LauncherReconnectCap; i++ {
		pause *= 2
	}
	return min(pause, shimwire.LauncherReconnectCap)
}

const WorkspaceFlag = "workspace"

type redialClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

// reapsOrphans says that the launcher adopts and ends every orphan of what it starts: it was told to,
// or it serves one role as the first process of its PID namespace, which is their parent already.
// Outside a microVM only the first process starts an isolated controller (isolateShim), and a launcher
// of one role that is the first process reaps orphans, so the end of each of its generations drains
// what the shim left (endScope).
func (c Config) reapsOrphans() bool { return c.ReapOrphans || c.RolesDir == "" && os.Getpid() == 1 }

func Run(ctx context.Context, cfg Config) error {
	if cfg.StopGrace == 0 {
		cfg.StopGrace = 30 * time.Second
	}
	if cfg.StopGrace < 0 {
		return errors.New("launcher: stop grace must be positive")
	}
	var terms <-chan os.Signal
	if cfg.Actor {
		var stopTerms func()
		terms, stopTerms = cfg.notifyTerm()
		defer stopTerms()
		if err := cfg.validateActor(); err != nil {
			return err
		}
		if err := cfg.readActor(); err != nil {
			return err
		}
	}
	if err := cfg.validate(); err != nil {
		return err
	}
	probe, stopProbe := serveProbe(cfg)
	defer stopProbe()
	var address string
	network := "tcp"
	var err error
	if socket, local := strings.CutPrefix(cfg.Connect, "unix://"); local {
		address, network = socket, "unix"
	} else if strings.HasPrefix(cfg.Connect, "wss://") {
		address = cfg.Connect
		network = "wss"
		err = transport.ValidateAddress(address)
	} else {
		address, err = tcpAddress(cfg.Connect)
	}
	if err != nil {
		return fmt.Errorf("launcher: %w", err)
	}
	dial, err := transport.NewDial(network, cfg.StreamCAFile)
	if err != nil {
		return fmt.Errorf("launcher: %w", err)
	}
	pids := &pidGuard{}
	if err := prepareRoleFiles(cfg, AgentSecretsTokenDir+"/"+AgentSecretsTokenFile); err != nil {
		return err
	}
	// A warm pod's launcher holds no role's token until the daemon adopts the pod for an issue:
	// it serves the pool connection first, and builds its managers from the tokens the adoption
	// wrote, once the adoption's workspace provision has succeeded (serveUntilReady). The pool connection
	// stays served for the pod's life, so the daemon's later adoptions rewrite the secrets it
	// refreshes; it is stopped and waited for when Run returns.
	var drain *drainer
	if cfg.Pool || cfg.Actor {
		var link *poolLink
		if cfg.Actor {
			link = newActorLink(cfg, pids)
		} else if link, err = newPoolLink(cfg, pids); err != nil {
			return err
		}
		poolCtx, stopPool := context.WithCancel(ctx)
		var drained <-chan struct{}
		if cfg.Actor {
			drain = &drainer{link: link, logf: link.logf}
			drained = drain.serve(poolCtx, terms)
		}
		workspace, served, err := link.serveUntilReady(poolCtx, address, dial)
		defer func() {
			stopPool()
			if served != nil {
				<-served
			}
			if drained != nil {
				<-drained
			}
		}()
		if err != nil {
			return err
		}
		cfg.Workspace = workspace
		if cfg.Actor {
			cfg.Roles = link.adoptedRoles()
		}
	}
	cfg.ReapOrphans = cfg.reapsOrphans()
	managers, err := newManagers(cfg, pids)
	if err != nil {
		return err
	}
	probe.managers.Store(&managers)
	if drain != nil {
		drain.setManagers(managers)
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if cfg.ReapOrphans {
		if err := adoptOrphans(); err != nil {
			return fmt.Errorf("launcher: %w", err)
		}
	}
	if os.Getpid() == 1 || cfg.ReapOrphans {
		exits := make(chan os.Signal, 1)
		signal.Notify(exits, syscall.SIGCHLD)
		defer signal.Stop(exits)
		go reapOrphans(ctx, exits, managers, pids)
	}
	if cfg.RolesDir == "" {
		return managers[0].serveUntil(ctx, address, dial)
	}
	locks := serveGitLockSweep(ctx, managers)
	memory := serveMemoryGuard(ctx, cfg, managers, pids)
	metadata, err := serveMetadataFor(ctx, cfg, managers, managers[0].log.linef)
	if err != nil {
		return err
	}
	sock, watching := serveWatchman(ctx, cfg, managers[0].log, pids)
	for _, m := range managers {
		m.watchmanSock = sock
	}
	var testPG <-chan struct{}
	if cfg.TestPostgres {
		testPG = serveTestPG(ctx, cfg, managers[0].log, pids)
	}
	trim := serveVolumeTrim(ctx, managers[0], pids)
	homeLayers := serveHomeLayersClear(ctx, cfg, pids, managers[0].log.linef)
	var running sync.WaitGroup
	for _, m := range managers {
		running.Add(1)
		go func() {
			defer running.Done()
			_ = m.serveUntil(ctx, address, dial)
		}()
	}
	running.Wait()
	if testPG != nil {
		<-testPG
	}
	if metadata != nil {
		<-metadata
	}
	<-memory
	<-trim
	<-homeLayers
	<-locks
	<-watching
	return ctx.Err()
}

func serveMetadataFor(ctx context.Context, cfg Config, managers []*manager, logf func(string, ...any)) (<-chan struct{}, error) {
	if cfg.Metadata == nil {
		return nil, nil
	}
	metadata, address := serveMetadata(ctx, cfg, managers[0].guard.starter(), logf)
	if address == "" && cfg.Metadata.ServiceAccount != "" {
		return nil, errors.New("launcher: could not start the configured Google service account metadata endpoint")
	}
	for _, m := range managers {
		m.metadataAddress = address
	}
	return metadata, nil
}

func serveVolumeTrim(ctx context.Context, m *manager, guard *pidGuard) <-chan struct{} {
	done := make(chan struct{})
	if !m.cfg.firstProcess() {
		m.log.linef("launcher: volume trim: off reason=the launcher is pid %d, not the container's first process, so it cannot see every process that may be using the volume",
			os.Getpid())
		close(done)
		return done
	}
	trim := newTrimmer(m.volumeTrim, m.volumeTrimming, m.sendVolumeReport, m.logf, m.cfg.cover(), startRemover(guard, m.cfg.MicroVM, m.cfg.trimDeleteLaunch))
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
			return
		case <-m.acknowledged:
		}
		if m.cfg.podTrimmer != nil {
			m.cfg.podTrimmer(ctx, trim)
			return
		}
		trim.run(ctx)
	}()
	return done
}

func newManagers(cfg Config, guard *pidGuard) ([]*manager, error) {
	tag := cfg.leakCheckTag
	if tag == "" {
		tag = os.Getenv(leakguard.TagVariable)
	}
	buildDir := cfg.PrivateDir
	if cfg.RolesDir != "" {
		buildDir = filepath.Join(cfg.RolesDir, RoleHomesDir)
	}
	check := newCheckInstall(tag, cfg.LeakCheckDir, buildDir, guard.starter(), cfg.RolesDir != "" && !cfg.MicroVM)
	if cfg.RolesDir == "" {
		return []*manager{{
			cfg: cfg, role: cfg.Role, token: cfg.Token, private: cfg.PrivateDir, launcherID: randomID(),
			stderr: redact.Writer(cfg.Stderr), requests: map[string]request{}, check: check, guard: guard,
			acknowledged: make(chan struct{}),
			clock:        cfg.redialClock,
		}}, nil
	}
	log := &roleLog{stdout: redact.Writer(cfg.Stdout), stderr: redact.Writer(cfg.Stderr)}
	managers := make([]*manager, 0, len(cfg.Roles))
	for _, role := range cfg.Roles {
		token := ""
		if !cfg.Actor {
			var err error
			if token, err = roleLauncherToken(cfg.RolesDir, role); err != nil {
				return nil, err
			}
		}
		_, own := log.writers(role)
		m := &manager{
			cfg: cfg, role: role, token: token, namespaced: true,
			private: filepath.Join(cfg.RolesDir, role, RolePrivateDir), launcherID: randomID(),
			log: log, stderr: own, requests: map[string]request{}, check: check, guard: guard,
			acknowledged: make(chan struct{}),
			clock:        cfg.redialClock,
		}
		if cfg.Actor {
			m.tokens = cfg.actorTokens.get
		}
		managers = append(managers, m)
	}
	return managers, nil
}

func roleLauncherToken(rolesDir, role string) (string, error) {
	file := filepath.Join(rolesDir, role, RoleLauncherDir, LauncherTokenFile)
	token, err := os.ReadFile(file)
	if err != nil {
		return "", fmt.Errorf("launcher: role %s launcher token: %v", role, err)
	}
	if strings.TrimSpace(string(token)) == "" {
		return "", fmt.Errorf("launcher: role %s launcher token %s is empty", role, file)
	}
	return strings.TrimSpace(string(token)), nil
}

func (m *manager) helloToken(ctx context.Context) (string, error) {
	if m.tokens == nil {
		return m.token, nil
	}
	token, err := m.tokens(ctx, m.connects > 0)
	if err != nil {
		return "", err
	}
	m.connects++
	return token, nil
}

func (m *manager) serveUntil(ctx context.Context, address string, dial transport.Dial) error {
	defer m.takeReports(nil)
	m.sendReports(ctx)
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	var failed redial.Log
	for {
		acknowledged, err := m.serve(ctx, address, dial)
		if ctx.Err() != nil {
			m.stopActive()
			return ctx.Err()
		}
		if acknowledged {
			failed.Connected()
		}
		switch failed.Failed(clk.Now(), err) {
		case redial.Failure:
			m.logf("launcher: daemon connection: %v; reconnecting", err)
		case redial.Still:
			m.logf("launcher: daemon connection: %v; still failing, %d failures since %s; reconnecting",
				err, failed.Failures(), failed.Since().UTC().Format(time.RFC3339))
		}
		select {
		case <-ctx.Done():
			m.stopActive()
			return ctx.Err()
		case <-clk.After(reconnectPause(failed.Failures())):
		}
	}
}

func (m *manager) logf(format string, args ...any) {
	if m.stderr == nil {
		return
	}
	fmt.Fprintf(m.stderr, format+"\n", args...)
}

func (m *manager) serve(ctx context.Context, address string, dial transport.Dial) (acknowledged bool, err error) {
	token, err := m.helloToken(ctx)
	if err != nil {
		return false, err
	}
	conn, err := dial(ctx, address)
	if err != nil {
		return false, fmt.Errorf("dial %s: %w", address, err)
	}
	defer conn.Close()
	stopClose := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopClose()
	writer := shimwire.NewWriter(conn)
	hello := shimwire.LauncherHello{
		Token: token, Sandbox: m.cfg.Sandbox, Role: m.role, PodUID: m.cfg.PodUID, LauncherID: m.launcherID, CredentialWait: true,
		ResumesBySession: true, ReadsWorkspace: true, ActsAfterGiveUp: true, NestedFiles: true, AgentPrograms: agentPrograms, Orders: controllerOrders,
		TaskWorktrees: m.namespaced, SendsReports: true, RecordedStarts: true, DispatchTaskStart: true, EnvoyProgram: m.runsEnvoyProgram(), EnvoyCommand: m.hasEnvoyCommand(),
	}
	hello.LeakCheckTag, hello.LeakCheckInstalled = m.check.hello()
	if err := writer.WriteFrame(hello); err != nil {
		return false, fmt.Errorf("hello: %w", err)
	}
	reader := shimwire.NewReader(conn)
	frame, err := readFrame(reader)
	if err != nil {
		return false, fmt.Errorf("hello acknowledgement: %w", err)
	}
	ack, ok := frame.(shimwire.LauncherHelloAck)
	if !ok {
		return false, fmt.Errorf("hello acknowledgement: got %T, want launcher_hello_ack", frame)
	}
	m.logf("launcher: connected to the daemon at %s as launcher %s (sandbox %s, role %s, pod %s)",
		address, m.launcherID, m.cfg.Sandbox, m.role, m.cfg.PodUID)
	if m.memoryGuard != nil {
		m.memoryGuard.Apply(m.role, ack.MemoryGuard, ack.AgentKills)
	}
	calls := m.applyAck(writer, conn, ack)
	defer func() {
		m.mu.Lock()
		if m.writer == writer {
			m.writer = nil
		}
		if m.agentCalls == calls {
			m.agentCalls = nil
		}
		if m.reportWriter == writer {
			m.reportWriter, m.reportsCarried, m.reportsAgentKills = nil, false, false
		}
		m.mu.Unlock()
	}()
	if err := m.state(); err != nil {
		return true, err
	}
	connected, disconnect := context.WithCancel(ctx)
	defer disconnect()
	go m.watchReports(connected)
	carried := ack.MemoryGuard != nil
	if m.cfg.runsGuest() {
		carried = ack.KernelKills
	}
	m.openMemoryReports(writer, carried, ack.AgentKills)
	commands := newCommandQueue()
	admissions := m.answerAdmissions(writer)
	defer admissions.end()
	go func() {
		commands.read(reader, m.frameDecoded, m.agentAnswerFrame(calls))
		m.agentCallsEnded(calls)
	}()
	defer func() {
		_ = conn.Close()
		<-commands.ended
		m.agentCallsEnded(calls)
		for _, stop := range commands.queuedStops() {
			_ = m.stop(stop)
		}
	}()
	for {
		next := commands.next()
		if next.err != nil {
			return true, fmt.Errorf("read command: %w", next.err)
		}
		var answer shimwire.Frame
		switch command := next.frame.(type) {
		case shimwire.LauncherStart:
			answer = m.start(ctx, command, next.mark)
			commands.answered(command.Generation, next.mark)
		case shimwire.LauncherStop:
			answer = m.stop(command)
		case shimwire.LauncherRefreshGitHub:
			answer = m.refreshGitHub(command)
		case shimwire.AgentSecretsEnrollment:
			answer = m.agentSecretsEnrollment(command)
		case shimwire.AgentSecretsToken:
			answer = m.agentSecretsToken(command)
		case shimwire.LauncherLeakCheck:
			answer = m.check.receive(ctx, command, m.logf)
		case shimwire.WorkspaceWork:
			go m.readWorkspace(ctx, writer, command)
			continue
		case shimwire.LauncherCancelTurn, shimwire.LauncherCompact, shimwire.LauncherTaskWaits:
			go m.controllerOrder(ctx, writer, command)
			continue
		case shimwire.LauncherAdmission:
			admissions.take(command)
			continue
		default:
			return true, fmt.Errorf("command: got %T", next.frame)
		}
		if err := writer.WriteFrame(answer); err != nil {
			return true, fmt.Errorf("answer %T: %w", answer, err)
		}
	}
}

type readCommand struct {
	frame shimwire.Frame
	err   error
	mark  startMark
}

type startMark struct {
	received        time.Time
	stopped         chan struct{}
	connectionEnded <-chan struct{}
}

type commandQueue struct {
	mu     sync.Mutex
	frames []readCommand
	ready  chan struct{}
	starts map[uint64][]chan struct{}
	ended  chan struct{}
}

func newCommandQueue() *commandQueue {
	return &commandQueue{ready: make(chan struct{}, 1), starts: map[uint64][]chan struct{}{}, ended: make(chan struct{})}
}

func (q *commandQueue) read(reader *shimwire.Reader, decoded func(shimwire.Frame), answered func(shimwire.Frame) bool) {
	for {
		frame, err := readFrame(reader)
		if decoded != nil && err == nil {
			decoded(frame)
		}
		if err == nil && answered != nil && answered(frame) {
			continue
		}
		next := readCommand{frame: frame, err: err}
		q.mu.Lock()
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			next.mark = startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: q.ended}
			q.starts[command.Generation] = append(q.starts[command.Generation], next.mark.stopped)
		case shimwire.LauncherStop:
			if command.Validate() != nil {
				break
			}
			for _, stopped := range q.starts[command.Generation] {
				close(stopped)
			}
			delete(q.starts, command.Generation)
		}
		q.frames = append(q.frames, next)
		q.mu.Unlock()
		select {
		case q.ready <- struct{}{}:
		default:
		}
		if err != nil {
			close(q.ended)
			return
		}
	}
}

func (q *commandQueue) next() readCommand {
	for {
		q.mu.Lock()
		if len(q.frames) > 0 {
			next := q.frames[0]
			q.frames[0] = readCommand{}
			q.frames = q.frames[1:]
			q.mu.Unlock()
			return next
		}
		q.mu.Unlock()
		<-q.ready
	}
}

func (q *commandQueue) queuedStops() []shimwire.LauncherStop {
	q.mu.Lock()
	defer q.mu.Unlock()
	var stops []shimwire.LauncherStop
	for _, next := range q.frames {
		if stop, ok := next.frame.(shimwire.LauncherStop); ok && stop.Validate() == nil {
			stops = append(stops, stop)
		}
	}
	q.frames = nil
	return stops
}

func (q *commandQueue) answered(generation uint64, mark startMark) {
	q.mu.Lock()
	defer q.mu.Unlock()
	marks := slices.DeleteFunc(q.starts[generation], func(stopped chan struct{}) bool { return stopped == mark.stopped })
	if len(marks) == 0 {
		delete(q.starts, generation)
		return
	}
	q.starts[generation] = marks
}

func (c Config) validate() error {
	if err := c.validateActor(); err != nil {
		return err
	}
	switch {
	case c.Connect == "":
		return errors.New("launcher: no connect address")
	case c.Sandbox == "":
		return errors.New("launcher: no sandbox")
	case c.PodUID == "":
		return errors.New("launcher: no pod UID")
	case !isOneName(c.PodUID):
		return fmt.Errorf("launcher: the pod UID %q is not one path name, which the pod's home layers directory on the volume is named by", c.PodUID)
	}
	if err := c.validateMetadata(); err != nil {
		return err
	}
	if c.TestPostgresDisk && !c.TestPostgres {
		return errors.New("launcher: --test-postgres-disk says the test database's directory is a disk of its own: it needs --test-postgres")
	}
	if c.RolesDir == "" {
		switch {
		case c.Pool:
			return errors.New("launcher: a warm pod's launcher runs the roles-dir form: it needs --roles-dir")
		case c.Token == "":
			return errors.New("launcher: no token")
		case c.Role == "":
			return errors.New("launcher: no role")
		case len(c.Roles) != 0:
			return errors.New("launcher: roles without a roles directory")
		case !filepath.IsAbs(c.PrivateDir):
			return fmt.Errorf("launcher: private directory %q is not absolute", c.PrivateDir)
		}
		return c.validateSessionDatabase()
	}
	switch {
	case c.Token != "" || c.Role != "" || c.PrivateDir != "":
		return errors.New("launcher: a roles directory holds every role's own token and private directory")
	case len(c.Roles) == 0 && !c.Actor:
		return errors.New("launcher: no roles")
	case !filepath.IsAbs(c.RolesDir):
		return fmt.Errorf("launcher: roles directory %q is not absolute", c.RolesDir)
	case c.Pool && c.Workspace != "":
		return errors.New("launcher: a warm pod's launcher is told its workspace when the daemon adopts the pod: no --" + WorkspaceFlag)
	}
	seen := map[string]bool{}
	for _, role := range c.Roles {
		switch {
		case role == "":
			return errors.New("launcher: an empty role")
		case seen[role]:
			return fmt.Errorf("launcher: role %s twice", role)
		}
		seen[role] = true
	}
	return c.validateSessionDatabase()
}

func (c Config) validateSessionDatabase() error {
	if c.SessionDatabase == (ompsessions.Database{}) {
		return nil
	}
	if err := namedInPart("the session database",
		namedFlag{"--session-instance", c.SessionDatabase.Instance},
		namedFlag{"--session-database", c.SessionDatabase.Name},
		namedFlag{"--session-user", c.SessionDatabase.User}); err != nil {
		return err
	}
	audience := c.SessionDatabase.WriterAudience
	switch {
	case audience == "":
		return nil
	case c.SessionDatabase.ImpersonateServiceAccount == "":
		return errors.New("launcher: --session-writer-audience needs --session-impersonate-service-account:" +
			" the writer token signs in to Cloud SQL only by impersonating that service account")
	case !ompsessions.ValidWriterAudience(audience):
		return fmt.Errorf("launcher: --session-writer-audience %q is not a workload identity provider's full resource name, %s",
			audience, ompsessions.WriterAudienceForm)
	case c.RolesDir == "":
		return errors.New("launcher: --session-writer-audience needs the roles-dir form (--roles-dir):" +
			" the single-role form runs its agent in the container's own namespaces, where the writer token would be in the agent's view")
	}
	return nil
}

func (c Config) validateMetadata() error {
	if c.Metadata == nil {
		return nil
	}
	if err := namedInPart("the metadata endpoint",
		namedFlag{"--metadata-workload-pool", c.Metadata.WorkloadPool},
		namedFlag{"--metadata-identity-provider", c.Metadata.IdentityProvider}); err != nil {
		return err
	}
	if c.Metadata.ServiceAccount != "" {
		if _, ok := ompsessions.ServiceAccountLogin(c.Metadata.ServiceAccount); !ok {
			return errors.New("launcher: --metadata-service-account requires a Google service account email")
		}
		if c.SessionDatabase != (ompsessions.Database{}) && c.SessionDatabase.WriterAudience == "" {
			return errors.New("launcher: --metadata-service-account requires --session-writer-audience for a Cloud SQL session database")
		}
	}
	if !c.MicroVM {
		return errors.New("launcher: the metadata endpoint serves a microVM's pod: it needs --microvm")
	}
	if c.RolesDir == "" {
		return errors.New("launcher: the metadata endpoint serves a pod's agents: it needs --roles-dir")
	}
	return nil
}

func (c Config) runsGuest() bool { return c.MicroVM }

type namedFlag struct{ flag, value string }

func namedInPart(what string, flags ...namedFlag) error {
	var missing []string
	for _, named := range flags {
		if named.value == "" {
			missing = append(missing, named.flag)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return fmt.Errorf("launcher: %s is named in part: no %s", what, strings.Join(missing, ", no "))
}

func tcpAddress(addr string) (string, error) {
	address, ok := strings.CutPrefix(addr, "tcp://")
	if !ok || address == "" {
		return "", fmt.Errorf("connect %q is not tcp://host:port or wss://host:port"+transport.Path, addr)
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return "", fmt.Errorf("connect %q is not tcp://host:port: %w", addr, err)
	}
	return address, nil
}

func readFrame(reader *shimwire.Reader) (shimwire.Frame, error) {
	line, err := reader.ReadLine()
	if err != nil {
		return nil, err
	}
	frame, err := shimwire.Decode(line)
	if err != nil {
		return nil, err
	}
	return frame, nil
}

type request struct {
	body   []byte
	result shimwire.Frame
}

type child struct {
	generation   uint64
	taskScope    bool
	pid          int
	agent        string
	agentRun     *shimwire.LauncherAgent
	lastUnasked  string
	orders       agentrun.Orders
	agentSecrets *shimwire.AgentSecretsHello
	login        *AgentLogin
	agentSpawned chan struct{}
	agentOpened  bool
	runEnded     chan struct{}
	endRun       context.CancelFunc
	runOrdered   <-chan struct{}
	ends         time.Duration // how long the agent program may take to end before it is killed
	forcedExit   *int
	beside       *besidePrograms
	waited       func() error
	cmd          *exec.Cmd
	process      *os.Process
	dir          string
	status       *net.UnixConn
	output       []io.Writer
	proxy        *sessionproxy.Proxy
	// lifetime bounds the generation's writer connections and its admissions' waits.
	lifetime     *sessionproxy.Generation
	sessions     string // the launcher's own URL of the session database through proxy
	keeper       *claudeKeeper
	newWorkspace time.Time
	missedSince  time.Time
	unsaved      *shimwire.LauncherUnsaved
	stopBy       time.Time
	space        *roleSpace
	unheld       bool
	unproven     chan struct{}
	done         chan struct{}
	// report is a reporting generation's receive end. isolated says that the launcher started the
	// generation's direct shim in a user namespace of its own, which signer holds on gVisor, and
	// whose process group or session every signal of the generation goes to.
	report   *launchReceiver
	isolated bool
	signer   *os.File
}

// retire ends the generation's lifetime: no writer dial starts, and each admission waiting for its
// report and each writer dial in flight is cancelled. A report that has not decided falls back, so a
// packet the receiver read before the end and takes after it changes nothing. It runs before the
// report's receive end closes.
func (c *child) retire() {
	if c.lifetime != nil {
		c.lifetime.End()
	}
	c.reportState().end("the generation ended")
}

// reportState is the generation's report decision, or nil for a launch without a report.
func (c *child) reportState() *launchState {
	if c.report == nil {
		return nil
	}
	return c.report.state
}

// A roleSpace is the user namespace of a role-init in a microVM, and so of every process that came from
// it. Nothing else leads to these processes once role-init is dead, so the launcher holds the namespace
// until it has seen that none is left.
type roleSpace struct {
	init int
	user *os.File
}

// holdLocked holds the namespace of a role-init that has just started. m.mu is held since before the
// start, so no look comes between the two. Without a hold it stops role-init, so that this starts
// nothing more, and endSpaces has to get the hold.
func (m *manager) holdLocked(roleInit int) (*roleSpace, error) {
	space := &roleSpace{init: roleInit}
	if m.spaces == nil {
		m.spaces = map[*roleSpace]bool{}
	}
	m.spaces[space] = true
	user, err := holdRoleNamespace(roleInit)
	if err != nil {
		_ = syscall.Kill(roleInit, syscall.SIGSTOP)
		return space, fmt.Errorf("hold role-init's user namespace, which the launcher ends the role's processes by: %w", err)
	}
	space.user = user
	return space, nil
}

func (m *manager) letGoLocked(space *roleSpace) {
	if !m.spaces[space] {
		return
	}
	delete(m.spaces, space)
	if space.user != nil {
		_ = space.user.Close()
	}
}

// awaitHold returns once the launcher holds space. Nobody may wait for role-init before: then its number
// is gone, and with it the only way to its namespace.
func (m *manager) awaitHold(space *roleSpace) {
	for {
		m.mu.Lock()
		held := !m.spaces[space] || space.user != nil
		m.mu.Unlock()
		if held {
			return
		}
		_ = m.endSpaces(space)
	}
}

type manager struct {
	cfg        Config
	role       string
	token      string
	tokens     func(ctx context.Context, fresh bool) (string, error)
	connects   int
	private    string
	namespaced bool
	launcherID string
	stderr     io.Writer
	log        *roleLog
	writer     *shimwire.Writer
	mu         sync.Mutex
	stateSend  sync.Mutex
	told       reportCount
	// reportTries has what came of the last send of each saved report: nil is the final answer, which the disk
	// may not have taken.
	reportTries map[string]error
	reportTried chan struct{} // Closed at the next result. See nextTry.
	child       *child
	// spaces are the namespaces of the role-inits of the run in a microVM.
	spaces             map[*roleSpace]bool
	lastExit           *shimwire.LauncherExit
	lastStop           uint64
	startMayHaveRun    uint64
	requests           map[string]request
	credentialRead     func(matched bool)
	childStarting      func(mark startMark)
	signal             func(pid int, sig syscall.Signal) error
	frameDecoded       func(frame shimwire.Frame)
	stopAsked          func()
	clock              redialClock
	gitLocks           *gitLockSweep
	check              *checkInstall
	guard              *pidGuard
	metadataAddress    string
	watchmanSock       string
	memoryGuard        *memoryguard.Guard
	memoryKills        []shimwire.LauncherMemoryKill
	reportWriter       *shimwire.Writer
	reportsCarried     bool
	reportsAgentKills  bool
	memorySending      uint64
	memoryWake         chan struct{}
	memorySend         sync.Mutex
	volumeTrimSettings *shimwire.LauncherVolumeTrim
	volumeTrimRuns     bool
	acknowledged       chan struct{}
	applied            bool
	agentRuns          bool
	roleCommands       map[*roleCommandHold]bool
	commandsEnded      map[uint64]bool
	commandsLeft       atomic.Int64
	paneState          string // Where the agent of a tmux pane keeps its files, as its last order says.
	agentCalls         *agentCalls

	// recordedLookupStarting and reportSocketMade let tests observe a recorded look-up and a
	// generation's report socket.
	recordedLookupStarting func()
	reportSocketMade       func(generation uint64, receiver, sender *os.File)

	// scope is the generation begun last. Only it can have a process below a launcher with
	// Config.ReapOrphans. Both locks are held to change it.
	scope   uint64
	scopeMu sync.Mutex
	// endOwed says that something of scope can be left although its end was ordered. Only a look that
	// finds nothing clears it. scopeMu guards it.
	endOwed   bool
	reporting *child
	sender    *reportSender
}

func (m *manager) applyAck(writer *shimwire.Writer, conn io.Closer, ack shimwire.LauncherHelloAck) *agentCalls {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writer = writer
	m.agentCalls = &agentCalls{conn: conn, waits: map[string]chan shimwire.Frame{}}
	m.volumeTrimSettings = ack.VolumeTrim
	m.volumeTrimRuns = ack.VolumeTrim != nil && len(refusedTrimSettings(*ack.VolumeTrim)) == 0
	m.agentRuns = ack.AgentRuns
	if !m.applied {
		m.applied = true
		close(m.acknowledged)
	}
	return m.agentCalls
}

func (m *manager) volumeTrim() *shimwire.LauncherVolumeTrim {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.volumeTrimSettings == nil {
		return nil
	}
	set := *m.volumeTrimSettings
	return &set
}

func (m *manager) volumeTrimming() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.volumeTrimRuns
}

func (m *manager) sendVolumeReport(report shimwire.LauncherVolumeReport) error {
	m.mu.Lock()
	writer, settings := m.writer, m.volumeTrimSettings
	m.mu.Unlock()
	switch {
	case writer == nil:
		return errors.New("no daemon connection is up to carry it")
	case settings == nil:
		return errors.New("this connection's acknowledgement carries no trimmer settings, so the daemon behind it has no case for a report")
	}
	if err := writer.WriteFrame(report); err != nil {
		return fmt.Errorf("launcher volume report: %w", err)
	}
	return nil
}

func (m *manager) stateHome() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.paneState != "" {
		return m.paneState
	}
	if m.cfg.StateHome == "" {
		return RoleStateHome(m.role)
	}
	return filepath.Join(m.cfg.StateHome, m.role)
}

// state sends what is true now. Two calls send in the order in which they looked, because the daemon
// believes the last state that it reads, and an agent at rest sends no other.
func (m *manager) state() error {
	m.stateSend.Lock()
	defer m.stateSend.Unlock()
	m.mu.Lock()
	state := shimwire.LauncherState{LastExit: m.lastExit}
	var login *AgentLogin
	active := m.child
	if active != nil {
		state.Child = &shimwire.LauncherChild{Generation: active.generation, PID: active.pid, AgentSecrets: active.agentSecrets}
		if active.agentRun != nil {
			agent := *active.agentRun
			agent.LastUnasked = active.lastUnasked
			state.Child.Agent = &agent
		}
		login = active.login
	}
	writer := m.writer
	m.mu.Unlock()
	if login != nil {
		state.Child.AgentSecrets, state.Child.ProcessKey = login.Identity(), login.ProcessKey()
	}
	m.told, state.LateReports = m.countReports()
	if m.told.unknown != "" {
		m.logf("launcher: nobody knows how many reports of role %s wait on the disk: %s", m.role, m.told.unknown)
	}
	state.UnsentReports, state.UnansweredReports, state.UnsentReportsUnknown = m.told.unsent, m.told.unanswered, m.told.unknown != ""
	if writer == nil {
		return nil
	}
	if err := writer.WriteFrame(state); err != nil {
		return fmt.Errorf("launcher state: %w", err)
	}
	if state.Child != nil && state.Child.Agent != nil && (state.Child.Agent.Unasked || state.Child.Agent.Compacting) {
		m.mu.Lock()
		active.lastUnasked = state.Child.Agent.Turn
		m.mu.Unlock()
	}
	return nil
}

func (m *manager) unstarted(generation uint64) shimwire.StartDisposition {
	if generation <= m.startMayHaveRun {
		return shimwire.StartMayHaveRun
	}
	return shimwire.StartNotStarted
}

func (m *manager) start(ctx context.Context, command shimwire.LauncherStart, mark startMark) shimwire.LauncherStartResult {
	uncertain := func(reason string) shimwire.LauncherStartResult {
		return shimwire.LauncherStartResult{ID: command.ID, Error: reason, Disposition: shimwire.StartMayHaveRun}
	}
	if err := command.Validate(); err != nil {
		return uncertain(err.Error())
	}
	body, _ := json.Marshal(command)
	refuse := func(cause error) shimwire.LauncherStartResult {
		m.mu.Lock()
		defer m.mu.Unlock()
		result := shimwire.LauncherStartResult{ID: command.ID, Error: cause.Error(), Disposition: m.unstarted(command.Generation)}
		if ended, ok := commandEnded(cause); ok && shimwire.EnvValue(command.Env, workspace.TaskWorktreeNameVariable) != "" {
			exitStatus := ended.Code
			result.CheckoutUnavailable = exitStatus == shimwire.LauncherExitMissingCheckout
		}
		for _, kind := range []shimwire.SessionRefusal{shimwire.SessionGone, shimwire.SessionStoreUnreachable} {
			if errors.Is(cause, kind) {
				result.Session = kind
				break
			}
		}
		if !errors.Is(cause, errConnectionEnded) {
			m.requests[command.ID] = request{body: body, result: result}
		}
		return result
	}
	m.mu.Lock()
	if prior, ok := m.requests[command.ID]; ok {
		result, matches := prior.result.(shimwire.LauncherStartResult)
		mayHaveRun := command.Generation <= m.startMayHaveRun
		m.mu.Unlock()
		if !matches || string(prior.body) != string(body) {
			return uncertain("launcher_start reused an id with a different payload")
		}
		if result.Disposition == shimwire.StartNotStarted && mayHaveRun {
			result.Disposition = shimwire.StartMayHaveRun
		}
		return result
	}
	if current := m.child; current != nil {
		m.mu.Unlock()
		return uncertain(fmt.Sprintf("generation %d is still running", current.generation))
	}
	if m.lastExit != nil && command.Generation <= m.lastExit.Generation {
		m.mu.Unlock()
		return uncertain(fmt.Sprintf("generation %d already exited", command.Generation))
	}
	if command.Generation <= m.lastStop {
		m.mu.Unlock()
		return uncertain(fmt.Sprintf("generation %d was stopped", command.Generation))
	}
	if m.inPane() {
		m.paneState = shimwire.EnvValue(command.Env, "XDG_STATE_HOME")
	}
	m.mu.Unlock()
	if why := m.waitForReports(ctx, mark); why != "" {
		m.mu.Lock()
		defer m.mu.Unlock()
		return shimwire.LauncherStartResult{ID: command.ID, Error: fmt.Sprintf("generation %d waits: %s", command.Generation, why),
			WaitsFor: why, Disposition: m.unstarted(command.Generation)}
	}
	if err := m.beginScope(command.Generation); err != nil {
		return uncertain(err.Error())
	}
	if command.Agent != nil {
		if err := m.agentFilesOfTheImage(*command.Agent, command.Argv); err != nil {
			return refuse(err)
		}
		var missing []string
		if command, missing = withoutMissingPlugins(command, imageFiles); len(missing) > 0 {
			m.logf("launcher: generation %d of role %s: the image of this pod does not have %s, so the agent starts without it",
				command.Generation, m.role, strings.Join(missing, ", "))
		}
	}
	if err := CheckLaunchRules(command, m.roleGenerationDir(command.Generation)); err != nil {
		err = fmt.Errorf("%w; the launcher wrote no file of generation %d and started no process", err, command.Generation)
		m.logf("launcher: refuse the start of generation %d of role %s: %v", command.Generation, m.role, err)
		return refuse(err)
	}
	env, err := workspace.RoleGitEnvironment(os.Environ(), command.Env)
	if err != nil {
		return refuse(err)
	}
	if shimwire.EnvValue(command.Env, runtime.CodexThreadFileVariable) != "" {
		if command.ResumeFile != "" || command.ResumeSession != "" || command.AgentExecutable != "" {
			return refuse(errors.New("a Codex start cannot use Oh My Pi resume or session-writer fields"))
		}
		if err := runtime.CodexInstallFromEnv(command.Env).Validate(); err != nil {
			return refuse(err)
		}
	}
	dir, err := m.writeFiles(command)
	if err != nil {
		return refuse(err)
	}
	if m.cfg.ReapOrphans {
		// Plain `tmux` of the agent starts a server below the launcher, which ends with the run. It must not
		// find the one of its pane, or one that somebody else uses. The directory of the run goes before the
		// end of the run is proved, and tmux then takes the server of the user.
		env = mergeEnv(shimwire.WithoutEnv(env, "TMUX", "TMUX_PANE"), []string{"TMUX_TMPDIR=" + m.private})
	}
	env = shimwire.WithoutEnv(env, launchChainNames()...)
	plan, err := m.planLaunch(ctx, command, env, mark)
	if err != nil {
		endSession(nil, dir)
		return refuse(errors.Join(err, m.endScope(command.Generation)))
	}
	if plan.reporting {
		env = shimwire.WithoutReserved(env)
	}
	if plan.recorded != nil {
		if err := m.recordedEnded(ctx, command.Generation, mark); err != nil {
			endSession(nil, dir)
			return refuse(errors.Join(err, m.endScope(command.Generation)))
		}
	}
	agent, agentErr := plan.agent, plan.agentErr
	// The generation's lifetime bounds its writer connections from before the proxy starts: every
	// end of the generation retires it before the report's receive end closes.
	lifetime := sessionproxy.NewGeneration()
	proxy, clientURL, err := m.startSessionWithAgent(ctx, command, dir, agent, agentErr, lifetime)
	var keeper *claudeKeeper
	var login *AgentLogin
	abandon := func(cause error) shimwire.LauncherStartResult {
		lifetime.End()
		if m.namespaced {
			m.endRoleCommands(command.Generation) // The look below counts only those that are left.
		}
		unended := m.endScope(command.Generation)
		login.Close()
		keeper.close()
		if proxy != nil {
			unended = errors.Join(unended, proxy.Close())
		}
		if unended != nil {
			m.mu.Lock()
			m.startMayHaveRun = max(m.startMayHaveRun, command.Generation)
			m.mu.Unlock()
		}
		if left := errors.Join(unended, rolefile.RemoveTree(dir)); left != nil {
			cause = errors.Join(cause, left)
		}
		return refuse(cause)
	}
	// refuseUnheld ends, as a stop does, a program that has started and whose namespace is not held.
	refuseUnheld := func(active *child, cause error) shimwire.LauncherStartResult {
		go keeper.run()
		go m.wait(active.cmd, active)
		_ = m.state()
		if err := m.end(active, command.Generation, 0); err != nil {
			cause = fmt.Errorf("%w; end role-init and the processes it started: %w", cause, err)
		}
		return refuse(cause)
	}
	if err != nil {
		return abandon(err)
	}
	command.ResumeFile = claudeResumeInWorkspace(command, env)
	if command.ResumeSession != "" {
		file, err := sessionByID(ctx, env, command.ResumeSession, clientURL, m.cfg.resumeLookup, m.stderr)
		if err != nil {
			return abandon(err)
		}
		command.Argv = resumeArgv(command.Argv, command.ResumeSession, file)
		command.ResumeFile = file
	}
	if resumed := cmp.Or(command.ResumeSession, command.ResumeSessionID); resumed != "" {
		command.Argv = shimFlagged(command.Argv, "--"+shimwire.ResumedSessionFlag+"="+resumed)
	}
	if keeper, err = agentKeeper(command, env, clientURL, m.stderr); err != nil {
		return abandon(err)
	}
	keeper.takeSeams(m.cfg)
	if keeper != nil && command.Claim != "" {
		keeper.own(command.Claim, command.Generation, m.launcherID+"-"+strconv.FormatUint(command.Generation, 10))
		if err := keeper.open(ctx, nil); err != nil {
			return abandon(err)
		}
	}
	recreated := false
	var sessions *ompsessions.Conn
	if command.ResumeFile != "" {
		if recreated, sessions, err = resumable(ctx, env, command.ResumeFile, clientURL, m.cfg.resumeLookup, m.stderr); err != nil {
			return abandon(err)
		}
	}
	if !keeper.fenced() {
		if err := keeper.open(ctx, sessions); err != nil {
			return abandon(err)
		}
	} else {
		closeSessions(sessions)
		if err := keeper.startSocket(filepath.Join(dir, claudeSaveSocketName)); err != nil {
			return abandon(err)
		}
		visible := filepath.Join(dir, claudeSaveSocketName)
		if m.namespaced {
			visible = filepath.Join(generationDir(filepath.Join(m.cfg.fixedRoot(), RolePrivateDir), command.Generation), claudeSaveSocketName)
		}
		env = mergeEnv(env, []string{claudeSaveSocketVariable + "=" + visible})
	}
	if err := keeper.checkResumed(); err != nil {
		return abandon(err)
	}
	m.gitLocks.learn(ctx, shimwire.EnvValue(env, "LEGION_WORKSPACE"))
	env = mergeEnv(env, []string{WorkspaceRecreatedVariable + "=" + strconv.FormatBool(recreated)})
	env = testPGEnv(env, m.cfg.TestPostgres, m.cfg.fixedRoot())
	if command.GitHubCredential != nil {
		if err := m.awaitGitHubCredential(ctx, env, command.Generation, *command.GitHubCredential, mark); err != nil {
			return abandon(err)
		}
	}
	env = metadataEnv(env, m.metadataAddress)
	env = watchmanEnv(env, m.watchmanSock)
	env = bytecodeCheckerEnv(env, m.check.bytecodeChecker())
	env = agentPreloadEnv(env, m.namespaced && m.cfg.MicroVM)
	if command.Agent != nil {
		agent, err := resolveAgentExecutable(command, env)
		if err != nil {
			return abandon(err)
		}
		made, err := newWorkspaceOf(ctx, command, env, clientURL, m.cfg.resumeLookup, keeper, m.stderr)
		if err != nil {
			return abandon(err)
		}
		login = NewAgentLogin(m, command)
		active := &child{generation: command.Generation, agent: agent, dir: dir, proxy: proxy, sessions: clientURL, keeper: keeper, taskScope: command.TaskScope,
			login: login, lifetime: lifetime, newWorkspace: made,
			unproven: make(chan struct{}), done: make(chan struct{}),
			agentSpawned: make(chan struct{}), runEnded: make(chan struct{})}
		m.mu.Lock()
		stopped := ctx.Err() != nil || command.Generation <= m.lastStop
		m.mu.Unlock()
		if stopped {
			return abandon(fmt.Errorf("generation %d was stopped before its agent started", command.Generation))
		}
		if m.childStarting != nil {
			m.childStarting(mark)
		}
		if err := m.startAgentRun(ctx, command, env, dir, active, mark); err != nil {
			if active.unheld {
				return refuseUnheld(active, err)
			}
			return abandon(err)
		}
		m.mu.Lock()
		m.child = active
		result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
		m.requests[command.ID] = request{body: body, result: result}
		m.mu.Unlock()
		if keeper != nil {
			keeper.told = func(missed error) { m.conversationMissed(active, missed, time.Now()) }
		}
		go keeper.run()
		go m.wait(active.cmd, active)
		_ = m.state()
		return result
	}
	process, err := m.commandWith(command, env, plan, false)
	if err != nil {
		return abandon(err)
	}
	if m.childStarting != nil {
		m.childStarting(mark)
	}
	m.mu.Lock()
	var refusal error
	if ctx.Err() != nil {
		refusal = errors.New("the launcher's container is stopping; no generation starts")
	} else if command.Generation <= m.lastStop {
		refusal = fmt.Errorf("generation %d was stopped", command.Generation)
	} else if command.GitHubCredential != nil {
		refusal = m.credentialEnded(command.Generation, *command.GitHubCredential, mark)
	}
	if refusal != nil {
		m.mu.Unlock()
		if process.status != nil {
			_ = process.status.Close()
			_ = process.write.Close()
		}
		process.closeReport()
		return abandon(refusal)
	}
	startedBefore := m.startMayHaveRun
	m.startMayHaveRun = max(m.startMayHaveRun, command.Generation)
	if err := process.start(); err != nil {
		m.startMayHaveRun = startedBefore
		m.mu.Unlock()
		process.closeReport()
		return abandon(fmt.Errorf("start child: %w", err))
	}
	active := &child{generation: command.Generation, pid: process.cmd.Process.Pid, agent: agent, process: process.cmd.Process, dir: dir, status: process.status, output: process.output, proxy: proxy, keeper: keeper,
		lifetime: lifetime, unproven: make(chan struct{}), done: make(chan struct{}), taskScope: command.TaskScope}
	if process.receiver != nil {
		active.report = newLaunchReceiver(command.Generation, process.receiver, active.pid, !m.namespaced, m.cfg.launchReceiveGate,
			newLaunchState(command.Generation, m.cfg.launchClock))
		active.report.taken = m.cfg.launchTaken
		process.receiver = nil
	}
	if plan.reporting && !m.namespaced {
		if err := m.holdControllerIsolation(active); err != nil {
			endUnisolatedShim(process.cmd)
			lifetime.End()
			active.report.close()
			flushRoleOutput(process.output)
			m.mu.Unlock()
			return abandon(fmt.Errorf("isolate the controller's shim in a user namespace of its generation: %w", err))
		}
	}
	if m.namespaced && m.cfg.MicroVM {
		if active.space, err = m.holdLocked(active.pid); err != nil {
			active.cmd, active.unheld = process.cmd, true
			m.child = active
			m.mu.Unlock()
			return refuseUnheld(active, err)
		}
	}
	m.child = active
	result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
	m.requests[command.ID] = request{body: body, result: result}
	m.mu.Unlock()
	active.report.start()
	go keeper.run()
	go m.wait(process.cmd, active)
	_ = m.state()
	return result
}

var holdRoleNamespace = func(roleInit int) (*os.File, error) {
	return os.Open("/proc/" + strconv.Itoa(roleInit) + "/ns/user")
}

func flushRoleOutput(output []io.Writer) {
	for _, each := range output {
		if w, ok := each.(*prefixWriter); ok {
			w.flush()
		}
	}
}

func (m *manager) ghRoot(env []string) string {
	switch {
	case m.namespaced:
		return filepath.Join(m.cfg.RolesDir, m.role, RoleGHDir)
	case m.cfg.GHDir != "":
		return m.cfg.GHDir
	}
	return shimwire.EnvValue(env, "LEGION_GH_OWNERS_DIR")
}

const defaultCredentialPoll = time.Second

var errConnectionEnded = errors.New("the daemon connection that sent this start ended before its child started")

func (m *manager) credentialEnded(generation uint64, want shimwire.LauncherGitHubCredential, mark startMark) error {
	stopRefusal := func() error {
		select {
		case <-mark.stopped:
			return fmt.Errorf("a stop of generation %d ended the wait for the role's gh files to hold the credential of this start", generation)
		default:
			return nil
		}
	}
	if err := stopRefusal(); err != nil {
		return err
	}
	if m.stopAsked != nil {
		m.stopAsked()
	}
	select {
	case <-mark.connectionEnded:
		if err := stopRefusal(); err != nil {
			return err
		}
		return errConnectionEnded
	default:
	}
	if bound := time.Duration(want.WaitMs) * time.Millisecond; !time.Now().Before(mark.received.Add(bound)) {
		return fmt.Errorf("the role's gh files did not hold the credential of this start within its bound of %s", bound)
	}
	return nil
}

func (m *manager) awaitGitHubCredential(ctx context.Context, env []string, generation uint64, want shimwire.LauncherGitHubCredential,
	mark startMark) error {
	dir := filepath.Join(m.ghRoot(env), filepath.Dir(filepath.FromSlash(want.HostsFile)))
	ended := func() error {
		if err := m.credentialEnded(generation, want, mark); err != nil {
			return err
		}
		if ctx.Err() != nil {
			return errors.New("the role's gh files do not hold the credential of this start yet")
		}
		return nil
	}
	expired := time.NewTimer(time.Until(mark.received.Add(time.Duration(want.WaitMs) * time.Millisecond)))
	defer expired.Stop()
	poll := m.cfg.credentialPoll
	if poll == 0 {
		poll = defaultCredentialPoll
	}
	tick := time.NewTicker(poll)
	defer tick.Stop()
	for {
		if err := ended(); err != nil {
			return err
		}
		token, err := ghconfig.DirToken(dir)
		matched := err == nil && shimwire.GitHubTokenDigest(token) == want.TokenDigest
		if matched {
			if err := ended(); err != nil {
				return err
			}
		}
		if m.credentialRead != nil {
			m.credentialRead(matched)
		}
		if matched {
			return nil
		}
		select {
		case <-mark.stopped:
		case <-mark.connectionEnded:
		case <-ctx.Done():
		case <-expired.C:
		case <-tick.C:
		}
	}
}

func (m *manager) remember(id string, body []byte, result shimwire.Frame) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.requests[id] = request{body: body, result: result}
}

// command is the process of a start. preloads says that role-init starts Oh My Pi itself, with no shim that would
// give it the preload.
func (m *manager) command(start shimwire.LauncherStart, env []string, preloads bool) (*roleProcess, error) {
	return m.commandWith(start, env, launchPlan{}, preloads)
}

// commandWith is the generation's process for plan. A reporting plan gets the generation's report
// socket: the shim's end goes to role-init, which hands it on, or straight to the controller's shim,
// at a descriptor that the private flag names, and the launcher keeps the receive end. preloads is
// command's.
func (m *manager) commandWith(start shimwire.LauncherStart, env []string, plan launchPlan, preloads bool) (*roleProcess, error) {
	var receiver, sender *os.File
	if plan.reporting {
		var err error
		if receiver, sender, err = launchreport.Socketpair(); err != nil {
			return nil, fmt.Errorf("make the generation's launch report socket: %w", err)
		}
		if m.reportSocketMade != nil {
			m.reportSocketMade(start.Generation, receiver, sender)
		}
	}
	argv := withShimFlags(start.Argv, plan.shimFlags(start.Generation)...)
	if m.namespaced {
		stdout, stderr := m.log.writers(m.role)
		process, err := newRoleProcessWith(RoleInitConfig{
			RoleCover: m.cfg.cover(), Role: m.role, Generation: start.Generation, Argv: argv,
			launch:  m.cfg.roleInitLaunch,
			MicroVM: m.cfg.MicroVM, Preloads: preloads,
		}, env, stdout, stderr, sender)
		if err != nil {
			closeFiles(receiver, sender)
			return nil, err
		}
		process.output = []io.Writer{stdout, stderr}
		process.receiver = receiver
		return process, nil
	}
	argv = reapingShim(argv)
	process := &roleProcess{}
	attr := &syscall.SysProcAttr{Setpgid: true}
	if plan.reporting {
		argv = withShimFlags(argv, launchReportFlag(shimReportFD))
		process.report, process.receiver = sender, receiver
		if err := m.isolateShim(attr); err != nil {
			process.closeReport()
			return nil, err
		}
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = m.cfg.Stdout, m.cfg.Stderr
	cmd.SysProcAttr = attr
	if sender != nil {
		cmd.ExtraFiles = []*os.File{sender}
	}
	process.cmd = cmd
	return process, nil
}

// shimReportFD is the descriptor of the report endpoint in a worker shim: the first one past stdio.
const shimReportFD = 3

func closeFiles(files ...*os.File) {
	for _, file := range files {
		if file != nil {
			_ = file.Close()
		}
	}
}

const reapOrphansFlag = "--" + shimwire.ReapOrphansFlag

func reapingShim(argv []string) []string { return shimFlagged(argv, reapOrphansFlag) }

func shimFlagged(argv []string, flag string) []string {
	if len(argv) < 2 || argv[1] != shimArgument {
		return argv
	}
	return slices.Concat(argv[:2], []string{flag}, argv[2:])
}

func (m *manager) wait(cmd *exec.Cmd, active *child) {
	m.awaitHold(active.space)
	var reported *syscall.WaitStatus
	if active.status != nil {
		raw, _ := io.ReadAll(active.status)
		_ = active.status.Close()
		reported = parseStatus(raw)
	}
	m.mu.Lock()
	waited := active.waited
	m.mu.Unlock()
	waitErr := error(nil)
	if waited != nil {
		waitErr = waited()
		m.agentProgramEnded(active)
	} else {
		waitErr = cmd.Wait()
	}
	if waitErr != nil && cmd.ProcessState == nil {
		m.logf("launcher: wait for generation %d: %v", active.generation, waitErr)
	}
	flushRoleOutput(active.output)
	if m.namespaced {
		m.endRoleCommands(active.generation) // The look below counts only those that are left.
	}
	sweepErr := m.endScope(active.generation)
	if sweepErr != nil && m.namespaced && m.letGoOfEnded(active.space, cmd.ProcessState) {
		sweepErr = m.endScope(active.generation) // That leaves the commands.
	}
	if sweepErr != nil {
		m.logf("launcher: generation %d of role %s: end what is left of the role: %v", active.generation, m.role, sweepErr)
	}
	exit := exitOf(cmd.ProcessState, active.generation)
	switch {
	case reported != nil:
		exit = exitOfStatus(*reported, active.generation)
	case m.namespaced && cmd.ProcessState != nil && cmd.ProcessState.Exited() && cmd.ProcessState.ExitCode() == RoleInitMissingCheckoutExit:
		exit = shimwire.LauncherExit{Generation: active.generation, Code: shimwire.LauncherExitMissingCheckout}
	case m.namespaced && cmd.ProcessState != nil && cmd.ProcessState.Exited() && cmd.ProcessState.ExitCode() == RoleInitSetupFailedExit:
		exit = shimwire.LauncherExit{Generation: active.generation, Code: shimwire.LauncherExitSetupFailed}
		m.logf("launcher: generation %d of role %s: role-init failed before it started the shim; its own lines above say why",
			active.generation, m.role)
	}
	m.mu.Lock()
	forced := active.forcedExit
	m.mu.Unlock()
	if forced != nil {
		exit = shimwire.LauncherExit{Generation: active.generation, Code: *forced}
	}
	seesScope := active.taskScope && (m.namespaced || m.cfg.ReapOrphans || active.isolated) && cmd.ProcessState != nil
	exit.ScopeEnded = seesScope && sweepErr == nil
	m.mu.Lock()
	end := active.stopBy
	m.mu.Unlock()
	if end.IsZero() {
		end = time.Now().Add(m.cfg.StopGrace)
	}
	active.keeper.finish(end.Add(-sessionDrain))
	active.retire()
	active.report.close()
	m.mu.Lock()
	unsaved := active.unsaved != nil
	m.mu.Unlock()
	if unsaved {
		_ = m.state()
	}
	if active.proxy != nil {
		_ = active.proxy.Close()
	}
	if sweepErr != nil {
		_ = rolefile.RemoveTree(active.dir)
		unproven := exit
		m.mu.Lock()
		m.lastExit = &unproven
		m.mu.Unlock()
		_ = m.state()
		close(active.unproven)
		m.endScopeUntilSeen(active.generation)
		exit.ScopeEnded = seesScope
	}
	if active.isolated {
		// Nothing of the generation is left, so the launcher lets go of the shim's namespace.
		m.mu.Lock()
		m.letGoLocked(active.space)
		if active.signer != nil {
			_ = active.signer.Close()
			active.signer = nil
		}
		m.mu.Unlock()
	}
	active.login.Close()
	m.endRoleCommands(active.generation)
	m.mu.Lock()
	if m.child == active {
		m.child = nil
		m.lastExit = &exit
	}
	_ = rolefile.RemoveTree(active.dir)
	close(active.done)
	m.mu.Unlock()
	_ = m.state()
}

func (m *manager) stop(command shimwire.LauncherStop) shimwire.LauncherStopResult {
	if err := command.Validate(); err != nil {
		return shimwire.LauncherStopResult{ID: command.ID, Error: err.Error()}
	}
	body, _ := json.Marshal(command)
	m.mu.Lock()
	if prior, ok := m.requests[command.ID]; ok {
		result, matches := prior.result.(shimwire.LauncherStopResult)
		m.mu.Unlock()
		if !matches || string(prior.body) != string(body) {
			return shimwire.LauncherStopResult{ID: command.ID, Error: "launcher_stop reused an id with a different payload"}
		}
		return result
	}
	active := m.child
	if active != nil && active.generation > command.Generation {
		active = nil
	}
	m.mu.Unlock()
	if active != nil && active.generation != command.Generation {
		return shimwire.LauncherStopResult{ID: command.ID, Error: fmt.Sprintf("generation %d is running, not %d", active.generation, command.Generation)}
	}
	if err := m.end(active, command.Generation, time.Duration(command.GraceMs)*time.Millisecond); err != nil {
		result := shimwire.LauncherStopResult{ID: command.ID, Error: err.Error()}
		if !errors.Is(err, errRoleMayRun) {
			m.remember(command.ID, body, result)
		}
		return result
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	// The orders of a role come one after another, so no start goes on now. In a pod's own namespaces a
	// generation without an exit has run no program, and each command of its start has ended with it.
	ran := m.lastExit != nil && m.lastExit.Generation == command.Generation
	proven := m.seesTheEnd() || m.namespaced && !ran || ran && m.lastExit.ScopeEnded
	result := shimwire.LauncherStopResult{ID: command.ID, OK: true, ScopeEnded: command.ProveScope && proven}
	m.lastStop = max(m.lastStop, command.Generation)
	m.requests[command.ID] = request{body: body, result: result}
	return result
}

// end ends generation and what it left. active is its program, if it has one.
func (m *manager) end(active *child, generation uint64, grace time.Duration) error {
	if active != nil {
		if err := m.endGeneration(active, grace); err != nil {
			return err
		}
	}
	return m.endScope(generation)
}

func (m *manager) stopActive() {
	m.mu.Lock()
	active := m.child
	m.mu.Unlock()
	for {
		err := m.end(active, m.scope, m.cfg.StopGrace)
		switch {
		case err == nil:
			return
		case !m.namespaced && !m.cfg.ReapOrphans:
			panic(err)
		}
		m.logf("launcher: stop role %s: %v", m.role, err)
		if !m.cfg.ReapOrphans {
			return
		}
		// No container ends with this launcher, so what it leaves now goes on.
	}
}

const roleEndRetry = time.Second

// letGoOfEnded lets go of a space whose role-init has seen itself, as its exit says, that nothing of it
// is left. So the space needs no look of the launcher's.
func (m *manager) letGoOfEnded(space *roleSpace, roleInit *os.ProcessState) bool {
	if roleInit == nil || roleInit.ExitCode() != 0 {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.letGoLocked(space)
	return true
}

// beginScope makes generation the one that can have processes below the launcher. It does so only
// when nothing is left of the one before. It holds the lock from that look on, so an end that is owed
// can never reach the new generation.
func (m *manager) beginScope(generation uint64) error {
	m.scopeMu.Lock()
	defer m.scopeMu.Unlock()
	if generation < m.scope {
		return fmt.Errorf("generation %d is older than generation %d, which has begun", generation, m.scope)
	}
	if err := m.endScopeLocked(m.scope); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.scope = generation
	// A start that lost its connection comes again with the same generation.
	delete(m.commandsEnded, generation)
	return nil
}

// seesTheEnd says that the launcher sees by itself when nothing is left of a run. Elsewhere the end of a
// PID namespace or of the container ends what is left.
func (m *manager) seesTheEnd() bool { return m.cfg.ReapOrphans || m.namespaced && m.cfg.MicroVM }

// endScope ends every process of the run, and returns nil only when it has seen that none is left. With
// Config.ReapOrphans these are all below the launcher that it has not started for itself, and in a
// microVM all in the namespaces it holds. Where the launcher sees the end, each of its words that a
// generation has ended comes from here. An older generation than the one begun last has nothing: it
// was looked for before that one began. After an error the launcher owes the end and goes on by itself,
// so no caller has to ask again. In a pod's own namespaces outside a microVM the kernel ends each of
// them with its first process, and only a command that outlived its end is left. In a microVM such a
// command can stand outside the namespaces. A microVM launcher that is not namespaced holds the
// namespace of an isolated controller's shim, and ends it here too.
func (m *manager) endScope(generation uint64) error {
	if m.cfg.sweepFault != nil {
		if err := m.cfg.sweepFault(generation); err != nil {
			return err
		}
	}
	m.scopeMu.Lock()
	defer m.scopeMu.Unlock()
	return m.endScopeLocked(generation)
}

func (m *manager) endScopeLocked(generation uint64) error {
	if generation < m.scope {
		return nil
	}
	var left error
	if m.namespaced && m.commandsLeft.Load() > 0 {
		left = fmt.Errorf("%w: %w", errRoleMayRun, errCommandLeft)
	}
	m.mu.Lock()
	held := len(m.spaces) != 0
	m.mu.Unlock()
	if !m.seesTheEnd() && !held || m.scope == 0 {
		return left
	}
	m.cancelRoleCommands(m.scope)
	var err error
	if m.cfg.ReapOrphans {
		err = m.guard.endBelow(func() error { return takeOrphans([]*manager{m}, m.guard) })
	} else {
		m.mu.Lock()
		spaces := slices.Collect(maps.Keys(m.spaces)) // No command that is not in it can start any more.
		m.mu.Unlock()
		err = cmp.Or(m.endSpaces(spaces...), left)
	}
	if err != nil && !m.endOwed {
		m.logf("launcher: end generation %d of role %s: %v; it goes on", m.scope, m.role, err)
		go m.payOwedEnd()
	}
	m.endOwed = err != nil
	return err
}

func (m *manager) payOwedEnd() {
	for owed := true; owed; {
		time.Sleep(roleEndRetry)
		m.scopeMu.Lock()
		if m.endOwed {
			_ = m.endScopeLocked(m.scope)
		}
		owed = m.endOwed
		m.scopeMu.Unlock()
	}
}

func (m *manager) endScopeUntilSeen(generation uint64) {
	for {
		time.Sleep(roleEndRetry)
		if m.endScope(generation) == nil {
			m.logf("launcher: generation %d of role %s: nothing is left of the role", generation, m.role)
			return
		}
	}
}

func generationDir(private string, generation uint64) string {
	return filepath.Join(private, shimwire.GenerationDir(generation))
}

// roleGenerationDir is where the role's own processes see the files of a generation's start: role-init
// binds the launcher's copy there in a namespaced role.
func (m *manager) roleGenerationDir(generation uint64) string {
	if m.namespaced {
		return generationDir(filepath.Join(m.cfg.fixedRoot(), RolePrivateDir), generation)
	}
	return generationDir(m.private, generation)
}

func (m *manager) writeFiles(command shimwire.LauncherStart) (string, error) {
	entries, err := os.ReadDir(m.private)
	if err != nil {
		return "", fmt.Errorf("read the private directory: %v", err)
	}
	for _, entry := range entries {
		if err := rolefile.RemoveTree(filepath.Join(m.private, entry.Name())); err != nil {
			return "", fmt.Errorf("clear %s from the private directory: %v", entry.Name(), err)
		}
	}
	dir := generationDir(m.private, command.Generation)
	if err := os.Mkdir(dir, 0o700); err != nil {
		return "", fmt.Errorf("make credential directory for generation %d: %v", command.Generation, err)
	}
	for name, content := range command.Files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			_ = rolefile.RemoveTree(dir)
			return "", fmt.Errorf("make the directory of %s for generation %d: %v", name, command.Generation, err)
		}
		if err := writeCredential(file, content); err != nil {
			_ = rolefile.RemoveTree(dir)
			return "", fmt.Errorf("write credential %s for generation %d: %v", name, command.Generation, err)
		}
	}
	return dir, nil
}

type roleLog struct {
	mu             sync.Mutex
	stdout, stderr io.Writer
}

func (l *roleLog) writers(role string) (stdout, stderr io.Writer) {
	if l.stdout != nil {
		stdout = &prefixWriter{log: l, out: l.stdout, prefix: role + ": "}
	}
	if l.stderr != nil {
		stderr = &prefixWriter{log: l, out: l.stderr, prefix: role + ": "}
	}
	return stdout, stderr
}

func (l *roleLog) linef(format string, args ...any) {
	if l.stderr == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_, _ = fmt.Fprintf(l.stderr, format+"\n", args...)
}

const maxLogLine = 64 * 1024

type prefixWriter struct {
	log     *roleLog
	out     io.Writer
	prefix  string
	partial []byte
	line    []byte
}

func (w *prefixWriter) Write(p []byte) (int, error) {
	w.log.mu.Lock()
	defer w.log.mu.Unlock()
	start, scanned := 0, len(w.partial)
	w.partial = append(w.partial, p...)
	for {
		rest := w.partial[start:]
		end := bytes.IndexByte(rest[scanned:], '\n')
		switch {
		case end >= 0:
			end += scanned
			w.emit(rest[:end+1], false)
			start, scanned = start+end+1, 0
		case len(rest) >= maxLogLine:
			cut := logLineCut(rest[:maxLogLine])
			w.emit(rest[:cut], true)
			start, scanned = start+cut, len(rest)-cut
		default:
			if start > 0 {
				w.partial = w.partial[:copy(w.partial, rest)]
			}
			return len(p), nil
		}
	}
}

func (w *prefixWriter) emit(line []byte, cut bool) {
	w.line = append(append(w.line[:0], w.prefix...), line...)
	if cut {
		w.line = append(w.line, '\n')
	}
	_, _ = w.out.Write(w.line)
}

func logLineCut(run []byte) int {
	for i := len(run) - 1; i > 0; i-- {
		if redact.EndsURLByte(run[i]) {
			return i + 1
		}
	}
	return len(run)
}

func (w *prefixWriter) flush() {
	w.log.mu.Lock()
	defer w.log.mu.Unlock()
	if len(w.partial) > 0 {
		w.emit(w.partial, true)
		w.partial = w.partial[:0]
	}
}

func writeCredential(path, content string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return err
	}
	_, err = file.WriteString(content)
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	return err
}

func (m *manager) startSession(ctx context.Context, command shimwire.LauncherStart, env []string, dir string) (*sessionproxy.Proxy, string, error) {
	agent, err := resolveAgentExecutable(command, env)
	return m.startSessionWithAgent(ctx, command, dir, agent, err, sessionproxy.NewGeneration())
}

func (m *manager) startSessionWithAgent(ctx context.Context, command shimwire.LauncherStart, dir, agentExecutable string, agentErr error, lifetime *sessionproxy.Generation) (*sessionproxy.Proxy, string, error) {
	database := m.cfg.SessionDatabase
	if database == (ompsessions.Database{}) || shimwire.EnvValue(command.Env, runtime.CodexThreadFileVariable) != "" {
		return nil, "", nil
	}
	generation := command.Generation
	config := sessionproxy.Config{
		Instance: database.Instance, ImpersonateServiceAccount: database.ImpersonateServiceAccount, NewDialer: m.cfg.SessionDialer,
		ProofTimeout: m.proofTimeout(), Drain: sessionDrain, Log: m.stderr, StartCurl: m.guard.starter(),
	}
	if database.WriterAudience != "" {
		if !m.cfg.MicroVM {
			if err := requireTraceScope(m.cfg.traceScopeFile()); err != nil {
				return nil, "", fmt.Errorf("generation %d: %v", generation, err)
			}
		}
		if agentErr != nil {
			return nil, "", fmt.Errorf("generation %d: %v", generation, agentErr)
		}
		peer, err := sessionPeerForAgent(m, generation, agentExecutable, command.Agent != nil)
		if err != nil {
			return nil, "", fmt.Errorf("generation %d: %v", generation, err)
		}
		peer.lifetime = lifetime
		config.WriterAudience = database.WriterAudience
		config.WriterTokenFile = filepath.Join(m.cfg.RolesDir, SessionWriterDirName, SessionWriterTokenFile)
		config.Admit = peer.admit
		config.Generation = lifetime
	}
	if step := m.cfg.sessionStep; step != nil {
		config.OnStep = func(at sessionproxy.Step, peer sessionproxy.Peer) { step(generation, at, peer) }
	}
	local := ompsessions.Endpoint{SocketDir: dir, Database: database.Name, User: database.User}
	agent := local
	if m.namespaced {
		agent.SocketDir = generationDir(filepath.Join(m.cfg.fixedRoot(), RolePrivateDir), generation)
	}
	if err := writeCredential(filepath.Join(dir, ompsessions.DSNFileName), agent.AgentURL()); err != nil {
		return nil, "", fmt.Errorf("write the session database URL for generation %d: %v", generation, err)
	}
	config.Socket = local.Socket()
	proxy, err := sessionproxy.Start(ctx, config)
	if err != nil {
		return nil, "", fmt.Errorf("the session database proxy for generation %d: %v", generation, err)
	}
	return proxy, local.ClientURL(), nil
}

func (m *manager) proofTimeout() time.Duration { return m.cfg.StopGrace / 2 }

const sessionDrain = time.Second

func endSession(proxy *sessionproxy.Proxy, dir string) error {
	var err error
	if proxy != nil {
		err = proxy.Close()
	}
	return errors.Join(err, rolefile.RemoveTree(dir))
}

func resumable(ctx context.Context, env []string, file, clientURL string, lookup resumeLookup, log io.Writer) (recreated bool, conn *ompsessions.Conn, err error) {
	sessions, err := newSessionDial(env, clientURL, lookup)
	if err != nil {
		return false, nil, fmt.Errorf("resume session %s: %w: %v", file, shimwire.SessionStoreUnreachable, err)
	}
	written, conn, err := sessionWritten(ctx, sessions, file)
	if err != nil {
		return false, nil, err
	}
	return !workspaceMadeAfter(written, env, file, log).IsZero(), conn, nil
}

func workspaceMadeAfter(written time.Time, env []string, file string, log io.Writer) time.Time {
	dir := shimwire.EnvValue(env, "LEGION_WORKSPACE")
	if dir == "" {
		return time.Time{}
	}
	created, ok, err := workspace.Created(dir)
	if err != nil && log != nil {
		fmt.Fprintf(log, "legion launcher: resume session %q: %v; the workspace is taken as not recreated\n", file, err)
	}
	if err != nil || !ok || !written.Before(created) {
		return time.Time{}
	}
	return created
}

// newWorkspaceOf is when the workspace was made, if that was after the last line of the conversation that the agent goes on
// with, and zero otherwise. Oh My Pi keeps its conversations itself, so no keeper knows when that line was written.
func newWorkspaceOf(ctx context.Context, command shimwire.LauncherStart, env []string, clientURL string, lookup resumeLookup,
	keeper *claudeKeeper, log io.Writer) (time.Time, error) {
	conversation := command.Agent.Conversation
	if command.Agent.Program != shimwire.AgentProgramOhMyPi {
		return keeper.newWorkspace(ctx, env, log)
	}
	if conversation == "" || shimwire.EnvValue(env, ompsessions.StorageVariable) != ompsessions.SQLStorage {
		return time.Time{}, nil
	}
	file, err := sessionByID(ctx, env, conversation, clientURL, lookup, log)
	if err == nil {
		var sessions sessionDial
		if sessions, err = newSessionDial(env, clientURL, lookup); err == nil {
			var written time.Time
			var conn *ompsessions.Conn
			if written, conn, err = sessionWritten(ctx, sessions, file); err == nil {
				closeSessions(conn)
				return workspaceMadeAfter(written, env, file, log), nil
			}
		}
	}
	if errors.Is(err, shimwire.SessionGone) {
		return time.Time{}, nil
	}
	return time.Time{}, err
}

func sessionWritten(parent context.Context, sessions sessionDial, file string) (time.Time, *ompsessions.Conn, error) {
	var written time.Time
	var found bool
	conn, err := sessions.dial(parent, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		written, found, err = ompsessions.Written(ctx, conn, file)
		return err
	})
	if err != nil {
		return time.Time{}, nil, fmt.Errorf("resume session %s: %w: %v", file, shimwire.SessionStoreUnreachable, err)
	}
	if !found {
		closeSessions(conn)
		return time.Time{}, nil, fmt.Errorf("resume session %s: %w", file, shimwire.SessionGone)
	}
	return written, conn, nil
}

func sessionByID(ctx context.Context, env []string, id, clientURL string, lookup resumeLookup, log io.Writer) (string, error) {
	sessions, err := newSessionDial(env, clientURL, lookup)
	if err != nil {
		return "", fmt.Errorf("resume session %s: %w: %v", id, shimwire.SessionStoreUnreachable, err)
	}
	var file string
	var found, unlisted bool
	conn, err := sessions.dial(ctx, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		file, found, unlisted, err = ompsessions.FindByID(ctx, conn, id)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("resume session %s: %w: %v", id, shimwire.SessionStoreUnreachable, err)
	}
	closeSessions(conn)
	if !found {
		return "", fmt.Errorf("resume session %s: %w", id, shimwire.SessionGone)
	}
	if unlisted && log != nil {
		fmt.Fprintf(log, "legion launcher: warning: resume session %q: the id table leads to no file of the session, which was found by its name: %q\n", id, file)
	}
	return file, nil
}

func resumeArgv(argv []string, id, file string) []string {
	resumed := slices.Clone(argv)
	for i, arg := range resumed {
		if arg == "--resume="+id {
			resumed[i] = "--resume=" + file
		}
	}
	return resumed
}

func mergeEnv(base, updates []string) []string {
	values := map[string]string{}
	order := make([]string, 0, len(base)+len(updates))
	add := func(entry string) {
		name, value, ok := strings.Cut(entry, "=")
		if !ok || name == "" {
			return
		}
		if _, seen := values[name]; !seen {
			order = append(order, name)
		}
		values[name] = value
	}
	for _, entry := range base {
		add(entry)
	}
	for _, entry := range updates {
		add(entry)
	}
	out := make([]string, 0, len(order))
	for _, name := range order {
		out = append(out, name+"="+values[name])
	}
	return out
}

func exitOf(state *os.ProcessState, generation uint64) shimwire.LauncherExit {
	if state != nil {
		if status, ok := state.Sys().(syscall.WaitStatus); ok {
			return exitOfStatus(status, generation)
		}
	}
	return shimwire.LauncherExit{Generation: generation, Code: -1}
}

func randomID() string {
	var bytes [16]byte
	if _, err := rand.Read(bytes[:]); err != nil {
		panic(err)
	}
	return hex.EncodeToString(bytes[:])
}
