package launcher

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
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
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const WorkspaceRecreatedVariable = "LEGION_WORKSPACE_RECREATED"

type Config struct {
	Connect, Token, Sandbox, Role, PodUID, PrivateDir string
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
	Workspace                                         string
	GHDir                                             string
	WatchmanDir                                       string
	Pool                                              bool

	containerInit                           func() bool
	newMemoryGuard                          func(memoryguard.Config) *memoryguard.Guard
	newGuest                                func(memoryguard.GuestConfig) *memoryguard.Guest
	newCensus                               func(memoryguard.CensusConfig) *memoryguard.Census
	podTrimmer                              func(context.Context, *trimmer)
	roleHome, roleHomeMounts, roleFixedRoot string
	roleInitLaunch                          roleInitLauncher
	trimDeleteLaunch                        trimDeleteLauncher
	workspaceReadLaunch                     workspaceReadLauncher
	gitLock                                 gitLockConfig
	peerProc, ptraceScopeFile               string
	launcherExecutable                      func() (string, error)
	resumeLookup                            resumeLookup
	keeperSaved                             func()
	leakCheckTag                            string
	credentialPoll                          time.Duration
	redialClock                             redialClock
	watchmanLaunch                          func(WatchmanConfig) ([]string, []string, error)
	watchmanRestartDelay                    time.Duration
	testPG                                  testPGConfig
	prepareClient                           func(context.Context, shimwire.HarnessIdentity, []string, io.Writer) (*os.File, os.FileInfo, error)
	harnessDefaults                         string
}

func (c Config) cover() RoleCover {
	cover := RoleCover{RolesDir: c.RolesDir, Home: Home, HomeMounts: HomeMountsDir, FixedRoot: c.fixedRoot()}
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
	if err := cfg.validate(); err != nil {
		return err
	}
	address, err := tcpAddress(cfg.Connect)
	if err != nil {
		return err
	}
	pids := &pidGuard{}
	if err := prepareRoleFiles(cfg, AgentSecretsTokenDir+"/"+AgentSecretsTokenFile); err != nil {
		return err
	}
	// A warm pod's launcher holds no role's token until the daemon adopts the pod for an issue:
	// it serves the pool connection first, and builds its managers from the tokens the adoption
	// wrote, once the adoption's workspace provision has succeeded (servePool). The pool connection
	// stays served for the pod's life, so the daemon's later adoptions rewrite the secrets it
	// refreshes; it is stopped and waited for when Run returns.
	if cfg.Pool {
		poolCtx, stopPool := context.WithCancel(ctx)
		workspace, served, err := servePool(poolCtx, cfg, address, pids)
		defer func() {
			stopPool()
			if served != nil {
				<-served
			}
		}()
		if err != nil {
			return err
		}
		cfg.Workspace = workspace
	}
	managers, err := newManagers(cfg, pids)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	if os.Getpid() == 1 {
		exits := make(chan os.Signal, 1)
		signal.Notify(exits, syscall.SIGCHLD)
		defer signal.Stop(exits)
		go reapOrphans(ctx, exits, managers, pids)
	}
	if cfg.RolesDir == "" {
		memory := serveMemoryGuard(ctx, cfg, managers, pids)
		metadata, err := serveMetadataFor(ctx, cfg, managers, managers[0].logf)
		if err != nil {
			return err
		}
		err = managers[0].serveUntil(ctx, address)
		if metadata != nil {
			<-metadata
		}
		<-memory
		return err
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
	var running sync.WaitGroup
	for _, m := range managers {
		running.Add(1)
		go func() {
			defer running.Done()
			_ = m.serveUntil(ctx, address)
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
	check := newCheckInstall(tag, cfg.LeakCheckDir, buildDir, guard.starter())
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
		file := filepath.Join(cfg.RolesDir, role, RoleLauncherDir, LauncherTokenFile)
		token, err := os.ReadFile(file)
		if err != nil {
			return nil, fmt.Errorf("launcher: role %s launcher token: %v", role, err)
		}
		if strings.TrimSpace(string(token)) == "" {
			return nil, fmt.Errorf("launcher: role %s launcher token %s is empty", role, file)
		}
		_, own := log.writers(role)
		managers = append(managers, &manager{
			cfg: cfg, role: role, token: strings.TrimSpace(string(token)), namespaced: true,
			private: filepath.Join(cfg.RolesDir, role, RolePrivateDir), launcherID: randomID(),
			log: log, stderr: own, requests: map[string]request{}, check: check, guard: guard,
			acknowledged: make(chan struct{}),
			clock:        cfg.redialClock,
		})
	}
	return managers, nil
}

func (m *manager) serveUntil(ctx context.Context, address string) error {
	defer func() { m.prepared.close() }()
	defer func() { m.recovery.close() }()
	clk := m.clock
	if clk == nil {
		clk = clock.Real()
	}
	var failed redial.Log
	for {
		acknowledged, err := m.serve(ctx, address)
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

func (m *manager) serve(ctx context.Context, address string) (acknowledged bool, err error) {
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", address)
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
		Token: m.token, Sandbox: m.cfg.Sandbox, Role: m.role, PodUID: m.cfg.PodUID, LauncherID: m.launcherID, CredentialWait: true,
		ResumesBySession: true, ReadsWorkspace: true, ActsAfterGiveUp: true,
		PreparesHarnesses: true, DefaultOMP: defaultOMP,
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
	m.applyAck(writer, ack)
	defer func() {
		m.mu.Lock()
		if m.writer == writer {
			m.writer = nil
		}
		if m.reportWriter == writer {
			m.reportWriter, m.reportsCarried, m.reportsAgentKills = nil, false, false
		}
		m.mu.Unlock()
	}()
	if err := m.state(); err != nil {
		return true, err
	}
	carried := ack.MemoryGuard != nil
	if m.cfg.runsGuest() {
		carried = ack.KernelKills
	}
	m.openMemoryReports(writer, carried, ack.AgentKills)
	commands := newCommandQueue()
	go commands.read(reader, m.frameDecoded)
	defer func() {
		_ = conn.Close()
		<-commands.ended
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
		case shimwire.LauncherPrepareHarness:
			m.prepared.close()
			preparing, cancel := commands.beginPreparation(ctx, m, command.Generation)
			m.prepared, answer = m.prepareHarness(preparing, command, defaultOMP)
			cancel()
		case shimwire.LauncherDiscardHarness:
			if p := m.prepared; p != nil && p.request.ID == command.ID && p.request.Generation == command.Generation {
				p.close()
				m.prepared = nil
			}
			if p := m.recovery; p != nil && p.request.ID == command.ID && p.request.Generation == command.Generation {
				p.close()
				m.recovery = nil
			}
			answer = shimwire.LauncherPrepareHarnessResult{ID: command.ID, OK: true}
		case shimwire.LauncherStart:
			prepared := m.prepared
			if m.recovery != nil && command.PreparedHarness == m.recovery.request.ID {
				prepared = m.recovery
			}
			if command.AwaitCredential {
				next.mark.publish = func(stopped uint64) error {
					return commands.credential(ctx, writer, command.ID, stopped, next.mark)
				}
			}
			result := m.startPrepared(ctx, command, next.mark, prepared)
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
			answer = result
			commands.answered(command.Generation, next.mark)
		case shimwire.LauncherStop:
			answer = m.stop(command)
		case shimwire.LauncherRefreshGitHub:
			answer = m.refreshGitHub(command)
		case shimwire.LauncherLeakCheck:
			answer = m.check.receive(ctx, command, m.logf)
		case shimwire.WorkspaceWork:
			go m.readWorkspace(ctx, writer, command)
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
	credentialReady chan shimwire.LauncherCredentialReady
	ended           chan struct{}
}

func newCommandQueue() *commandQueue {
	return &commandQueue{ready: make(chan struct{}, 1), starts: map[uint64][]chan struct{}{}, ended: make(chan struct{})}
}

// A stale or replayed stop cannot act on a running child or its replacement.
// The reader uses the same test for a stop queued before preparation began.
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
			// With a live child, stop refuses every other generation.
			// The preparing generation also has its own queued-start fence.
			cancelStop = stop.Generation == m.child.generation || stop.Generation == generation
		}
		m.mu.Unlock()
		// A reused ID either returns the recorded response or refuses
		// different arguments. Neither case attempts a stop.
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

func (q *commandQueue) read(reader *shimwire.Reader, decoded func(shimwire.Frame)) {
	for {
		frame, err := readFrame(reader)
		if decoded != nil && err == nil {
			decoded(frame)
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
			if q.credentialReady != nil {
				select {
				case q.credentialReady <- command:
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

func (q *commandQueue) credential(ctx context.Context, writer *shimwire.Writer, id string, stopped uint64, mark startMark) error {
	ready := make(chan shimwire.LauncherCredentialReady, 1)
	q.mu.Lock()
	q.credentialReady = ready
	q.mu.Unlock()
	defer func() {
		q.mu.Lock()
		q.credentialReady = nil
		q.mu.Unlock()
	}()
	challenge := randomID()
	if err := writer.WriteFrame(shimwire.LauncherStartResult{ID: id, StoppedGeneration: stopped, Challenge: challenge}); err != nil {
		return err
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	select {
	case reply := <-ready:
		if reply.ID != id || reply.Challenge != challenge || !reply.Ready {
			return errors.New("the daemon did not publish the replacement credential")
		}
		return mark.harnessStartAllowed()
	case <-mark.connectionEnded:
		return errConnectionEnded
	case <-ctx.Done():
		return ctx.Err()
	case <-mark.stopped:
		return errors.New("the pending replacement was stopped")
	case <-timer.C:
		return errors.New("the replacement credential handoff timed out")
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
	switch {
	case c.Connect == "":
		return errors.New("launcher: no connect address")
	case c.Sandbox == "":
		return errors.New("launcher: no sandbox")
	case c.PodUID == "":
		return errors.New("launcher: no pod UID")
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
	case len(c.Roles) == 0:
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
		return "", fmt.Errorf("launcher: connect %q is not tcp://host:port", addr)
	}
	if _, _, err := net.SplitHostPort(address); err != nil {
		return "", fmt.Errorf("launcher: connect %q is not tcp://host:port: %w", addr, err)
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
	generation uint64
	pid        int
	agent      string
	harness    *preparedHarness
	resume     harnessResume
	process    *os.Process
	dir        string
	status     *os.File
	output     []io.Writer
	proxy      *sessionproxy.Proxy
	keeper     *claudeKeeper
	stopBy     time.Time
	user       *os.File
	userMu     sync.Mutex
	done       chan struct{}
}

func (c *child) sweep() error {
	c.userMu.Lock()
	defer c.userMu.Unlock()
	if c.user == nil {
		return nil
	}
	return sweepUserNamespace(c.user)
}

func (c *child) release() {
	c.userMu.Lock()
	defer c.userMu.Unlock()
	if c.user != nil {
		_ = c.user.Close()
		c.user = nil
	}
}

type manager struct {
	cfg                Config
	role               string
	token              string
	private            string
	namespaced         bool
	launcherID         string
	stderr             io.Writer
	log                *roleLog
	writer             *shimwire.Writer
	stateSend          sync.Mutex
	mu                 sync.Mutex
	child              *child
	lastExit           *shimwire.LauncherExit
	lastStart          *shimwire.LauncherStartResult
	lastStop           uint64
	requests           map[string]request
	prepared           *preparedHarness
	recovery           *preparedHarness
	credentialRead     func(matched bool)
	childStarting      func(mark startMark)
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
}

func (m *manager) applyAck(writer *shimwire.Writer, ack shimwire.LauncherHelloAck) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.writer = writer
	m.volumeTrimSettings = ack.VolumeTrim
	m.volumeTrimRuns = ack.VolumeTrim != nil && len(refusedTrimSettings(*ack.VolumeTrim)) == 0
	if !m.applied {
		m.applied = true
		close(m.acknowledged)
	}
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

func (m *manager) state() error {
	// Order snapshots as well as writes. Otherwise an older waiter's empty
	// snapshot can follow a newer running one. Never hold mu across I/O.
	m.stateSend.Lock()
	defer m.stateSend.Unlock()
	m.mu.Lock()
	state := shimwire.LauncherState{LastExit: m.lastExit, LastStart: m.lastStart}
	if m.child != nil {
		state.Child = &shimwire.LauncherChild{Generation: m.child.generation, PID: m.child.pid}
	}
	writer := m.writer
	m.mu.Unlock()
	if writer == nil {
		return nil
	}
	if err := writer.WriteFrame(state); err != nil {
		return fmt.Errorf("launcher state: %w", err)
	}
	return nil
}

func (m *manager) start(ctx context.Context, command shimwire.LauncherStart, mark startMark) shimwire.LauncherStartResult {
	return m.startPrepared(ctx, command, mark, nil)
}

func (m *manager) startPrepared(ctx context.Context, command shimwire.LauncherStart, mark startMark, prepared *preparedHarness) shimwire.LauncherStartResult {
	if err := command.Validate(); err != nil {
		return shimwire.LauncherStartResult{ID: command.ID, Error: err.Error()}
	}
	body, _ := json.Marshal(command)
	replacementCommitted := false
	resume := harnessResumeOf(command)
	var recovery *preparedHarness
	var stoppedGeneration uint64
	oldStopped := false
	defer func() { recovery.close() }()
	refuse := func(cause error) shimwire.LauncherStartResult {
		result := shimwire.LauncherStartResult{ID: command.ID, Error: cause.Error()}
		if !replacementCommitted && command.PreparedHarness != "" && command.Replace != nil {
			m.mu.Lock()
			if current := m.child; current != nil && current.generation == command.Replace.Generation {
				result.PreservedGeneration = current.generation
			}
			m.mu.Unlock()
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
			m.remember(command.ID, body, result)
		}
		return result
	}
	m.mu.Lock()
	if prior, ok := m.requests[command.ID]; ok {
		result, matches := prior.result.(shimwire.LauncherStartResult)
		m.mu.Unlock()
		if !matches || string(prior.body) != string(body) {
			return shimwire.LauncherStartResult{ID: command.ID, Error: "launcher_start reused an id with a different payload"}
		}
		return result
	}
	m.mu.Unlock()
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
		selected, err := selectedHarness(startHarnessTool(command.Env), command.Env)
		if err != nil {
			return refuse(err)
		}
		if selected.Tool != "" {
			return refuse(errors.New("an operator-selected harness requires preparation before start"))
		}
	}
	env, err := workspace.RoleGitEnvironment(withoutHarnessSelection(os.Environ()), command.Env)
	if err != nil {
		return refuse(err)
	}
	m.mu.Lock()
	if m.lastExit != nil && command.Generation <= m.lastExit.Generation {
		m.mu.Unlock()
		return refuse(fmt.Errorf("generation %d already exited", command.Generation))
	}
	if command.Generation <= m.lastStop {
		m.mu.Unlock()
		return refuse(fmt.Errorf("generation %d was stopped", command.Generation))
	}
	if current := m.child; current != nil && (command.Replace == nil || current.generation != command.Replace.Generation) {
		m.mu.Unlock()
		return shimwire.LauncherStartResult{ID: command.ID, Error: fmt.Sprintf("generation %d is still running", current.generation)}
	}
	m.mu.Unlock()
	dir, err := m.writeFiles(command, prepared != nil)
	if err != nil {
		return refuse(err)
	}
	proxy, clientURL, err := m.startSession(ctx, command, env, dir)
	var keeper *claudeKeeper
	abandon := func(cause error) shimwire.LauncherStartResult {
		keeper.close()
		m.closeSessionProxy(command.Generation, proxy)
		m.clearGenerationFiles(command.Generation, dir)
		return refuse(cause)
	}
	if err != nil {
		return abandon(err)
	}
	if command.ResumeSession != "" {
		var file string
		if prepared != nil && prepared.resume.file != "" {
			// The failed writer already resolved this ID. A newer row with
			// the same ID must not redirect the held executable on recovery.
			file = prepared.resume.file
		} else {
			file, err = sessionByID(ctx, env, command.ResumeSession, clientURL, m.cfg.resumeLookup)
			if err != nil {
				return abandon(err)
			}
		}
		command.Argv = resumeArgv(command.Argv, command.ResumeSession, file)
		command.ResumeFile = file
		resume.file = file
	}
	if keeper, err = newClaudeKeeper(env, command.ResumeFile, clientURL, m.stderr); err != nil {
		return abandon(err)
	}
	keeper.takeSeams(m.cfg)
	recreated := false
	var sessions *ompsessions.Conn
	if command.ResumeFile != "" {
		if recreated, sessions, err = resumable(ctx, env, command.ResumeFile, clientURL, m.cfg.resumeLookup, m.stderr); err != nil {
			return abandon(err)
		}
	}
	if err := keeper.openForStart(ctx, sessions, prepared == nil); err != nil {
		return abandon(err)
	}
	preparedClaude := prepared != nil && resume.claude != ""
	if preparedClaude && command.ResumeFile != "" {
		if keeper == nil {
			return abandon(errors.New("the prepared Claude Code resume has no transcript keeper"))
		}
		keeper.confirming.Store(true)
		keeper.rejected = prepared.rejected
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
	if prepared != nil {
		fd := shimwire.PreparedHarnessFD
		if m.namespaced {
			fd = shimwire.RoleInitHarnessFD
		}
		env = append(shimwire.WithoutEnv(env, shimwire.PreparedHarnessFDVariable), shimwire.PreparedHarnessFDVariable+"="+strconv.Itoa(fd))
	}
	process, err := m.command(command, env)
	if err != nil {
		return abandon(err)
	}
	started := false
	defer func() {
		if !started && process.status != nil {
			_ = process.status.Close()
			_ = process.write.Close()
		}
	}()
	if prepared != nil {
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
		if !freshController && (current.harness != nil || resume.file != "" || resume.id != "") && recovery == nil {
			return abandon(errors.New("the earlier generation's actual executable could not be established for recovery"))
		}
		replacementCommitted = true
		// A daemon reconnect can replay the result once the old process stops.
		mark.connectionEnded = nil
		stopErr := m.endGeneration(current, time.Duration(command.Replace.GraceMs)*time.Millisecond)
		select {
		case <-current.done:
			oldStopped, stoppedGeneration = true, current.generation
		default:
		}
		if stopErr != nil {
			return abandon(stopErr)
		}
		if command.AwaitCredential {
			if !oldStopped {
				return abandon(errors.New("the old client did not release its generation"))
			}
			if err := mark.publish(stoppedGeneration); err != nil {
				return abandon(err)
			}
		}
	}
	if prepared != nil && keeper != nil {
		if err := keeper.restoreForStart(ctx); err != nil {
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
	m.mu.Lock()
	var refusal error
	if ctx.Err() != nil {
		refusal = errors.New("the launcher's container is stopping; no generation starts")
	} else if command.Generation <= m.lastStop {
		refusal = fmt.Errorf("generation %d was stopped", command.Generation)
	} else if credential := command.GitHubCredential; credential != nil {
		if !replacementCommitted {
			refusal = m.credentialEnded(command.Generation, *credential, mark)
		}
		if refusal == nil && prepared != nil && !m.hasCredential(env, *credential) {
			refusal = errors.New("the role's GitHub credential changed before the prepared start")
		}
	}
	if refusal == nil && prepared != nil {
		refusal = mark.harnessStartAllowed()
	}
	if refusal != nil {
		m.mu.Unlock()
		return abandon(refusal)
	}
	if err := process.start(); err != nil {
		m.mu.Unlock()
		return abandon(fmt.Errorf("start child: %w", err))
	}
	started = true
	active := &child{generation: command.Generation, pid: process.cmd.Process.Pid, agent: agent, process: process.cmd.Process, dir: dir, status: process.status, output: process.output, proxy: proxy, keeper: keeper, done: make(chan struct{})}
	active.harness = prepared
	active.resume = harnessResumeOf(command)
	if m.namespaced && m.cfg.MicroVM {
		user, err := holdRoleNamespace(active.pid)
		if err != nil {
			refusal := fmt.Errorf("hold role-init's user namespace, which the launcher ends the role's processes by: %w", err)
			if ended := endUnheldRoleInit(active.pid); ended != nil {
				refusal = fmt.Errorf("%w; end role-init and the processes it started: %w", refusal, ended)
			}
			_ = process.cmd.Wait()
			_ = process.status.Close()
			flushRoleOutput(process.output)
			m.mu.Unlock()
			return abandon(refusal)
		}
		active.user = user
	}
	m.child = active
	m.mu.Unlock()
	go keeper.run()
	go m.wait(process.cmd, active)
	if preparedClaude || command.AwaitCredential || recovery != nil || prepared != nil && prepared.resume != (harnessResume{}) {
		if err := m.awaitHarness(ctx, active, mark, command.AgentExecutable != "" || resume.claude != ""); err != nil {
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
	dir := filepath.Join(m.ghRoot(env), filepath.Dir(filepath.FromSlash(want.HostsFile)))
	token, err := ghconfig.DirToken(dir)
	return err == nil && shimwire.GitHubTokenDigest(token) == want.TokenDigest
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
	if start, ok := result.(shimwire.LauncherStartResult); ok {
		m.lastStart = &start
	}
	m.requests[id] = request{body: body, result: result}
}

func (m *manager) command(start shimwire.LauncherStart, env []string) (*roleProcess, error) {
	if m.namespaced {
		stdout, stderr := m.log.writers(m.role)
		process, err := newRoleProcess(RoleInitConfig{
			RoleCover: m.cfg.cover(), Role: m.role, Generation: start.Generation, Argv: start.Argv,
			launch:  m.cfg.roleInitLaunch,
			MicroVM: m.cfg.MicroVM,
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

func reapingShim(argv []string) []string {
	if len(argv) < 2 || argv[1] != shimArgument {
		return argv
	}
	return slices.Concat(argv[:2], []string{reapOrphansFlag}, argv[2:])
}

func (m *manager) wait(cmd *exec.Cmd, active *child) {
	var reported *syscall.WaitStatus
	if active.status != nil {
		raw, _ := io.ReadAll(active.status)
		_ = active.status.Close()
		reported = parseStatus(raw)
	}
	if err := cmd.Wait(); err != nil && cmd.ProcessState == nil {
		m.logf("launcher: wait for generation %d: %v", active.generation, err)
	}
	flushRoleOutput(active.output)
	if !m.namespaced {
		m.cleanExitedGeneration()
	}
	if err := active.sweep(); err != nil {
		m.logf("launcher: generation %d of role %s: end what is left of the role: %v", active.generation, m.role, err)
	}
	active.release()
	exit := exitOf(cmd.ProcessState, active.generation)
	switch {
	case reported != nil:
		exit = exitOfStatus(*reported, active.generation)
	case m.namespaced && cmd.ProcessState != nil && cmd.ProcessState.Exited() && cmd.ProcessState.ExitCode() == RoleInitSetupFailedExit:
		exit = shimwire.LauncherExit{Generation: active.generation, Code: shimwire.LauncherExitSetupFailed}
		m.logf("launcher: generation %d of role %s: role-init failed before it started the shim; its own lines above say why",
			active.generation, m.role)
	}
	m.mu.Lock()
	end := active.stopBy
	m.mu.Unlock()
	if end.IsZero() {
		end = time.Now().Add(m.cfg.StopGrace)
	}
	active.keeper.finish(end.Add(-sessionDrain))
	m.closeSessionProxy(active.generation, active.proxy)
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
	if active == nil {
		defer m.mu.Unlock()
		return m.stopObeyedLocked(command, body)
	}
	m.mu.Unlock()
	if active.generation != command.Generation {
		result := shimwire.LauncherStopResult{ID: command.ID, Error: fmt.Sprintf("generation %d is running, not %d", active.generation, command.Generation)}
		m.remember(command.ID, body, result)
		return result
	}
	if err := m.endGeneration(active, time.Duration(command.GraceMs)*time.Millisecond); err != nil {
		result := shimwire.LauncherStopResult{ID: command.ID, Error: err.Error()}
		m.remember(command.ID, body, result)
		return result
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stopObeyedLocked(command, body)
}

func (m *manager) stopObeyedLocked(command shimwire.LauncherStop, body []byte) shimwire.LauncherStopResult {
	result := shimwire.LauncherStopResult{ID: command.ID, OK: true}
	m.lastStop = max(m.lastStop, command.Generation)
	m.requests[command.ID] = request{body: body, result: result}
	return result
}

func (m *manager) stopActive() {
	m.mu.Lock()
	active := m.child
	m.mu.Unlock()
	if active == nil {
		return
	}
	if err := m.endGeneration(active, m.cfg.StopGrace); err != nil {
		if !m.namespaced {
			panic(err)
		}
		m.logf("launcher: stop role %s: %v", m.role, err)
	}
}

func generationDir(private string, generation uint64) string {
	return filepath.Join(private, shimwire.GenerationDir(generation))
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
		if err := writeCredential(filepath.Join(dir, name), content); err != nil {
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
			w.partial = w.partial[:copy(w.partial, rest)]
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
	dir := shimwire.EnvValue(env, "LEGION_WORKSPACE")
	if dir == "" {
		return false, conn, nil
	}
	created, ok, err := workspace.Created(dir)
	if err != nil {
		if log != nil {
			fmt.Fprintf(log, "legion launcher: resume session %s: %v; the workspace is taken as not recreated\n", file, err)
		}
		return false, conn, nil
	}
	return ok && written.Before(created), conn, nil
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

func sessionByID(ctx context.Context, env []string, id, clientURL string, lookup resumeLookup) (string, error) {
	sessions, err := newSessionDial(env, clientURL, lookup)
	if err != nil {
		return "", fmt.Errorf("resume session %s: %w: %v", id, shimwire.SessionStoreUnreachable, err)
	}
	var file string
	var found bool
	conn, err := sessions.dial(ctx, func(ctx context.Context, conn *ompsessions.Conn) (err error) {
		file, found, err = ompsessions.FindByID(ctx, conn, id)
		return err
	})
	if err != nil {
		return "", fmt.Errorf("resume session %s: %w: %v", id, shimwire.SessionStoreUnreachable, err)
	}
	closeSessions(conn)
	if !found {
		return "", fmt.Errorf("resume session %s: %w", id, shimwire.SessionGone)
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
