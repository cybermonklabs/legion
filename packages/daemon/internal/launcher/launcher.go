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
	PaneDispatch func() (*dispatch.HTTPClient, error)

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
	prepareClient                                        func(context.Context, shimwire.HarnessIdentity, []string, io.Writer) (*os.File, os.FileInfo, error)
	agentClaudeWrapper                                   string
	harnessDefaults                                      string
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

const (
	reconnectDelay = time.Second
	reconnectCap   = 30 * time.Second
)

func reconnectPause(n int) time.Duration {
	pause := reconnectDelay
	for i := 1; i < n && pause < reconnectCap; i++ {
		pause *= 2
	}
	return min(pause, reconnectCap)
}

const WorkspaceFlag = "workspace"

type redialClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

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
	cfg.ReapOrphans = cfg.ReapOrphans || cfg.RolesDir == "" && os.Getpid() == 1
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
	defer func() { m.prepared.close() }()
	defer func() { m.recovery.close() }()
	defer func() {
		if attempt := m.awaiting; attempt != nil {
			<-attempt.done
		}
	}()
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

func (m *manager) canPrepareHarnesses() bool {
	return m.namespaced || m.role == "controller"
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
	defaultOMP, err := runtimeOMP(m.cfg.harnessDefaults)
	if err != nil {
		return false, fmt.Errorf("read the runtime image's default harness: %w", err)
	}
	hello := shimwire.LauncherHello{
		Token: token, Sandbox: m.cfg.Sandbox, Role: m.role, PodUID: m.cfg.PodUID, LauncherID: m.launcherID, CredentialWait: true,
		ResumesBySession: true, ReadsWorkspace: true, ActsAfterGiveUp: true, NestedFiles: true, AgentPrograms: agentPrograms, Orders: controllerOrders,
		TaskWorktrees: m.namespaced, SendsReports: true, DispatchTaskStart: true, EnvoyProgram: m.runsEnvoyProgram(),
		PreparedAgentClaude: m.canPrepareHarnesses(),
		PreparesHarnesses:   m.canPrepareHarnesses(), GitHubFileHandoff: m.canPrepareHarnesses(), DefaultOMP: defaultOMP,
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
	if attempt := m.awaiting; attempt != nil {
		// A stop decoded on the new stream must also interrupt the old wait.
		select {
		case <-attempt.mark.stopped:
		default:
			commands.starts[attempt.generation] = []chan struct{}{attempt.mark.stopped}
		}
	}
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
	if attempt := m.awaiting; attempt != nil {
		select {
		case <-attempt.done:
			commands.answered(attempt.generation, attempt.mark)
			m.awaiting = nil
			// The former request has no waiter here. Reconcile by state alone.
			if err := m.state(); err != nil {
				return true, err
			}
		case <-commands.ended:
			return true, errConnectionEnded
		}
	}
	for {
		next := commands.next()
		if next.err != nil {
			return true, fmt.Errorf("read command: %w", next.err)
		}
		var answer shimwire.Frame
		switch command := next.frame.(type) {
		case shimwire.LauncherPrepareHarness:
			m.prepared.close()
			preparing, cancel := commands.beginPreparation(ctx, m, command.Generation)
			m.prepared, answer = m.prepareHarness(preparing, command, defaultOMP)
			cancel()
		case shimwire.LauncherDiscardHarness:
			m.discardPreparation(command)
			answer = shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true}
		case shimwire.LauncherStart:
			prepared := m.prepared
			if m.recovery != nil && command.PreparedHarness == m.recovery.request.ID {
				prepared = m.recovery
			}
			if command.AwaitCredential {
				credential := command.GitHubCredential
				lateGitHub := credential != nil && credential.AfterStop
				next.mark.publish = func(stopped uint64) error {
					var deadline time.Time
					if credential != nil {
						deadline = next.mark.received.Add(time.Duration(credential.WaitMs) * time.Millisecond)
					}
					files, err := commands.credential(ctx, writer, command.ID, stopped, next.mark, deadline)
					if err != nil {
						return err
					}
					if lateGitHub && credential.DirectDelivery {
						if files == nil || !maps.Equal(credential.FileDigests, shimwire.GitHubFileDigests(files.Files)) {
							return errors.New("the daemon did not send the complete GitHub file inventory for the replacement")
						}
						return writeGitHubFiles(m.ghRoot(nil), files.Files)
					}
					if files != nil {
						return errors.New("the daemon sent GitHub files outside their direct retirement handoff")
					}
					return nil
				}
			}
			if prepared == nil {
				answer = m.runStart(ctx, command, next.mark, nil)
			} else {
				if prepared == m.recovery && command.Replace == nil && !command.AwaitCredential && command.Generation == prepared.request.Generation {
					// The full, decoded held command is the handoff. A transport EOF
					// must not turn it into a terminal refusal before the first fork.
					next.mark.connectionEnded = nil
				}
				next.mark.waiting = make(chan struct{})
				attempt := &harnessAttempt{generation: command.Generation, mark: next.mark, done: make(chan shimwire.LauncherStartResult, 1)}
				go func() { attempt.done <- m.runStart(ctx, command, attempt.mark, prepared) }()
				select {
				case answer = <-attempt.done:
				case <-attempt.mark.waiting:
					select {
					case answer = <-attempt.done:
					case <-commands.ended:
						m.awaiting = attempt
						return true, errConnectionEnded
					}
				}
			}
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
		case shimwire.LauncherCancelTurn, shimwire.LauncherCompact:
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

// A decoded prepared command stays serialized with all later commands. During
// the readiness wait only its transport may be replaced. The result must come
// from startPrepared, including any failure after the process was installed.
type harnessAttempt struct {
	generation uint64
	mark       startMark
	done       chan shimwire.LauncherStartResult
}

func (m *manager) runStart(ctx context.Context, command shimwire.LauncherStart, mark startMark, prepared *preparedHarness) shimwire.LauncherStartResult {
	result := m.startPrepared(ctx, command, mark, prepared)
	m.mu.Lock()
	handed := m.child != nil && m.child.harness == prepared
	m.mu.Unlock()
	if prepared != nil && prepared == m.recovery {
		if handed || result.OK {
			m.recovery = nil
		}
	} else if !handed {
		prepared.close()
	}
	if prepared == m.prepared {
		m.prepared = nil
	}
	return result
}

// An unused preparation belongs to the requesting connection. A retained
// executable belongs to the failed replacement until consumed, superseded or
// closed by serveUntil. A delayed preparation discard must not release it.
func (m *manager) discardPreparation(command shimwire.LauncherDiscardHarness) {
	if p := m.prepared; p != nil && p.request.ID == command.ID && p.request.Generation == command.Generation {
		p.close()
		m.prepared = nil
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
	waiting         chan struct{}
	publish         func(stopped uint64) error
}

func (m startMark) harnessStartAllowed() error {
	select {
	case <-m.stopped:
		return errors.New("the prepared generation was stopped")
	case <-m.connectionEnded:
		return errConnectionEnded
	default:
		return nil
	}
}

type commandQueue struct {
	mu              sync.Mutex
	frames          []readCommand
	ready           chan struct{}
	starts          map[uint64][]chan struct{}
	preparing       func(readCommand)
	credentialReady *pendingCredential
	ended           chan struct{}
}

type pendingCredential struct {
	id, challenge string
	answer        chan shimwire.LauncherCredentialReady
}

func newCommandQueue() *commandQueue {
	return &commandQueue{ready: make(chan struct{}, 1), starts: map[uint64][]chan struct{}{}, ended: make(chan struct{})}
}

func (q *commandQueue) beginPreparation(parent context.Context, m *manager, generation uint64) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(parent)
	interrupt := func(in readCommand) {
		if in.err != nil {
			cancel()
			return
		}
		stop, ok := in.frame.(shimwire.LauncherStop)
		if !ok || stop.Validate() != nil {
			return
		}
		m.mu.Lock()
		_, answered := m.requests[stop.ID]
		cancelStop := stop.Generation >= generation
		if m.child != nil {
			cancelStop = stop.Generation == m.child.generation || stop.Generation == generation
		}
		m.mu.Unlock()
		if !answered && cancelStop {
			cancel()
		}
	}
	q.mu.Lock()
	for _, queued := range q.frames {
		interrupt(queued)
	}
	q.preparing = interrupt
	q.mu.Unlock()
	return ctx, func() { q.mu.Lock(); q.preparing = nil; q.mu.Unlock(); cancel() }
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
		if q.preparing != nil {
			q.preparing(next)
		}
		switch command := frame.(type) {
		case shimwire.LauncherStart:
			next.mark = startMark{received: time.Now(), stopped: make(chan struct{}), connectionEnded: q.ended}
			q.starts[command.Generation] = append(q.starts[command.Generation], next.mark.stopped)
		case shimwire.LauncherCredentialReady:
			if pending := q.credentialReady; pending != nil && command.ID == pending.id && command.Challenge == pending.challenge {
				select {
				case pending.answer <- command:
				default:
				}
			}
			q.mu.Unlock()
			continue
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

func (q *commandQueue) credential(ctx context.Context, writer *shimwire.Writer, id string, stopped uint64, mark startMark, deadline time.Time) (*shimwire.LauncherGitHubFiles, error) {
	pending := &pendingCredential{id: id, challenge: randomID(), answer: make(chan shimwire.LauncherCredentialReady, 1)}
	q.mu.Lock()
	q.credentialReady = pending
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.credentialReady = nil
		q.mu.Unlock()
	}()
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: id, StoppedGeneration: stopped, Challenge: pending.challenge}); err != nil {
		return nil, err
	}
	bound := time.Minute
	if !deadline.IsZero() {
		bound = min(bound, time.Until(deadline))
	}
	timer := time.NewTimer(bound)
	defer timer.Stop()
	var reply shimwire.LauncherCredentialReady
	select {
	case reply = <-pending.answer:
	case <-mark.connectionEnded:
		// read enqueues a matching complete response before reporting EOF.
		select {
		case reply = <-pending.answer:
		default:
			return nil, errConnectionEnded
		}
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-mark.stopped:
		return nil, errors.New("the pending replacement was stopped")
	case <-timer.C:
		return nil, errors.New("the replacement credential handoff timed out")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !reply.Ready {
		return nil, errors.New("the daemon did not publish the replacement credential")
	}
	if !deadline.IsZero() && !time.Now().Before(deadline) {
		return nil, errors.New("the replacement credential handoff timed out")
	}
	mark.connectionEnded = nil
	return reply.GitHub, mark.harnessStartAllowed()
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
	starting     string
	generation   uint64
	taskScope    bool
	pid          int
	agent        string
	harness      *preparedHarness
	resume       harnessResume
	agentRun     *shimwire.LauncherAgent
	lastUnasked  string
	orders       agentrun.Orders
	agentSecrets *shimwire.AgentSecretsHello
	login        *AgentLogin
	closeClient  func()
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
	status       *os.File
	output       []io.Writer
	proxy        *sessionproxy.Proxy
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
	lastStart          *shimwire.LauncherStartResult
	lastStop           uint64
	startMayHaveRun    uint64
	requests           map[string]request
	prepared           *preparedHarness
	awaiting           *harnessAttempt
	recovery           *preparedHarness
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
	state := shimwire.LauncherState{LastExit: m.lastExit, LastStart: m.lastStart}
	var login *AgentLogin
	active := m.child
	if active != nil {
		state.Child = &shimwire.LauncherChild{Generation: active.generation, PID: active.pid, Starting: active.starting, AgentSecrets: active.agentSecrets}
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
	return m.startPrepared(ctx, command, mark, nil)
}

func (m *manager) startPrepared(ctx context.Context, command shimwire.LauncherStart, mark startMark, prepared *preparedHarness) shimwire.LauncherStartResult {
	uncertain := func(reason string) shimwire.LauncherStartResult {
		return shimwire.LauncherStartResult{ID: command.ID, Error: reason, Disposition: shimwire.StartMayHaveRun}
	}
	if err := command.Validate(); err != nil {
		return uncertain(err.Error())
	}
	body, _ := json.Marshal(command)
	replacementCommitted := false
	resume := harnessResumeOf(command)
	var recovery *preparedHarness
	var stoppedGeneration uint64
	oldStopped := false
	defer func() { recovery.close() }()
	refuse := func(cause error) shimwire.LauncherStartResult {
		m.mu.Lock()
		defer m.mu.Unlock()
		result := shimwire.LauncherStartResult{ID: command.ID, Error: cause.Error(), Disposition: m.unstarted(command.Generation)}
		if ended, ok := commandEnded(cause); ok && shimwire.EnvValue(command.Env, workspace.TaskWorktreeNameVariable) != "" {
			exitStatus := ended.Code
			result.CheckoutUnavailable = exitStatus == shimwire.LauncherExitMissingCheckout
		}
		if oldStopped {
			result.RetiredGeneration = stoppedGeneration
		}
		if !replacementCommitted && command.PreparedHarness != "" && command.Replace != nil {
			if current := m.child; current != nil && current.generation == command.Replace.Generation {
				result.PreservedGeneration = current.generation
			}
		}
		if oldStopped && recovery != nil {
			result.Recovery = &shimwire.LauncherHarnessRecovery{
				ID: recovery.request.ID, StoppedGeneration: stoppedGeneration, Harness: recovery.request.Harness,
			}
			m.recovery.close()
			m.recovery, recovery = recovery, nil
		}
		for _, kind := range []shimwire.SessionRefusal{shimwire.SessionGone, shimwire.SessionStoreUnreachable} {
			if errors.Is(cause, kind) {
				result.Session = kind
				break
			}
		}
		if command.PreparedHarness != "" || !errors.Is(cause, errConnectionEnded) {
			m.rememberLocked(command.ID, body, result)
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
	if current := m.child; current != nil && (command.Replace == nil || current.generation != command.Replace.Generation) {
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
	if m.inPane() && m.child == nil {
		m.paneState = shimwire.EnvValue(command.Env, "XDG_STATE_HOME")
	}
	m.mu.Unlock()
	if why := m.waitForReports(ctx, mark); why != "" {
		m.mu.Lock()
		defer m.mu.Unlock()
		return shimwire.LauncherStartResult{ID: command.ID, Error: fmt.Sprintf("generation %d waits: %s", command.Generation, why),
			WaitsFor: why, Disposition: m.unstarted(command.Generation)}
	}
	if command.Agent != nil {
		if command.PreparedHarness != "" {
			for _, base := range []string{m.private, filepath.Join(m.cfg.fixedRoot(), RolePrivateDir)} {
				if len(filepath.Join(generationDir(base, command.Generation), agentClientSocket)) > 107 {
					return refuse(errors.New("the prepared client socket path is too long"))
				}
			}
			info, err := os.Stat(cmp.Or(m.cfg.agentClaudeWrapper, shimwire.ClaudeRuntimeExecutable))
			if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
				return refuse(errors.New("the selected agent needs an executable Claude wrapper"))
			}
		}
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
	if shimwire.EnvValue(command.Env, runtime.CodexThreadFileVariable) != "" {
		if command.ResumeFile != "" || command.ResumeSession != "" || command.AgentExecutable != "" || command.PreparedHarness != "" {
			return refuse(errors.New("a Codex start cannot use Oh My Pi resume or session-writer fields or a prepared harness"))
		}
		if err := runtime.CodexInstallFromEnv(command.Env).Validate(); err != nil {
			return refuse(err)
		}
	}
	if command.PreparedHarness == "" {
		prepared = nil
	}
	if command.PreparedHarness != "" {
		if err := prepared.checkStart(command, m.cfg.harnessDefaults); err != nil {
			return refuse(err)
		}
	} else {
		tool := startHarnessTool(command.Env)
		if command.Agent != nil {
			tool = "claude"
		}
		selected, err := selectedHarness(tool, command.Env)
		if err != nil {
			return refuse(err)
		}
		if selected.Tool != "" {
			return refuse(errors.New("an operator-selected harness requires preparation before start"))
		}
		if shimwire.IsImageOMP(command.AgentExecutable) {
			image, err := runtimeOMP(m.cfg.harnessDefaults)
			if err != nil {
				return refuse(err)
			}
			if image != nil {
				return refuse(errors.New("the image default requires a prepared executable"))
			}
		}
	}
	env, err := workspace.RoleGitEnvironment(withoutHarnessSelection(os.Environ()), command.Env)
	if err != nil {
		return refuse(err)
	}
	// Taking an ordinary scope ends its predecessor. Reject stale, busy and
	// unprepared starts before touching that scope or its credential files.
	scopeStarted := false
	if command.PreparedHarness == "" {
		if err := m.beginScope(command.Generation); err != nil {
			return uncertain(err.Error())
		}
		scopeStarted = true
	}
	dir, err := m.writeFiles(command, prepared != nil)
	if err != nil {
		if scopeStarted {
			if unended := m.endScope(command.Generation); unended != nil {
				m.mu.Lock()
				m.startMayHaveRun = max(m.startMayHaveRun, command.Generation)
				m.mu.Unlock()
				err = errors.Join(err, unended)
			}
		}
		return refuse(err)
	}
	if m.cfg.ReapOrphans {
		// Plain `tmux` of the agent starts a server below the launcher, which ends with the run. It must not
		// find the one of its pane, or one that somebody else uses. The directory of the run goes before the
		// end of the run is proved, and tmux then takes the server of the user.
		env = mergeEnv(shimwire.WithoutEnv(env, "TMUX", "TMUX_PANE"), []string{"TMUX_TMPDIR=" + m.private})
	}
	proxy, clientURL, err := m.startSession(ctx, command, env, dir)
	var keeper *claudeKeeper
	var login *AgentLogin
	abandon := func(cause error) shimwire.LauncherStartResult {
		var unended error
		if scopeStarted {
			if m.namespaced {
				m.endRoleCommands(command.Generation)
			}
			unended = m.endScope(command.Generation)
		}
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
		var file string
		if prepared != nil && prepared.resume.file != "" {
			file = prepared.resume.file
		} else {
			file, err = sessionByID(ctx, env, command.ResumeSession, clientURL, m.cfg.resumeLookup, m.stderr)
			if err != nil {
				return abandon(err)
			}
		}
		command.Argv = resumeArgv(command.Argv, command.ResumeSession, file)
		command.ResumeFile = file
		resume.file = file
	}
	if resumed := cmp.Or(command.ResumeSession, command.ResumeSessionID); resumed != "" {
		command.Argv = shimFlagged(command.Argv, "--"+shimwire.ResumedSessionFlag+"="+resumed)
	}
	if keeper, err = agentKeeper(command, env, clientURL, m.stderr); err != nil {
		return abandon(err)
	}
	keeper.takeSeams(m.cfg)
	preparedClaude := prepared != nil && resume.claude != ""
	orderedClaude := prepared != nil && resume.program == shimwire.AgentProgramClaudeCode && resume.id != ""
	if preparedClaude && command.ResumeFile != "" || orderedClaude && keeper != nil {
		if keeper == nil {
			return abandon(errors.New("the prepared Claude Code resume has no transcript keeper"))
		}
		keeper.confirming.Store(true)
		keeper.rejected = prepared.rejected
	}
	if keeper != nil && command.Claim != "" {
		keeper.own(command.Claim, command.Generation, m.launcherID+"-"+strconv.FormatUint(command.Generation, 10))
		if prepared == nil {
			if err := keeper.open(ctx, nil); err != nil {
				return abandon(err)
			}
		}
	}
	recreated := false
	var sessions *ompsessions.Conn
	if command.ResumeFile != "" {
		if recreated, sessions, err = resumable(ctx, env, command.ResumeFile, clientURL, m.cfg.resumeLookup, m.stderr); err != nil {
			return abandon(err)
		}
	}
	if prepared != nil || !keeper.fenced() {
		if err := keeper.openForStart(ctx, sessions, prepared == nil); err != nil {
			return abandon(err)
		}
	} else {
		closeSessions(sessions)
	}
	if keeper.fenced() {
		visible := filepath.Join(generationDir(m.private, command.Generation), claudeSaveSocketName)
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
	credential := command.GitHubCredential
	lateGitHub := credential != nil && credential.AfterStop
	if credential != nil && !lateGitHub {
		if err := m.awaitGitHubCredential(ctx, env, command.Generation, *credential, mark); err != nil {
			return abandon(err)
		}
	}
	env = metadataEnv(env, m.metadataAddress)
	env = watchmanEnv(env, m.watchmanSock)
	env = bytecodeCheckerEnv(env, m.check.bytecodeChecker())
	env = agentPreloadEnv(env, m.namespaced && m.cfg.MicroVM)
	finishPrepared := func(active *child, waitReady bool) shimwire.LauncherStartResult {
		if mark.waiting != nil {
			// The process is installed. Only now may another connection report
			// this attempt while the real client waits for its acknowledgement.
			close(mark.waiting)
		}
		if err := m.awaitHarness(ctx, active, mark, waitReady); err != nil {
			select {
			case <-active.done:
				_ = m.state()
			default:
				err = errors.Join(err, m.endGeneration(active, m.cfg.StopGrace))
				select {
				case <-active.done:
				default:
					oldStopped = false
				}
			}
			if oldStopped && recovery != nil && keeper != nil {
				recovery.rejected = keeper.stoppedTranscript()
			}
			return refuse(err)
		}
		result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
		m.remember(command.ID, body, result)
		_ = m.state()
		return result
	}
	startAgent := func() shimwire.LauncherStartResult {
		agent, err := resolveAgentExecutable(command, env, m.cfg.harnessDefaults)
		if err != nil {
			return abandon(err)
		}
		made, err := keeper.newWorkspace(ctx, env, m.stderr)
		if err != nil {
			return abandon(err)
		}
		login = NewAgentLogin(m, command)
		active := &child{generation: command.Generation, agent: agent, dir: dir, proxy: proxy, sessions: clientURL, keeper: keeper, taskScope: command.TaskScope,
			login: login, newWorkspace: made,
			unproven: make(chan struct{}), done: make(chan struct{}),
			agentSpawned: make(chan struct{}), runEnded: make(chan struct{})}
		m.mu.Lock()
		stopped := ctx.Err() != nil || command.Generation <= m.lastStop
		m.mu.Unlock()
		if stopped {
			return abandon(fmt.Errorf("generation %d was stopped before its agent started", command.Generation))
		}
		active.resume, active.harness = resume, prepared
		if prepared != nil {
			active.starting = command.ID
			closeClient, err := serveAgentClient(filepath.Join(dir, agentClientSocket), prepared.file)
			if err != nil {
				return abandon(err)
			}
			active.closeClient = closeClient
		} else if m.childStarting != nil {
			m.childStarting(mark)
		}
		if err := m.startAgentRun(ctx, command, env, dir, active, mark); err != nil {
			if active.unheld {
				oldStopped = false
				return refuseUnheld(active, err)
			}
			if active.closeClient != nil {
				active.closeClient()
			}
			return abandon(err)
		}
		if prepared != nil {
			go keeper.run()
			go m.wait(active.cmd, active)
			return finishPrepared(active, false)
		}
		m.mu.Lock()
		m.child = active
		result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
		m.rememberLocked(command.ID, body, result)
		m.mu.Unlock()
		if keeper != nil {
			keeper.told = func(missed error) { m.conversationMissed(active, missed, time.Now()) }
		}
		go keeper.run()
		go m.wait(active.cmd, active)
		_ = m.state()
		return result
	}
	if command.Agent != nil && prepared == nil {
		return startAgent()
	}
	var process *roleProcess
	if command.Agent == nil {
		if prepared != nil {
			fd := shimwire.PreparedHarnessFD
			if m.namespaced {
				fd = shimwire.RoleInitHarnessFD
			}
			env = append(shimwire.WithoutEnv(env, shimwire.PreparedHarnessFDVariable), shimwire.PreparedHarnessFDVariable+"="+strconv.Itoa(fd))
		}
		process, err = m.command(command, env, false)
		if err != nil {
			return abandon(err)
		}
	}
	started := false
	defer func() {
		if !started && process != nil && process.status != nil {
			_ = process.status.Close()
			_ = process.write.Close()
		}
	}()
	if process != nil && prepared != nil {
		process.cmd.ExtraFiles = append(process.cmd.ExtraFiles, prepared.file)
	}
	var agent string
	if command.AgentExecutable != "" {
		agent, err = resolveAgentExecutable(command, env, m.cfg.harnessDefaults)
		if err != nil {
			return abandon(err)
		}
	}
	if m.childStarting != nil {
		m.childStarting(mark)
	}
	m.mu.Lock()
	current := m.child
	m.mu.Unlock()
	if command.AwaitCredential && (current == nil || mark.publish == nil || command.Replace == nil || current.generation != command.Replace.Generation) {
		return abandon(errors.New("the serving generation is not available for credential handoff"))
	}
	if current != nil && command.Replace != nil {
		if err := ctx.Err(); err != nil {
			return abandon(err)
		}
		if err := mark.harnessStartAllowed(); err != nil {
			return abandon(err)
		}
		recovery = m.holdServingHarness(current, command, resume)
		freshController := m.role == "controller" && command.AwaitCredential && resume.file == "" && resume.id == ""
		if !freshController && (command.Agent != nil || current.resume.program != "" || current.harness != nil || resume.file != "" || resume.id != "") && recovery == nil {
			return abandon(errors.New("the earlier generation's actual executable could not be established for recovery"))
		}
		if lateGitHub {
			if err := m.credentialEnded(command.Generation, *credential, mark); err != nil {
				return abandon(err)
			}
		}
		replacementCommitted = true
		if !command.AwaitCredential {
			mark.connectionEnded = nil
		}
		stopErr := m.endGeneration(current, time.Duration(command.Replace.GraceMs)*time.Millisecond)
		select {
		case <-current.done:
			oldStopped, stoppedGeneration = true, current.generation
		default:
		}
		if stopErr != nil {
			return abandon(stopErr)
		}
		if !oldStopped {
			return abandon(errors.New("the old client did not release its generation"))
		}
		if command.AwaitCredential {
			if err := m.state(); err != nil {
				return abandon(err)
			}
			if err := mark.publish(stoppedGeneration); err != nil {
				return abandon(err)
			}
			// A validated, fully received grant survives its transport. The
			// pending stop and the manager lifetime still fence the start.
			mark.connectionEnded = nil
		}
		if lateGitHub {
			if err := m.awaitGitHubCredential(ctx, env, command.Generation, *credential, mark); err != nil {
				return abandon(err)
			}
		}
	}
	if !scopeStarted {
		if err := m.beginScope(command.Generation); err != nil {
			return abandon(err)
		}
		scopeStarted = true
	}
	if prepared != nil && keeper != nil {
		if err := keeper.open(ctx, keeper.conn); err != nil {
			return abandon(err)
		}
	}
	if prepared != nil {
		target := generationDir(m.private, command.Generation)
		if err := os.Mkdir(target, 0o700); err != nil {
			return abandon(fmt.Errorf("place generation %d's prepared session files: %w", command.Generation, err))
		}
		if err := writeStartCredentials(target, command); err != nil {
			m.clearGenerationFiles(command.Generation, target)
			return abandon(err)
		}
		if proxy != nil {
			dsn, err := os.ReadFile(filepath.Join(dir, ompsessions.DSNFileName))
			if err == nil {
				err = writeCredential(filepath.Join(target, ompsessions.DSNFileName), string(dsn))
			}
			if err != nil {
				m.clearGenerationFiles(command.Generation, target)
				return abandon(fmt.Errorf("place generation %d's prepared session URL: %w", command.Generation, err))
			}
			if err := proxy.Relocate(filepath.Join(target, ompsessions.SocketName)); err != nil {
				m.clearGenerationFiles(command.Generation, target)
				return abandon(err)
			}
			if keeper != nil {
				endpoint := ompsessions.Endpoint{SocketDir: target, Database: m.cfg.SessionDatabase.Name, User: m.cfg.SessionDatabase.User}
				keeper.sessions.clientURL = endpoint.ClientURL()
			}
		}
		m.clearGenerationFiles(command.Generation, dir)
		dir = target
	}
	if keeper.fenced() {
		if err := keeper.startSocket(filepath.Join(dir, claudeSaveSocketName)); err != nil {
			return abandon(err)
		}
	}
	m.mu.Lock()
	var refusal error
	if ctx.Err() != nil {
		refusal = errors.New("the launcher's container is stopping; no generation starts")
	} else if command.Generation <= m.lastStop {
		refusal = fmt.Errorf("generation %d was stopped", command.Generation)
	} else if credential != nil {
		if prepared != nil && !m.hasCredential(env, *credential) {
			refusal = errors.New("the role's GitHub credential changed before the prepared start")
		} else if !replacementCommitted || lateGitHub {
			refusal = m.credentialEnded(command.Generation, *credential, mark)
		}
	}
	if refusal == nil && prepared != nil {
		refusal = mark.harnessStartAllowed()
	}
	if refusal != nil {
		m.mu.Unlock()
		return abandon(refusal)
	}
	if command.Agent != nil {
		m.mu.Unlock()
		return startAgent()
	}
	startedBefore := m.startMayHaveRun
	m.startMayHaveRun = max(m.startMayHaveRun, command.Generation)
	if err := process.start(); err != nil {
		m.startMayHaveRun = startedBefore
		m.mu.Unlock()
		return abandon(fmt.Errorf("start child: %w", err))
	}
	started = true
	active := &child{generation: command.Generation, pid: process.cmd.Process.Pid, agent: agent, process: process.cmd.Process, dir: dir, status: process.status, output: process.output, proxy: proxy, keeper: keeper,
		unproven: make(chan struct{}), done: make(chan struct{}), taskScope: command.TaskScope}
	if prepared != nil {
		active.starting = command.ID
	}
	active.harness = prepared
	active.resume = harnessResumeOf(command)
	if m.namespaced && m.cfg.MicroVM {
		if active.space, err = m.holdLocked(active.pid); err != nil {
			active.cmd, active.unheld = process.cmd, true
			oldStopped = false
			m.child = active
			m.mu.Unlock()
			return refuseUnheld(active, err)
		}
	}
	m.child = active
	m.mu.Unlock()
	go keeper.run()
	go m.wait(process.cmd, active)
	if preparedClaude || command.AwaitCredential || recovery != nil || prepared != nil && prepared.resume != (harnessResume{}) {
		return finishPrepared(active, command.AgentExecutable != "" || resume.claude != "")
	}
	result := shimwire.LauncherStartResult{ID: command.ID, OK: true, RunningGeneration: command.Generation}
	m.remember(command.ID, body, result)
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

func (m *manager) hasCredential(env []string, want shimwire.LauncherGitHubCredential) bool {
	dir := m.ghRoot(env)
	if len(want.FileDigests) == 0 {
		token, err := ghconfig.DirToken(filepath.Join(dir, filepath.Dir(filepath.FromSlash(want.HostsFile))))
		return err == nil && shimwire.GitHubTokenDigest(token) == want.TokenDigest
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return false
	}
	defer root.Close()
	for name, digest := range want.FileDigests {
		body, err := ghconfig.ReadRegularAt(root, filepath.FromSlash(name))
		if err != nil || shimwire.SequenceDigest(body) != digest {
			return false
		}
		if name == want.HostsFile {
			token, err := ghconfig.TokenFromHosts(body)
			if err != nil || shimwire.GitHubTokenDigest(token) != want.TokenDigest {
				return false
			}
		}
	}
	return true
}

func (m *manager) awaitGitHubCredential(ctx context.Context, env []string, generation uint64, want shimwire.LauncherGitHubCredential,
	mark startMark) error {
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
		matched := m.hasCredential(env, want)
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
	m.rememberLocked(id, body, result)
}

func (m *manager) rememberLocked(id string, body []byte, result shimwire.Frame) {
	if start, ok := result.(shimwire.LauncherStartResult); ok {
		if m.child != nil && m.child.starting == id {
			m.child.starting = ""
		}
		// A pre-stop refusal is replayable by its request ID below. It did
		// not replace the command that installed the serving child. Keep that
		// actual result across reconnects and the next replacement attempt.
		if start.PreservedGeneration == 0 {
			m.lastStart = &start
		}
	}
	m.requests[id] = request{body: body, result: result}
}

// command is the process of a start. preloads says that role-init starts Oh My Pi itself, with no shim that would
// give it the preload.
func (m *manager) command(start shimwire.LauncherStart, env []string, preloads bool) (*roleProcess, error) {
	if m.namespaced {
		stdout, stderr := m.log.writers(m.role)
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: m.cfg.cover(), Role: m.role, Generation: start.Generation, Argv: start.Argv,
			launch:  m.cfg.roleInitLaunch,
			MicroVM: m.cfg.MicroVM, Preloads: preloads,
		}, env, stdout, stderr)
		if err != nil {
			return nil, err
		}
		process.output = []io.Writer{stdout, stderr}
		return process, nil
	}
	argv := reapingShim(start.Argv)
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = m.cfg.Stdout, m.cfg.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &roleProcess{cmd: cmd}, nil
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
	seesScope := active.taskScope && (m.namespaced || m.cfg.ReapOrphans) && cmd.ProcessState != nil
	exit.ScopeEnded = seesScope && sweepErr == nil
	m.mu.Lock()
	end := active.stopBy
	m.mu.Unlock()
	if end.IsZero() {
		end = time.Now().Add(m.cfg.StopGrace)
	}
	active.keeper.finish(end.Add(-sessionDrain))
	m.mu.Lock()
	unsaved := active.unsaved != nil
	m.mu.Unlock()
	if unsaved {
		_ = m.state()
	}
	m.closeSessionProxy(active.generation, active.proxy)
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
	active.login.Close()
	m.endRoleCommands(active.generation)
	if active.closeClient != nil {
		active.closeClient()
	}
	active.harness.close()
	m.mu.Lock()
	if m.child == active {
		m.child = nil
		m.lastExit = &exit
	}
	m.clearGenerationFiles(active.generation, active.dir)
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
// command can stand outside the namespaces.
func (m *manager) endScope(generation uint64) error {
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
	if !m.seesTheEnd() || m.scope == 0 {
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

func (m *manager) writeFiles(command shimwire.LauncherStart, stage bool) (string, error) {
	if !stage {
		entries, err := os.ReadDir(m.private)
		if err != nil {
			return "", fmt.Errorf("read the private directory: %v", err)
		}
		for _, entry := range entries {
			if err := rolefile.RemoveTree(filepath.Join(m.private, entry.Name())); err != nil {
				return "", fmt.Errorf("clear %s from the private directory: %v", entry.Name(), err)
			}
		}
	}
	dir := generationDir(m.private, command.Generation)
	var err error
	if stage {
		root := ""
		if m.namespaced {
			root = filepath.Dir(m.private)
		}
		dir, err = os.MkdirTemp(root, ".g-")
	} else {
		err = os.Mkdir(dir, 0o700)
	}
	if err != nil {
		return "", fmt.Errorf("make credential directory for generation %d: %v", command.Generation, err)
	}
	if !stage {
		if err := writeStartCredentials(dir, command); err != nil {
			m.clearGenerationFiles(command.Generation, dir)
			return "", err
		}
	}
	return dir, nil
}

func writeStartCredentials(dir string, command shimwire.LauncherStart) error {
	for name, content := range command.Files {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			return fmt.Errorf("make the directory of %s for generation %d: %v", name, command.Generation, err)
		}
		if err := writeCredential(file, content); err != nil {
			return fmt.Errorf("write credential %s for generation %d: %v", name, command.Generation, err)
		}
	}
	return nil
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
		peer, err := newSessionPeer(m, command, env)
		if err != nil {
			return nil, "", fmt.Errorf("generation %d: %v", generation, err)
		}
		config.WriterAudience = database.WriterAudience
		config.WriterTokenFile = filepath.Join(m.cfg.RolesDir, SessionWriterDirName, SessionWriterTokenFile)
		config.Admit = peer.admit
	}
	local := ompsessions.Endpoint{SocketDir: dir, Database: database.Name, User: database.User}
	config.Staged = command.PreparedHarness != ""
	agent := ompsessions.Endpoint{SocketDir: generationDir(m.private, generation), Database: database.Name, User: database.User}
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

func (m *manager) closeSessionProxy(generation uint64, proxy *sessionproxy.Proxy) {
	if proxy != nil {
		if err := proxy.Close(); err != nil {
			m.logf("launcher: cannot close session proxy for generation %d: %v", generation, err)
		}
	}
}

func (m *manager) clearGenerationFiles(generation uint64, dir string) {
	if err := rolefile.RemoveTree(dir); err != nil {
		m.logf("launcher: cannot clear credentials for generation %d: %v", generation, err)
	}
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
