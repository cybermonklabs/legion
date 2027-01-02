package tmux

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/agentrun/agentruntest"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var (
	standinOnce   sync.Once
	standinDir    string
	standinLegion string
	standinOMP    string
	standinErr    error
)

const (
	standinLegionRunfile = "LEGION_TEST_STANDIN_LEGION"
	standinOMPRunfile    = "LEGION_TEST_STANDIN_OMP"
)

func TestMain(m *testing.M) {
	if startedAsTheAgentProgram() {
		agentruntest.Main()
	}
	os.Exit(runRemovingTheStandins(m))
}

func runRemovingTheStandins(m *testing.M) int {
	defer func() {
		for _, dir := range []string{standinDir, stubTmuxDir} {
			if dir != "" {
				os.RemoveAll(dir)
			}
		}
	}()
	return testwait.Run(m)
}

func requireTmux(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux is not on PATH: the real-tmux runtime tests need a tmux binary")
	}
	path, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func standins(t *testing.T) (legion, omp string) {
	t.Helper()
	standinOnce.Do(func() {
		if root := os.Getenv("TEST_SRCDIR"); root != "" {
			if standinLegion, standinErr = bazelStandin(root, standinLegionRunfile); standinErr != nil {
				return
			}
			standinOMP, standinErr = bazelStandin(root, standinOMPRunfile)
			return
		}
		if standinDir, standinErr = os.MkdirTemp("", "lgt-bin"); standinErr != nil {
			return
		}
		for name, source := range map[string]string{"legion": "github.com/sjawhar/legion/daemon/cmd/legion", "omp": "testdata/omp-standin.go"} {
			args := []string{"build", "-o", filepath.Join(standinDir, name)}
			if name == "legion" {
				args = append(args, "-ldflags", leakguardtest.NoNetworkLinked)
			}
			build := exec.Command("go", append(args, source)...)
			if build.Dir, standinErr = testcheckout.Find(); standinErr != nil {
				return
			}
			if _, err := testgo.Output(build); err != nil {
				standinErr = fmt.Errorf("build %s: %v", source, err)
				return
			}
		}
		standinLegion, standinOMP = filepath.Join(standinDir, "legion"), filepath.Join(standinDir, "omp")
	})
	if standinErr != nil {
		t.Fatal(standinErr)
	}
	return standinLegion, standinOMP
}

func bazelStandin(root, variable string) (string, error) {
	relative := os.Getenv(variable)
	if relative == "" {
		return "", fmt.Errorf("this Bazel run (TEST_SRCDIR %s) names no stand-in in %s: BUILD.bazel's go_test env declares it as a runfile", root, variable)
	}
	binary, err := testbuild.Runfile(root, relative)
	if err != nil {
		return "", fmt.Errorf("the stand-in runfile %s names: %w", variable, err)
	}
	return binary, nil
}

func randomHex(t *testing.T, n int) string {
	t.Helper()
	raw := make([]byte, n)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(raw)
}

func armOrphanWatchdog(t *testing.T, tmuxPath, session string, env []string) *exec.Cmd {
	t.Helper()
	script := fmt.Sprintf(
		"while kill -0 %d 2>/dev/null; do sleep 3; done\n"+
			"%s -L %s kill-server 2>/dev/null",
		os.Getpid(), shellprefix.Literal(tmuxPath), session,
	)
	cmd := exec.Command("setsid", "sh", "-c", script)
	cmd.Env = env
	if err := cmd.Start(); err != nil {
		t.Fatalf("arming the orphan watchdog: %v", err)
	}
	go func() { _ = cmd.Wait() }()
	return cmd
}

type bootClaim struct {
	token      claim.Token
	tree       string
	issue      string
	role       claim.Role
	generation uint64
}

type fakeDaemon struct {
	server    *httptest.Server
	mu        sync.Mutex
	claims    map[string]bootClaim
	registers []registered
	readies   []claim.ReadyRequest
}

type registered struct {
	claim.RegisterRequest
	secret string
}

func newFakeDaemon() *fakeDaemon {
	d := &fakeDaemon{claims: map[string]bootClaim{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /legion/v1/claims/register", func(w http.ResponseWriter, req *http.Request) {
		var body claim.RegisterRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		c, ok := d.resolve(body.BootToken)
		if !ok {
			w.WriteHeader(claim.InvalidBootToken.Status)
			_ = json.NewEncoder(w).Encode(claim.InvalidBootToken)
			return
		}
		d.mu.Lock()
		secret := fmt.Sprintf("capability-%d", len(d.registers)+1)
		d.registers = append(d.registers, registered{RegisterRequest: body, secret: secret})
		d.mu.Unlock()
		_ = json.NewEncoder(w).Encode(claim.RegisterResponse{
			ClaimToken: c.token, Tree: c.tree, Issue: c.issue, Role: c.role, Generation: c.generation, Secret: secret,
		})
	})
	mux.HandleFunc("POST /legion/v1/claims/ready", func(w http.ResponseWriter, req *http.Request) {
		var body claim.ReadyRequest
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		d.mu.Lock()
		d.readies = append(d.readies, body)
		d.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	d.server = httptest.NewServer(mux)
	return d
}

func (d *fakeDaemon) resolve(bootToken string) (bootClaim, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	c, ok := d.claims[bootToken]
	return c, ok
}

func (d *fakeDaemon) awaitReady(t *testing.T, bootToken string) claim.RegisterRequest {
	t.Helper()
	return testwait.Until(t, "the agent to register and declare ready", func() (claim.RegisterRequest, bool) {
		return d.readyRegistration(bootToken)
	})
}

func (d *fakeDaemon) readyRegistration(bootToken string) (claim.RegisterRequest, bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, r := range d.registers {
		if r.BootToken != bootToken {
			continue
		}
		for _, ready := range d.readies {
			if ready.Secret == r.secret && ready.SessionID == r.SessionID {
				return r.RegisterRequest, true
			}
		}
	}
	return claim.RegisterRequest{}, false
}

type streamStub struct {
	listener      net.Listener
	daemon        *fakeDaemon
	mu            sync.Mutex
	conns         map[claim.Token]*stubConn
	registrations uint64
}

var _ runtime.Conns = (*streamStub)(nil)

func newStreamStub(t *testing.T, path string, daemon *fakeDaemon) *streamStub {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	s := &streamStub{listener: listener, daemon: daemon, conns: map[claim.Token]*stubConn{}}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go s.admit(conn)
		}
	}()
	return s
}

func (s *streamStub) admit(conn net.Conn) {
	reader := shimwire.NewReader(conn)
	line, err := reader.ReadLine()
	if err != nil {
		conn.Close()
		return
	}
	frame, err := shimwire.Decode(line)
	hello, ok := frame.(shimwire.Hello2)
	if err != nil || !ok {
		conn.Close()
		return
	}
	c, ok := s.daemon.resolve(hello.BootToken)
	if !ok {
		conn.Close()
		return
	}
	stub := &stubConn{
		writer:  shimwire.NewWriter(conn),
		pending: map[string]chan shimwire.Response{},
		events:  make(chan string, 64),
		done:    make(chan struct{}),
	}
	if err := stub.writer.WriteFrame(shimwire.HelloAck{}); err != nil {
		conn.Close()
		return
	}
	s.mu.Lock()
	s.registrations++
	stub.seq = s.registrations
	s.conns[c.token] = stub
	s.mu.Unlock()
	stub.read(reader)
	conn.Close()
	s.mu.Lock()
	if s.conns[c.token] == stub {
		delete(s.conns, c.token)
	}
	s.mu.Unlock()
}

func (s *streamStub) Conn(token claim.Token) (runtime.Conn, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conn, ok := s.conns[token]
	return conn, ok
}

func (s *streamStub) await(t *testing.T, token claim.Token) *stubConn {
	t.Helper()
	var conn *stubConn
	testwait.Eventually(t, "the shim of "+string(token)+" to connect", func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		c, ok := s.conns[token]
		if ok {
			select {
			case <-c.done:
				return false
			default:
				conn = c
				return true
			}
		}
		return false
	})
	return conn
}

type stubConn struct {
	seq           uint64
	writer        *shimwire.Writer
	mu            sync.Mutex
	pending       map[string]chan shimwire.Response
	next          int
	events        chan string
	done          chan struct{}
	shutdowns     atomic.Int32
	holdShutdowns atomic.Bool
}

func (c *stubConn) read(reader *shimwire.Reader) {
	defer close(c.done)
	for {
		line, err := reader.ReadLine()
		if err != nil {
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return
		}
		switch f := frame.(type) {
		case shimwire.Response:
			c.mu.Lock()
			ch := c.pending[f.ID]
			delete(c.pending, f.ID)
			c.mu.Unlock()
			if ch != nil {
				ch <- f
			}
		default:
			select {
			case c.events <- frame.FrameType():
			default:
			}
		}
	}
}

func (c *stubConn) request(ctx context.Context, build func(id string) shimwire.Frame) (shimwire.Response, error) {
	c.mu.Lock()
	c.next++
	id := "req-" + strconv.Itoa(c.next)
	ch := make(chan shimwire.Response, 1)
	c.pending[id] = ch
	c.mu.Unlock()
	if err := c.writer.WriteFrame(build(id)); err != nil {
		return shimwire.Response{}, err
	}
	select {
	case resp := <-ch:
		if !resp.Success {
			return resp, errors.New(resp.Error)
		}
		return resp, nil
	case <-c.done:
		return shimwire.Response{}, errors.New("connection closed")
	case <-ctx.Done():
		return shimwire.Response{}, ctx.Err()
	}
}

func (c *stubConn) Prompt(ctx context.Context, send runtime.Send, message string) error {
	_, err := c.request(ctx, func(id string) shimwire.Frame {
		return shimwire.Prompt{ID: id, DeliveryID: send.Delivery, Message: message}
	})
	return err
}

func (c *stubConn) GetState(ctx context.Context) (runtime.ConnState, error) {
	resp, err := c.request(ctx, func(id string) shimwire.Frame { return shimwire.GetState{ID: id} })
	if err != nil {
		return runtime.ConnState{}, err
	}
	var data shimwire.StateData
	if err := json.Unmarshal(resp.Data, &data); err != nil || data.IsStreaming == nil {
		return runtime.ConnState{}, fmt.Errorf("get_state answered %s", resp.Data)
	}
	return runtime.ConnState{IsStreaming: *data.IsStreaming}, nil
}

func (c *stubConn) Shutdown(context.Context) error {
	c.shutdowns.Add(1)
	if c.holdShutdowns.Load() {
		return nil
	}
	return c.writer.WriteFrame(shimwire.Shutdown{})
}

func (c *stubConn) Sequence() uint64 { return c.seq }

func (c *stubConn) Compact(context.Context, string, time.Duration) error {
	return errors.New("the stream stub does not compact sessions")
}

func (c *stubConn) ReadUnpushed(context.Context, runtime.UnpushedRead, time.Duration) (runtime.UnpushedWork, error) {
	return runtime.UnpushedWork{}, errors.New("the stream stub reads no workspace")
}

func (c *stubConn) WorkspaceWork(context.Context, string, time.Duration, []string) (runtime.WorkspaceWork, error) {
	return runtime.WorkspaceWork{}, errors.New("the stream stub reads no workspace")
}

func (c *stubConn) AgentSecretsEnrollment(context.Context, string) error {
	return errors.New("the stream stub does not enroll agent secrets")
}

func (c *stubConn) AgentSecretsToken(context.Context) (string, error) {
	return "", errors.New("the stream stub reads no projected token")
}

func (c *stubConn) ModelTotals(context.Context) (runtime.LaunchTotals, error) {
	return runtime.LaunchTotals{}, errors.New("the stream stub reads no model totals")
}

func (c *stubConn) awaitEvent(t *testing.T, want string) {
	t.Helper()
	for {
		if got := testwait.Receive(t, "an "+want+" frame", c.events); got == want {
			return
		}
	}
}

type rig struct {
	t            *testing.T
	clock        *clocktest.Fake
	dir          string
	stateDir     string
	rolePrompt   string
	instructions string
	legion, omp  string
	project      string
	tmuxPath     string
	environ      []string
	daemon       *fakeDaemon
	stream       *streamStub
	rt           *Runtime
	argvMu       sync.Mutex
	argvs        [][]string
}

const rigShell = "/bin/sh"

func newRig(t *testing.T, adjust ...func(*Options)) *rig {
	t.Helper()
	r := &rig{t: t, clock: clocktest.New(time.Now()), tmuxPath: requireTmux(t)}
	r.legion, r.omp = standins(t)
	r.project = "t" + randomHex(t, 4)
	dir := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), "legion-"+r.project))
	r.dir = dir
	r.stateDir = filepath.Join(dir, "state")
	for _, d := range []string{r.stateDir, filepath.Join(dir, "roles")} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	r.rolePrompt = filepath.Join(dir, "roles", "tester.md")
	if err := os.WriteFile(r.rolePrompt, []byte("You are the stand-in tester.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.instructions = filepath.Join(r.stateDir, "deployment-instructions.md")
	if err := os.WriteFile(r.instructions, []byte("# Deployment instructions (demo)\n\nRun the checks.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(dir, "home")
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "TMUX_TMPDIR=") && !strings.HasPrefix(entry, "HOME=") && !strings.HasPrefix(entry, "SHELL=") {
			r.environ = append(r.environ, entry)
		}
	}
	r.environ = append(r.environ, "TMUX_TMPDIR="+dir, "HOME="+home, "SHELL="+rigShell, "LEGION_STANDIN_PLUGIN_CONTRACT="+strconv.Itoa(api.DaemonAPIVersion()))
	watchdog := armOrphanWatchdog(t, r.tmuxPath, "legion-"+r.project, r.environ)
	r.daemon = newFakeDaemon()
	r.stream = newStreamStub(t, filepath.Join(dir, "stream.sock"), r.daemon)
	r.rt = r.newRuntime(adjust...)
	t.Cleanup(func() {
		_, _ = r.tmux("kill-server")
		_ = watchdog.Process.Kill()
		r.stream.listener.Close()
		r.daemon.server.Close()
	})
	return r
}

func (r *rig) newRuntime(adjust ...func(*Options)) *Runtime {
	r.t.Helper()
	opts := Options{
		TmuxPath:             r.tmuxPath,
		Project:              r.project,
		StateDir:             r.stateDir,
		StreamAddress:        "unix://" + filepath.Join(r.dir, "stream.sock"),
		DaemonURL:            r.daemon.server.URL,
		EnvoyURL:             "http://127.0.0.1:9020",
		NatsURLs:             []string{"nats://127.0.0.1:4222"},
		Launchers:            ompOnly(shellprefix.Word(r.omp)),
		StopGrace:            5 * time.Second,
		ProbeInterval:        30 * time.Second,
		Clock:                r.clock,
		Conns:                r.stream,
		Environ:              r.environ,
		Executable:           func() (string, error) { return r.legion, nil },
		GitHubBundles:        appauth.BundlesOf(staticCredential),
		ControllerCredential: staticControllerCredential,
		GH:                   fakeGH,
		ClaimRepository:      acmeWidgets,
		ClaimRole:            claimNamedRole,
		PaneEnv:              map[string]string{"PATH": rigPaneEnvPath(r.stateDir, rigPathMarker)},
	}
	for _, f := range adjust {
		f(&opts)
	}
	rt, err := New(opts)
	if err != nil {
		r.t.Fatal(err)
	}
	run := rt.run
	rt.run = func(ctx context.Context, argv []string) (result, error) {
		r.argvMu.Lock()
		r.argvs = append(r.argvs, argv)
		r.argvMu.Unlock()
		return run(ctx, argv)
	}
	return rt
}

func (r *rig) recorded() [][]string {
	r.argvMu.Lock()
	defer r.argvMu.Unlock()
	return slices.Clone(r.argvs)
}

const rigPathMarker = "/legion-test-path-marker"

func rigPaneEnvPath(stateDir string, dirs ...string) string {
	return strings.Join(slices.Concat([]string{workerbin.LauncherDir(stateDir)}, dirs, []string{os.Getenv("PATH")}), ":")
}

func (r *rig) tmux(args ...string) (string, error) {
	cmd := exec.Command(r.tmuxPath, append([]string{"-u", "-L", "legion-" + r.project}, args...)...)
	cmd.Env = r.environ
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (r *rig) mustTmux(args ...string) string {
	r.t.Helper()
	out, err := r.tmux(args...)
	if err != nil {
		r.t.Fatalf("tmux %q: %v: %s", args, err, out)
	}
	return out
}

func (r *rig) spec(tree, issue string, role claim.Role) runtime.SpawnSpec {
	r.t.Helper()
	derived, err := claim.NewToken(r.project, issue, role)
	if err != nil {
		r.t.Fatalf("claim token for %s/%s: %v", issue, role, err)
	}
	token := string(derived)
	bootToken := "boot-" + randomHex(r.t, 8)
	r.daemon.mu.Lock()
	r.daemon.claims[bootToken] = bootClaim{token: claim.Token(token), tree: tree, issue: issue, role: role, generation: 1}
	r.daemon.mu.Unlock()
	return runtime.SpawnSpec{
		Claim:      claim.Token(token),
		Project:    r.project,
		Tree:       tree,
		Issue:      issue,
		Role:       role,
		Generation: 1,
		BootToken:  bootToken,
		Env:        map[string]string{},
		Secrets:    map[string]string{"ENVOY_TOKEN": "envoy-" + randomHex(r.t, 8), "NATS_NKEY_SEED": "SU" + randomHex(r.t, 8)},
		Prompt: runtime.PromptParts{
			RolePromptPaths:            []string{r.rolePrompt},
			Addressing:                 `Your topic is "notifications.role.` + token + `"; $HOME stays literal.`,
			DeploymentInstructionsPath: r.instructions,
		},
	}
}

func (r *rig) workspace(issue string) string {
	return filepath.Join(r.stateDir, "workspaces", issue)
}

func probe(t *testing.T, rt *Runtime, loc runtime.Locator) runtime.Observation {
	t.Helper()
	obs, err := rt.Probe(testwait.Context(t), loc)
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	return obs
}

func (r *rig) nextSweep(t *testing.T, what string, observations <-chan runtime.Observation) runtime.Observation {
	t.Helper()
	period := r.clock.Now().Add(r.rt.probeInterval)
	testwait.Until(t, what+": the sweep's period, at "+period.Format(time.RFC3339Nano)+", the one deadline armed", func() ([]time.Time, bool) {
		armed := r.clock.Armed()
		return armed, len(armed) == 1 && armed[0].Equal(period)
	})
	r.clock.Set(period)
	got := testwait.Until(t, what, func() (sweepReport, bool) {
		select {
		case obs, open := <-observations:
			return sweepReport{obs, open}, true
		default:
			return sweepReport{}, false
		}
	})
	if !got.open {
		t.Fatalf("%s: the sweep's channel closed", what)
	}
	return got.obs
}

type sweepReport struct {
	obs  runtime.Observation
	open bool
}

type hungServer struct {
	mu     sync.Mutex
	held   []net.Conn
	ranOut int
}

func listenHung(t *testing.T, path string) *hungServer {
	t.Helper()
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	h := &hungServer{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			h.mu.Lock()
			h.held = append(h.held, conn)
			h.mu.Unlock()
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, conn := range h.held {
			conn.Close()
		}
	})
	return h
}

func (h *hungServer) accepted() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.held)
}

func (h *hungServer) outlast(t *testing.T, clk *clocktest.Fake, commandTimeout time.Duration, what string, done func() bool) {
	t.Helper()
	for {
		var deadline time.Time
		finished := false
		testwait.Eventually(t, what+", or a client the hung server holds, its command timeout armed", func() bool {
			if done() {
				finished = true
				return true
			}
			if h.accepted() <= h.ranOut {
				return false
			}
			deadline = clk.Now().Add(commandTimeout)
			return slices.Contains(clk.Armed(), deadline)
		})
		if finished {
			return
		}
		clk.Set(deadline)
		h.ranOut++
	}
}

func (h *hungServer) returning(t *testing.T, r *rig, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	h.outlast(t, r.clock, r.rt.commandTimeout, what+" to return", func() bool {
		select {
		case <-done:
			return true
		default:
			return false
		}
	})
}

func awaitGone(t *testing.T, rt *Runtime, loc runtime.Locator, after string) {
	t.Helper()
	testwait.Until(t, "Probe after "+after+" to read gone", paced(costlyPace, func() (runtime.Observation, bool) {
		obs := probe(t, rt, loc)
		if obs.Kind == runtime.Alive {
			t.Fatalf("Probe after %s = %+v: the stopped process is running", after, obs)
		}
		return obs, obs.Kind == runtime.Gone
	}))
}

const costlyPace = 50 * time.Millisecond

func paced[T any](every time.Duration, read func() (T, bool)) func() (T, bool) {
	var last time.Time
	return func() (T, bool) {
		if wait := every - time.Since(last); !last.IsZero() && wait > 0 {
			time.Sleep(wait)
		}
		last = time.Now()
		return read()
	}
}

func panePid(t *testing.T, loc runtime.Locator) int {
	t.Helper()
	inc, err := parseIncarnation(loc.Incarnation)
	if err != nil {
		t.Fatal(err)
	}
	return inc.pid
}

type taskScopePeerFixture struct {
	*stubConn
	pid        int
	generation uint64
	ended      bool
}

func (c *taskScopePeerFixture) TaskScopePeer() (int, uint64, error) {
	return c.pid, c.generation, nil
}

func (c *taskScopePeerFixture) TaskScopeEnded(context.Context) bool {
	return c.ended
}

type taskScopeTestConns func(claim.Token) (runtime.Conn, bool)

func (f taskScopeTestConns) Conn(token claim.Token) (runtime.Conn, bool) {
	return f(token)
}

func TestRealTmuxTaskScopeStopRequiresTheExactPeerAndEnd(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-20", "LEGION-20", claim.RoleImplementer)
	spec.Generation = 17
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	conn := r.stream.await(t, loc.Claim)
	conn.holdShutdowns.Store(true)
	_, inc, err := r.rt.paneOf(loc)
	if err != nil {
		t.Fatal(err)
	}
	pid, _, err := r.rt.paneShim(inc)
	if err != nil {
		t.Fatal(err)
	}
	peer := &taskScopePeerFixture{stubConn: conn, pid: pid, generation: spec.Generation}
	rt := r.newRuntime(func(o *Options) {
		o.Conns = taskScopeTestConns(func(token claim.Token) (runtime.Conn, bool) {
			return peer, token == loc.Claim
		})
	})
	if err := rt.StopTaskScope(ctx, loc, spec.Generation+1); err == nil || conn.shutdowns.Load() != 0 {
		t.Fatalf("a different generation requested shutdown or proved end: %v", err)
	}
	peer.pid = os.Getpid()
	if err := rt.StopTaskScope(ctx, loc, spec.Generation); err == nil || conn.shutdowns.Load() != 0 {
		t.Fatalf("a different shim requested shutdown or proved end: %v", err)
	}
	peer.pid = pid
	if err := rt.StopTaskScope(ctx, loc, spec.Generation); err == nil || conn.shutdowns.Load() != 1 {
		t.Fatalf("shutdown without the end frame wrote no request or proved end: %v", err)
	}
	peer.ended = true
	if err := rt.StopTaskScope(ctx, loc, spec.Generation); err != nil {
		t.Fatalf("the exact peer's end frame did not settle the stop: %v", err)
	}
}

func TestRealTmuxWriterScopeSurvivesLostReplyAndRejectsPaneReuse(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-20", "LEGION-20", claim.RoleImplementer)
	nextToken := "next-" + spec.BootToken
	socket := filepath.Join(r.dir, "scope.sock")
	addr := "unix://" + socket
	writerProgram := filepath.Join(r.dir, "omp")
	if err := os.WriteFile(writerProgram, []byte(`#!/bin/sh
/bin/sh -c 'while printf "write\n" >>"$1"; do /bin/sleep 0.05; done' writer "$1" &
echo "$!" >"$1.pid"
wait
`), 0o700); err != nil {
		t.Fatal(err)
	}
	type paneWriter struct {
		loc  runtime.Locator
		gen  uint64
		path string
	}
	var active atomic.Pointer[paneWriter]
	type receipt struct {
		paneWriter
		writes []byte
		err    error
	}
	lostReply := errors.New("the proof reply was lost when the stream stopped")
	listen := func(lost bool) (*Runtime, *stream.Listener, context.CancelFunc, <-chan receipt) {
		t.Helper()
		received := make(chan receipt, 1)
		life, cancel := context.WithCancel(ctx)
		t.Cleanup(cancel)
		listener, err := stream.Listen(life, addr, func(boot string) (claim.Token, uint64, bool, bool, error) {
			switch boot {
			case spec.BootToken:
				return spec.Claim, 1, false, true, nil
			case nextToken:
				return spec.Claim, 2, false, true, nil
			default:
				return "", 0, false, false, nil
			}
		}, stream.Options{
			RPCTimeout: testwait.Remaining(t), Log: quietLog(),
			RecordTaskScopeEnd: func(ctx context.Context, token claim.Token, gen uint64, pid int) error {
				writer := active.Load()
				if writer == nil || token != writer.loc.Claim || gen != writer.gen {
					return errors.New("scope proof named another process")
				}
				writes, err := os.ReadFile(writer.path)
				if err := r.rt.VerifyTaskScopePeer(ctx, writer.loc, pid); err != nil {
					return err
				}
				select {
				case received <- receipt{paneWriter: *writer, writes: writes, err: err}:
				default:
				}
				if err != nil {
					return err
				}
				if lost {
					return lostReply
				}
				return nil
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		return r.newRuntime(func(o *Options) { o.Conns = listener }), listener, cancel, received
	}
	command := func(boot string, writes string, gen uint64) string {
		t.Helper()
		tokenFile := filepath.Join(r.dir, "scope-token-"+strconv.FormatUint(gen, 10))
		if err := os.WriteFile(tokenFile, []byte(boot+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := []string{r.legion, "worker-shim", "--dir", r.dir, "--connect", addr, "--boot-token-file", tokenFile,
			"--" + shimwire.FreezeWritersFlag, "--", writerProgram, writes}
		for i := range args {
			args[i] = shellprefix.Word(args[i])
		}
		return "exec " + strings.Join(args, " ")
	}
	observedLocator := func(window, pane, writes string, gen uint64) runtime.Locator {
		t.Helper()
		pid, err := strconv.Atoi(r.mustTmux("display-message", "-p", "-t", pane, "#{pane_pid}"))
		if err != nil || pid <= 0 {
			t.Fatalf("read the exact live pane PID: %d (%v)", pid, err)
		}
		ticks, alive, err := r.rt.startTicks(pid)
		if err != nil || !alive {
			t.Fatalf("read the pane process identity: alive=%t (%v)", alive, err)
		}
		loc := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: fmt.Sprintf("%d:%d", pid, ticks),
			Tmux: &runtime.TmuxLocator{Window: window, Pane: pane}}
		active.Store(&paneWriter{loc: loc, gen: gen, path: writes})
		return loc
	}
	awaitWrite := func(path string, after int64) int64 {
		t.Helper()
		return testwait.Until(t, "the same pane writer to append to "+path, func() (int64, bool) {
			info, err := os.Stat(path)
			if err != nil {
				return 0, false
			}
			return info.Size(), info.Size() > after
		})
	}
	wantProof := func(received <-chan receipt, loc runtime.Locator, gen uint64) []byte {
		t.Helper()
		got := testwait.Receive(t, "the authenticated shim's writer scope end", received)
		if got.gen != gen || got.loc.Claim != loc.Claim || got.loc.Incarnation != loc.Incarnation || *got.loc.Tmux != *loc.Tmux {
			t.Fatalf("scope proof names %s generation %d, want %s generation %d", got.loc.Label(), got.gen, loc.Label(), gen)
		}
		if got.err != nil || len(got.writes) == 0 {
			t.Fatalf("read %s at its scope witness: %d bytes (%v)", got.path, len(got.writes), got.err)
		}
		return got.writes
	}

	rt, first, cancel, firstProof := listen(true)
	firstWrites := filepath.Join(r.dir, "original-writes")
	ids := strings.Fields(r.mustTmux("-f", "/dev/null", "new-session", "-d", "-s", rt.Socket(), "-c", r.dir,
		"-P", "-F", "#{window_id}\t#{pane_id}", command(spec.BootToken, firstWrites, 1)))
	if len(ids) != 2 {
		t.Fatalf("the runtime did not start an identified pane: %q", ids)
	}
	r.mustTmux("set-option", "-w", "-t", ids[1], "remain-on-exit", "on")
	original := observedLocator(ids[0], ids[1], firstWrites, 1)
	if _, err := first.Await(ctx, spec.Claim); err != nil {
		t.Fatal(err)
	}
	awaitWrite(firstWrites, 0)
	if err := rt.TrackTaskScope(ctx, original, 1); err != nil {
		t.Fatalf("track the exact original shim: %v", err)
	}
	if err := rt.StopTaskScope(ctx, original, 1); err == nil {
		t.Fatal("scope completion did not wait for the unrecorded proof")
	}
	atWitness := wantProof(firstProof, original, 1)
	cancel()
	testwait.Eventually(t, "the first daemon to remove its socket", func() bool {
		_, err := os.Stat(socket)
		return errors.Is(err, os.ErrNotExist)
	})
	rt, second, _, secondProof := listen(false)
	if replayed := wantProof(secondProof, original, 1); !slices.Equal(atWitness, replayed) {
		t.Fatalf("the original writer appended between the first and replayed scope witnesses: %d then %d bytes", len(atWitness), len(replayed))
	}
	inc, err := parseIncarnation(original.Incarnation)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the original shim to retire while its dead pane is retained", paced(costlyPace, func() (string, bool) {
		ticks, alive, err := rt.startTicks(inc.pid)
		if err != nil {
			t.Fatalf("read the recorded process %s: %v", original.Incarnation, err)
		}
		if alive && ticks == inc.ticks {
			return "the exact original process still exists", false
		}
		pane := r.mustTmux("display-message", "-p", "-t", ids[1], "#{pane_id} #{pane_dead}")
		return pane, pane == ids[1]+" 1"
	}))
	if observed := probe(t, rt, original); observed.Kind != runtime.NotRecordedProcess {
		t.Fatalf("probe of the retained dead pane = %+v, want %s", observed, runtime.NotRecordedProcess)
	}
	secondWrites := filepath.Join(r.dir, "replacement-writes")
	r.mustTmux("respawn-pane", "-t", ids[1], command(nextToken, secondWrites, 2))
	successor := observedLocator(ids[0], ids[1], secondWrites, 2)
	if successor.Incarnation == original.Incarnation {
		t.Fatal("the reused pane did not acquire a distinct process identity")
	}
	if _, err := second.Await(ctx, spec.Claim); err != nil {
		t.Fatal(err)
	}
	awaitWrite(secondWrites, 0)
	if err := rt.StopTaskScope(ctx, original, 1); err == nil {
		t.Fatal("the old locator proved the scope end of a new generation")
	}
	afterOldReplay := awaitWrite(secondWrites, 0)
	awaitWrite(secondWrites, afterOldReplay)
	if after, err := os.ReadFile(firstWrites); err != nil || !slices.Equal(atWitness, after) {
		t.Fatalf("the original writer changed after its first scope witness and pane reuse: %d then %d bytes (%v)", len(atWitness), len(after), err)
	}
	if err := rt.StopTaskScope(ctx, successor, 2); err != nil {
		t.Fatalf("end the exact replacement process scope: %v", err)
	}
	wantProof(secondProof, successor, 2)
}

// TestRealTmuxShimWithoutKernelChildrenLists runs both processes under one Unix
// account. TestPaneShimCallersFindTheChildWithoutKernelLists tests the choice of
// UID when the wrapper and shim belong to different users.
func TestRealTmuxShimWithoutKernelChildrenLists(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/stat"); errors.Is(err, fs.ErrNotExist) {
		t.Skipf("this test requires Linux process information in /proc: %v", err)
	} else if err != nil {
		t.Fatal(err)
	}
	requireMissingThreadChildren(t, os.Getpid())
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-20", "LEGION-20", claim.RoleImplementer)
	addr := "unix://" + filepath.Join(r.dir, "peer.sock")
	listenCtx, cancel := context.WithCancel(ctx)
	t.Cleanup(cancel)
	listener, err := stream.Listen(listenCtx, addr, func(token string) (claim.Token, uint64, bool, bool, error) {
		return spec.Claim, spec.Generation, false, token == spec.BootToken, nil
	}, stream.Options{RPCTimeout: testwait.Remaining(t), Log: quietLog()})
	if err != nil {
		t.Fatal(err)
	}
	account := thisAccount(t)
	rt := r.newRuntime(func(o *Options) {
		o.Conns = listener
		o.PaneUser = paneUserOf(t, account, &recordingSwitch{}, "/usr/bin/sudo")
	})
	tokenFile := filepath.Join(r.dir, "peer-boot-token")
	if err := os.WriteFile(tokenFile, []byte(spec.BootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{r.legion, "worker-shim", "--connect", addr, "--boot-token-file", tokenFile, "--", r.omp, "--mode", "rpc"}
	for i, arg := range args {
		args[i] = shellprefix.Word(arg)
	}
	wrapper := strings.Join(args, " ") + "; :"
	ids := r.mustTmux("-f", "/dev/null", "new-session", "-d", "-s", rt.Socket(), "-c", r.dir,
		"-e", "LEGION_BOOT_TOKEN_FILE="+tokenFile, "-e", "LEGION_DAEMON_URL="+r.daemon.server.URL,
		"-P", "-F", "#{window_id}\t#{pane_id}\t#{pane_pid}", "/bin/sh", "-c", wrapper)
	fields := strings.Fields(ids)
	if len(fields) != 3 {
		t.Fatalf("tmux reported %q, want window, pane and PID", ids)
	}
	panePID, err := strconv.Atoi(fields[2])
	if err != nil {
		t.Fatalf("parse pane PID from %q: %v", ids, err)
	}
	requireMissingThreadChildren(t, panePID)
	ticks, alive, err := rt.startTicks(panePID)
	if err != nil || !alive {
		t.Fatalf("read pane PID %d start time: alive=%t, %v", panePID, alive, err)
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: fmt.Sprintf("%d:%d", panePID, ticks),
		Tmux: &runtime.TmuxLocator{Window: fields[0], Pane: fields[1]},
	}
	conn, err := listener.Await(ctx, spec.Claim)
	if err != nil {
		out, _ := r.tmux("capture-pane", "-pt", fields[1])
		t.Fatalf("wait for worker-shim Unix stream: %v\npane output:\n%s", err, out)
	}
	peer, ok := conn.(runtime.TaskScopeConn)
	if !ok {
		t.Fatal("worker connection has no process witness")
	}
	shimPID, generation, err := peer.TaskScopePeer()
	if err != nil || shimPID <= 0 || shimPID == panePID || generation != spec.Generation {
		t.Fatalf("Unix peer = PID %d, generation %d, %v, want a shim distinct from wrapper PID %d at generation %d", shimPID, generation, err, panePID, spec.Generation)
	}
	shimStat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", shimPID))
	if err != nil {
		t.Fatalf("read Unix peer stat: %v", err)
	}
	_, parent, err := parseProcStatCommAndParent(string(shimStat))
	if err != nil || parent != panePID {
		t.Fatalf("Unix peer PID %d parent = %d, %v, want tmux wrapper PID %d", shimPID, parent, err, panePID)
	}
	binary, err := os.Stat(r.legion)
	if err != nil {
		t.Fatal(err)
	}
	shimExe, err := os.Stat(fmt.Sprintf("/proc/%d/exe", shimPID))
	if err != nil || !os.SameFile(binary, shimExe) {
		t.Fatalf("Unix peer PID %d does not execute the built legion binary %s: %v", shimPID, r.legion, err)
	}
	t.Logf("tmux pane %s has wrapper PID %d and worker-shim peer PID %d", fields[1], panePID, shimPID)

	t.Run("retained pane", func(t *testing.T) {
		if err := rt.ReconcileOrphans(ctx, []runtime.Known{{Claim: spec.Claim, Locator: &loc}}, 0); err != nil {
			t.Fatalf("reconcile retained pane: %v", err)
		}
		if err := rt.CheckPaneUserHello(spec.Claim); err != nil {
			t.Errorf("retained pane refused its hello: %v", err)
		}
		if obs := probe(t, rt, loc); obs.Kind != runtime.Alive || obs.Displaced {
			t.Errorf("retained pane probe = %+v, want alive", obs)
		}
	})
	t.Run("task scope peer", func(t *testing.T) {
		if err := rt.TrackTaskScope(ctx, loc, spec.Generation); err != nil {
			t.Errorf("track the real Unix peer PID %d: %v", shimPID, err)
		}
		for _, wrongPID := range []int{panePID, os.Getpid()} {
			if err := rt.VerifyTaskScopePeer(ctx, loc, wrongPID); err == nil || !strings.Contains(err.Error(), "another process") {
				t.Errorf("verify PID %d = %v, want a different-process refusal", wrongPID, err)
			}
		}
	})
}

func requireMissingThreadChildren(t *testing.T, pid int) {
	t.Helper()
	taskDir := fmt.Sprintf("/proc/%d/task", pid)
	threads, err := os.ReadDir(taskDir)
	if err != nil || len(threads) == 0 {
		t.Fatalf("enumerate threads of PID %d: %d threads, %v", pid, len(threads), err)
	}
	for _, thread := range threads {
		path := filepath.Join(taskDir, thread.Name(), "children")
		_, err := os.Stat(path)
		switch {
		case err == nil:
			t.Skipf("kernel provides %s; this test requires absent thread children lists", path)
		case !errors.Is(err, fs.ErrNotExist):
			t.Fatalf("check thread children file %s: %v", path, err)
		}
	}
}

func TestRealTmuxReleaseStopsDetachedWriter(t *testing.T) {
	t.Parallel()
	setsid, err := exec.LookPath("setsid")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writes := filepath.Join(dir, "writes")
	pidFile := filepath.Join(dir, "pid")
	script := shellprefix.Word(setsid) + " /bin/sh -c " + shellprefix.Word(
		`trap '' HUP TERM; echo "$$" >"$1"; while :; do date +%s%N >>"$2"; sleep 0.05; done`) +
		" sh " + shellprefix.Word(pidFile) + " " + shellprefix.Word(writes) +
		" </dev/null >/dev/null 2>&1 & exec /bin/sleep 60"
	r := newRig(t, func(o *Options) {
		o.Launchers = ompOnly(shellprefix.Word("/bin/sh") + " -c " + shellprefix.Word(script) + " sh")
	})
	ctx := testwait.Context(t)
	loc, err := r.rt.Spawn(ctx, r.spec("LEGION-20", "LEGION-20", claim.RoleArchitect))
	if err != nil {
		t.Fatal(err)
	}
	r.stream.await(t, loc.Claim)
	writer := testwait.Until(t, "detached process to publish its pid", paced(costlyPace, func() (int, bool) {
		data, _ := os.ReadFile(pidFile)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(data)))
		return pid, pid > 1
	}))
	t.Cleanup(func() { _ = syscall.Kill(-writer, syscall.SIGKILL) })
	writing := func() (int, bool) {
		raw, _ := os.ReadFile(writes)
		lines := strings.Count(string(raw), "\n")
		return lines, lines >= 2
	}
	testwait.Until(t, "the detached writer to write repeatedly before release", paced(costlyPace, writing))
	if err := r.rt.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Fatal(err)
	}
	awaitGone(t, r.rt, loc, "release")
	after, _ := writing()
	limit := time.NewTimer(350 * time.Millisecond)
	defer limit.Stop()
	tick := time.NewTicker(costlyPace)
	defer tick.Stop()
	for {
		select {
		case <-tick.C:
			if now, _ := writing(); now > after {
				t.Fatalf("detached writer appended %d lines after release returned and the pane was gone", now-after)
			}
		case <-limit.C:
			return
		}
	}
}

func procCmdline(pid int) []string {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return nil
	}
	return strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00")
}

func procEnviron(t *testing.T, pid int) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{}
	for _, entry := range strings.Split(strings.TrimRight(string(raw), "\x00"), "\x00") {
		name, value, _ := strings.Cut(entry, "=")
		env[name] = value
	}
	return env
}

func descendant(t *testing.T, root int, name string) int {
	t.Helper()
	found := 0
	testwait.Until(t, name+" under pid "+strconv.Itoa(root), paced(costlyPace, func() (int, bool) {
		children := map[int][]int{}
		entries, _ := os.ReadDir("/proc")
		entries = slices.CompactFunc(entries, func(a, b os.DirEntry) bool { return a.Name() == b.Name() })
		for _, entry := range entries {
			pid, err := strconv.Atoi(entry.Name())
			if err != nil {
				continue
			}
			stat, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
			if err != nil {
				continue
			}
			fields := strings.Fields(string(stat[strings.LastIndexByte(string(stat), ')')+1:]))
			if ppid, err := strconv.Atoi(fields[1]); err == nil {
				children[ppid] = append(children[ppid], pid)
			}
		}
		queue := []int{root}
		for len(queue) > 0 {
			pid := queue[0]
			queue = queue[1:]
			if argv := procCmdline(pid); len(argv) > 0 && filepath.Base(argv[0]) == name {
				found = pid
				return found, true
			}
			queue = append(queue, children[pid]...)
		}
		return 0, false
	}))
	return found
}

func readReport(t *testing.T, workspace string, pid int) map[string]any {
	t.Helper()
	path := filepath.Join(workspace, fmt.Sprintf("standin-%d.json", pid))
	type reading struct {
		Report map[string]any
		Err    string
	}
	got := testwait.Until(t, fmt.Sprintf("the stand-in's report at %s, naming pid %d", path, pid), func() (reading, bool) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return reading{Err: err.Error()}, false
		}
		var report map[string]any
		if err := json.Unmarshal(raw, &report); err != nil {
			return reading{Err: fmt.Sprintf("%d bytes that do not parse: %v", len(raw), err)}, false
		}
		if named, ok := report["pid"].(float64); !ok || int(named) != pid {
			return reading{Report: report, Err: fmt.Sprintf("the report names pid %v", report["pid"])}, false
		}
		return reading{Report: report}, true
	})
	return got.Report
}

func awaitSweepReport(t *testing.T, what string, observations <-chan runtime.Observation) runtime.Observation {
	t.Helper()
	type read struct {
		obs  runtime.Observation
		open bool
	}
	reads := make(chan read, 1)
	go func() {
		obs, open := <-observations
		reads <- read{obs, open}
	}()
	got := testwait.Receive(t, what, reads)
	if !got.open {
		t.Fatalf("%s: the sweep's channel closed first: Observe's context ended before the sweep reported", what)
	}
	return got.obs
}

func hasKillPane(argvs [][]string) bool {
	for _, argv := range argvs {
		if slices.Contains(argv, "kill-pane") {
			return true
		}
	}
	return false
}

func TestRealTmuxLifecycle(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-1", "LEGION-1", claim.RoleReviewer)
	reviewerDir, err := WorkspaceDir(r.stateDir, spec.Repository, spec.Issue)
	if err != nil {
		t.Fatal(err)
	}

	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if err := loc.Validate(); err != nil || loc.Runtime != runtime.RuntimeTmux || loc.Claim != spec.Claim {
		t.Fatalf("Spawn returned %+v (%v)", loc, err)
	}
	registration := r.daemon.awaitReady(t, spec.BootToken)
	if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
		t.Fatalf("Probe after spawn = %+v, want alive", obs)
	}

	conn := r.stream.await(t, spec.Claim)
	if err := conn.Prompt(ctx, runtime.NewSend("delivery-1"), "hello"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	conn.awaitEvent(t, shimwire.TypeAgentStart)
	if state, err := conn.GetState(ctx); err != nil || state.IsStreaming {
		t.Fatalf("GetState = (%+v, %v)", state, err)
	}

	pid := panePid(t, loc)
	if argv := procCmdline(pid); len(argv) < 2 || filepath.Base(argv[0]) != "legion" || argv[1] != "worker-shim" {
		t.Errorf("the pane's process is %q, want the shim the pane's shell exec'd", argv)
	}
	omp := descendant(t, pid, "omp")
	env := procEnviron(t, omp)
	secrets := filepath.Join(r.stateDir, "secrets")
	for name, want := range map[string]string{
		"PATH":                   filepath.Join(r.stateDir, "bin") + ":/legion-test-path-marker:" + os.Getenv("PATH"),
		"GH_CONFIG_DIR":          filepath.Join(secrets, string(spec.Claim)+"-gh", "acme"),
		"LEGION_GH_OWNERS_DIR":   filepath.Join(secrets, string(spec.Claim)+"-gh"),
		"LEGION_GH_PATH":         fakeGH,
		"GH_TOKEN":               "",
		"GITHUB_TOKEN":           "",
		"GH_HOST":                "",
		"PERSON_SIGNIN_TRADE":    "off",
		"LEGION_TREE":            "LEGION-1",
		"LEGION_ISSUE":           "LEGION-1",
		"LEGION_ROLE":            "reviewer",
		"LEGION_GENERATION":      "1",
		"LEGION_PROJECT":         r.project,
		"LEGION_DAEMON_URL":      r.daemon.server.URL,
		"LEGION_STATE_DIR":       r.stateDir,
		"LEGION_WORKSPACE":       r.workspace(spec.Issue),
		"ENVOY_NATS_URL":         "nats://127.0.0.1:4222",
		"ENVOY_URL":              "http://127.0.0.1:9020",
		"GIT_TERMINAL_PROMPT":    "0",
		"LEGION_BOOT_TOKEN_FILE": filepath.Join(secrets, string(spec.Claim)),
		"ENVOY_TOKEN_FILE":       filepath.Join(secrets, string(spec.Claim)+"-envoy_token"),
		"NATS_NKEY_SEED_FILE":    filepath.Join(secrets, string(spec.Claim)+"-nats_nkey_seed"),
	} {
		if env[name] != want {
			t.Errorf("OMP's %s = %q, want %q", name, env[name], want)
		}
	}
	for name, value := range env {
		if value == spec.BootToken || value == spec.Secrets["ENVOY_TOKEN"] || strings.Contains(value, spec.Secrets["NATS_NKEY_SEED"]) {
			t.Errorf("OMP's %s carries a secret's value", name)
		}
	}
	for pointer, want := range map[string]string{
		"LEGION_BOOT_TOKEN_FILE": spec.BootToken,
		"ENVOY_TOKEN_FILE":       spec.Secrets["ENVOY_TOKEN"],
		"NATS_NKEY_SEED_FILE":    spec.Secrets["NATS_NKEY_SEED"],
	} {
		if info, err := os.Stat(env[pointer]); err != nil {
			t.Errorf("%s file %s: %v", pointer, env[pointer], err)
		} else if info.Mode().Perm() != 0o600 {
			t.Errorf("%s file %s: mode %v, want 0600", pointer, env[pointer], info.Mode().Perm())
		}
		if got, _ := os.ReadFile(env[pointer]); string(got) != want {
			t.Errorf("%s file holds the wrong secret", pointer)
		}
	}
	if info, err := os.Stat(env["GH_CONFIG_DIR"]); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
		t.Errorf("GH_CONFIG_DIR %s: %v, %v; want a 0700 directory", env["GH_CONFIG_DIR"], info, err)
	}
	hosts, err := os.ReadFile(filepath.Join(env["GH_CONFIG_DIR"], ghconfig.HostsFile))
	if err != nil {
		t.Errorf("the pane's hosts.yml: %v", err)
	} else if token, err := ghconfig.TokenFromHosts(hosts); err != nil || token != staticOwnerToken(spec.Role, "acme") {
		t.Errorf("the pane's hosts.yml holds %q (%v), want %q", token, err, staticOwnerToken(spec.Role, "acme"))
	}
	if info, err := os.Stat(filepath.Join(env["GH_CONFIG_DIR"], ghconfig.ConfigFile)); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("the pane's config.yml: %v, %v; want mode 0600", info, err)
	}
	if info, err := os.Stat(secrets); err != nil {
		t.Errorf("secrets directory: %v", err)
	} else if info.Mode().Perm() != 0o700 {
		t.Errorf("secrets directory mode %v, want 0700", info.Mode().Perm())
	}
	for _, argv := range r.recorded() {
		for i, word := range argv {
			if strings.Contains(word, spec.BootToken) || strings.Contains(word, spec.Secrets["ENVOY_TOKEN"]) || strings.Contains(word, spec.Secrets["NATS_NKEY_SEED"]) {
				t.Errorf("a secret reached tmux's argv: %q", argv[3])
			}
			if word == "-e" && i+1 < len(argv) && strings.HasPrefix(argv[i+1], "PATH=") {
				t.Errorf("PATH rode a -e pair: %q", argv[i+1])
			}
		}
	}

	report := readReport(t, reviewerDir, omp)
	args, _ := report["systemPromptArgs"].([]any)
	if promptFile := filepath.Join(r.stateDir, "secrets", string(spec.Claim)+"-system-prompt.md"); len(args) != 1 || args[0] != promptFile {
		t.Errorf("OMP's --append-system-prompt values = %q, want exactly one: the claim's prompt file %s", args, promptFile)
	}
	prompts, _ := report["systemPrompt"].([]any)
	want := "You are the stand-in tester.\n\n" + spec.Prompt.Addressing + "\n\n# Deployment instructions (demo)\n\nRun the checks."
	if len(prompts) != 1 || prompts[0] != want {
		t.Errorf("OMP's system prompt texts = %q, want exactly one: %q", prompts, want)
	}
	if report["mode"] != "rpc" || report["resumed"] != false {
		t.Errorf("OMP ran with mode %v resumed %v, want rpc and fresh", report["mode"], report["resumed"])
	}

	before := len(r.recorded())
	if err := r.rt.Stop(ctx, loc); err != nil {
		t.Fatalf("Stop: %v", err)
	}
	if hasKillPane(r.recorded()[before:]) {
		t.Errorf("a graceful stop killed the pane")
	}
	awaitGone(t, r.rt, loc, "suspend")

	resumed := r.spec("LEGION-1", "LEGION-1", claim.RoleReviewer)
	resumed.ResumeSessionFile = registration.OmpSessionFile
	loc2, err := r.rt.Resume(ctx, &loc, resumed)
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if loc2.Incarnation == loc.Incarnation {
		t.Errorf("Resume kept the old incarnation %s", loc.Incarnation)
	}
	if again := r.daemon.awaitReady(t, resumed.BootToken); again.SessionID != registration.SessionID {
		t.Errorf("the resumed agent registered as session %s, want %s", again.SessionID, registration.SessionID)
	}
	if report := readReport(t, reviewerDir, descendant(t, panePid(t, loc2), "omp")); report["resumed"] != true {
		t.Errorf("the resumed OMP was not started with --resume: %v", report["argv"])
	}

	conn2 := r.stream.await(t, spec.Claim)
	if err := conn2.Prompt(ctx, runtime.NewSend("delivery-2"), "ignore SIGTERM"); err != nil {
		t.Fatalf("Prompt: %v", err)
	}
	conn2.holdShutdowns.Store(true)
	before = len(r.recorded())
	const grace = 500 * time.Millisecond
	impatient := r.newRuntime(func(o *Options) { o.StopGrace = grace })
	released := make(chan error, 1)
	go func() { released <- impatient.Release(ctx, runtime.Known{Claim: loc2.Claim, Locator: &loc2}) }()
	if err := passDeadline(t, r.clock, r.clock.Now().Add(grace), fmt.Sprintf("the release's %s grace", grace), released); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if sent := conn2.shutdowns.Load(); sent != 1 {
		t.Errorf("the release sent %d shutdown frames, want one before it killed the pane", sent)
	}
	if !hasKillPane(r.recorded()[before:]) {
		t.Errorf("an agent that ignored its shutdown was not killed")
	}
	awaitGone(t, r.rt, loc2, "release")

	before = len(r.recorded())
	if err := r.rt.Release(ctx, runtime.Known{Claim: loc2.Claim}); err != nil {
		t.Fatalf("Release with no locator: %v", err)
	}
	if ran := r.recorded()[before:]; len(ran) != 0 {
		t.Errorf("a release with no locator ran %q", ran)
	}

	missing := r.spec("LEGION-1", "LEGION-1", claim.RoleReviewer)
	missing.ResumeSessionFile = filepath.Join(r.dir, "no-such-session.jsonl")
	before = len(r.recorded())
	if _, err := r.rt.Resume(ctx, &loc2, missing); err == nil || !errors.Is(err, runtime.ErrSessionFileMissing) ||
		!strings.Contains(err.Error(), "no OMP session at "+missing.ResumeSessionFile) {
		t.Errorf("Resume from a missing session file = %v, want it to name the session and wrap runtime.ErrSessionFileMissing", err)
	}
	for _, argv := range r.recorded()[before:] {
		if v := verb(argv); v == "new-window" || v == "split-window" {
			t.Errorf("a resume of a missing session opened a pane: %q", argv)
		}
	}
}

func TestRealTmuxSpawnReturnsOnlyOnceThePaneRunsItsCommand(t *testing.T) {
	t.Parallel()
	const forkReads = 20
	r := newRig(t)
	ctx := testwait.Context(t)
	read := r.rt.readProc
	var mu sync.Mutex
	reads := map[int]int{}
	r.rt.readProc = func(path string) ([]byte, error) {
		body, err := read(path)
		var pid int
		var file string
		if err != nil || !procFile.MatchString(path) {
			return body, err
		}
		fmt.Sscanf(strings.TrimPrefix(path, "/proc/"), "%d/%s", &pid, &file)
		stat, err := read(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return body, nil
		}
		comm, parentPid, err := parseProcStatCommAndParent(string(stat))
		if err != nil {
			t.Errorf("read pid %d's stat: %v", pid, err)
			return body, nil
		}
		parent, err := read(fmt.Sprintf("/proc/%d/stat", parentPid))
		if err != nil {
			return body, nil
		}
		if parentComm, _, err := parseProcStatCommAndParent(string(parent)); err != nil || parentComm != "tmux: server" || comm == "tmux: server" {
			return body, nil
		}
		mu.Lock()
		reads[pid]++
		forked := reads[pid] <= forkReads
		mu.Unlock()
		if !forked {
			return body, nil
		}
		if file == "cmdline" {
			return read(fmt.Sprintf("/proc/%d/cmdline", parentPid))
		}
		open, end := strings.IndexByte(string(body), '('), strings.LastIndexByte(string(body), ')')
		return []byte(string(body[:open+1]) + "tmux: server" + string(body[end:])), nil
	}

	loc, err := r.rt.Spawn(ctx, r.spec("LEGION-8", "LEGION-8", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
		t.Fatalf("Probe right after Spawn = %+v, want alive: the locator was handed out while its pane was still tmux's fork", obs)
	}
}

func TestRealTmuxSpawnThatFailsAfterOpeningItsPaneKillsThePane(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse    func(execed bool, reads int) bool
		startTime bool
	}{
		"while it waits for the pane's command":       {refuse: func(bool, int) bool { return true }},
		"when it reads the pane process's start time": {refuse: func(execed bool, reads int) bool { return execed && reads >= 2 }, startTime: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx := testwait.Context(t)
			read := r.rt.readProc
			var mu sync.Mutex
			execedReads, refused := map[int]int{}, map[int]int{}
			r.rt.readProc = func(path string) ([]byte, error) {
				var pid int
				if _, err := fmt.Sscanf(path, "/proc/%d/stat", &pid); err != nil {
					return read(path)
				}
				stat, err := read(path)
				if err != nil {
					return stat, err
				}
				comm, parentPid, err := parseProcStatCommAndParent(string(stat))
				if err != nil {
					return stat, nil
				}
				parent, err := read(fmt.Sprintf("/proc/%d/stat", parentPid))
				if err != nil {
					return stat, nil
				}
				if parentComm, _, err := parseProcStatCommAndParent(string(parent)); err != nil || parentComm != "tmux: server" {
					return stat, nil
				}
				mu.Lock()
				defer mu.Unlock()
				execed := comm != "tmux: server"
				if execed {
					execedReads[pid]++
				}
				if !tc.refuse(execed, execedReads[pid]) {
					return stat, nil
				}
				refused[pid] = execedReads[pid]
				return nil, &fs.PathError{Op: "open", Path: path, Err: syscall.EACCES}
			}

			if loc, err := r.rt.Spawn(ctx, r.spec("LEGION-8", "LEGION-8", claim.RoleArchitect)); err == nil || !errors.Is(err, syscall.EACCES) {
				t.Fatalf("Spawn = %+v, %v; want the refused /proc read", loc, err)
			}
			mu.Lock()
			defer mu.Unlock()
			if len(refused) == 0 {
				t.Fatal("no pane process read was refused: the launch did not get as far as its pane")
			}
			for pid, reads := range refused {
				if tc.startTime && reads < 2 {
					t.Fatalf("pane process %d's refused read came %d reads after its command started, not startTicks' second", pid, reads)
				}
				testwait.Eventually(t, fmt.Sprintf("pane process %d to end after its Spawn failed", pid), func() bool {
					_, err := os.Stat(fmt.Sprintf("/proc/%d", pid))
					return os.IsNotExist(err)
				})
			}
		})
	}
}

var procFile = regexp.MustCompile(`^/proc/[0-9]+/(stat|cmdline)$`)

func TestRealTmuxSplitsIntoTheIssueWindow(t *testing.T) {
	t.Parallel()
	var mintMu sync.Mutex
	mints := 0
	minting := func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
		bundle, err := staticCredential(ctx, issue, role, repo)
		mintMu.Lock()
		mints++
		token := fmt.Sprintf("ghs_mint_%d", mints)
		mintMu.Unlock()
		written := bundle.Dirs[bundle.Default]
		bundle.Dirs[bundle.Default] = ghconfig.Render(token, written.App, staticCredentialExpiry)
		return bundle, err
	}
	withMinting := func(o *Options) { o.GitHubBundles = appauth.BundlesOf(minting) }
	r := newRig(t, withMinting)
	ctx := testwait.Context(t)

	architect, err := r.rt.Spawn(ctx, r.spec("LEGION-2", "LEGION-2", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn architect: %v", err)
	}
	testerSpec := r.spec("LEGION-2", "LEGION-2", claim.RoleTester)
	tester, err := r.rt.Spawn(ctx, testerSpec)
	if err != nil {
		t.Fatalf("Spawn tester: %v", err)
	}
	other, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-3", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn on another issue: %v", err)
	}
	if tester.Tmux.Window != architect.Tmux.Window || tester.Tmux.Pane == architect.Tmux.Pane {
		t.Errorf("the tester opened %+v, want a new pane in the architect's window %s", tester.Tmux, architect.Tmux.Window)
	}
	if other.Tmux.Window == architect.Tmux.Window {
		t.Errorf("another issue's pane landed in LEGION-2's window %s", other.Tmux.Window)
	}
	split := false
	for _, argv := range r.recorded() {
		if len(argv) > 5 && argv[3] == "split-window" && argv[5] == architect.Tmux.Window {
			split = true
		}
	}
	if !split {
		t.Errorf("no split-window into %s was recorded", architect.Tmux.Window)
	}
	for _, loc := range []runtime.Locator{architect, tester, other} {
		if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
			t.Errorf("Probe %s = %+v, want alive", loc.Claim, obs)
		}
	}
	if windows := r.mustTmux("list-windows", "-F", "#{window_id} #{window_name} #{@legion_owner}"); !strings.Contains(windows, architect.Tmux.Window+" legion-2 legion-"+r.project) {
		t.Errorf("the issue's window is not named for it and marked as the daemon's:\n%s", windows)
	}

	readSecrets := func() map[string]string {
		t.Helper()
		contents := map[string]string{}
		for _, file := range secretFiles(r.stateDir, testerSpec) {
			raw, err := os.ReadFile(file.Path)
			if err != nil {
				t.Fatal(err)
			}
			contents[file.Variable] = string(raw)
		}
		root := runtime.GHConfigDir(r.stateDir, testerSpec.Claim)
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			contents[path] = string(raw)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return contents
	}
	before := readSecrets()
	if _, err := r.rt.Spawn(ctx, r.spec("LEGION-2", "LEGION-2", claim.RoleTester)); err == nil ||
		!strings.Contains(err.Error(), "is still running in pane "+tester.Tmux.Pane) {
		t.Errorf("a second spawn of a live claim = %v", err)
	}
	if after := readSecrets(); !maps.Equal(after, before) {
		t.Errorf("the refused second spawn rewrote the live tester's secret files from %q to %q", before, after)
	}
	const grace = 300 * time.Millisecond
	impatient := r.newRuntime(withMinting, func(o *Options) { o.StopGrace = grace })
	resume := r.spec("LEGION-2", "LEGION-2", claim.RoleTester)
	resume.ResumeSessionFile = r.rolePrompt
	resumed := make(chan error, 1)
	go func() {
		_, err := impatient.Resume(ctx, &tester, resume)
		resumed <- err
	}()
	if err := passDeadline(t, r.clock, r.clock.Now().Add(grace), fmt.Sprintf("the resume's %s grace over a live incarnation", grace), resumed); err == nil ||
		!strings.Contains(err.Error(), "previous incarnation "+tester.Incarnation+" is still running") {
		t.Errorf("a resume over a live incarnation = %v", err)
	}
	if after := readSecrets(); !maps.Equal(after, before) {
		t.Errorf("the refused resume rewrote the live tester's secret files from %q to %q", before, after)
	}
}

func TestRealTmuxUncertainOnABrokenSocket(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	socketDir := filepath.Join(r.dir, fmt.Sprintf("tmux-%d", os.Getuid()))
	if err := os.MkdirAll(socketDir, 0o700); err != nil {
		t.Fatal(err)
	}
	hung := listenHung(t, filepath.Join(socketDir, r.rt.Socket()))
	loc := runtime.Locator{
		Runtime:     runtime.RuntimeTmux,
		Claim:       "legion-t-LEGION-9-architect",
		Incarnation: strconv.Itoa(os.Getpid()) + ":1",
		Tmux:        &runtime.TmuxLocator{Window: "@1", Pane: "%1"},
	}
	ctx := testwait.Context(t)

	var obs runtime.Observation
	var probeErr, suspendErr, releaseErr, reconcileErr error
	hung.returning(t, r, "the probe on the hung server", func() { obs, probeErr = r.rt.Probe(ctx, loc) })
	if probeErr != nil || obs.Kind != runtime.Uncertain || !strings.Contains(obs.Detail, "cannot verify pane %1: list-panes -t %1 timed out") {
		t.Errorf("Probe on a hung server = %+v, %v; want uncertain naming the timeout", obs, probeErr)
	}
	hung.returning(t, r, "the suspend on the hung server", func() { suspendErr = r.rt.Stop(ctx, loc) })
	if suspendErr == nil || !strings.Contains(suspendErr.Error(), "cannot verify pane %1") {
		t.Errorf("Stop on a hung server = %v, want a refusal", suspendErr)
	}
	hung.returning(t, r, "the release on the hung server", func() { releaseErr = r.rt.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}) })
	if releaseErr == nil || !strings.Contains(releaseErr.Error(), "cannot verify pane %1") {
		t.Errorf("Release on a hung server = %v, want a refusal", releaseErr)
	}
	hung.returning(t, r, "the reconcile on the hung server", func() {
		reconcileErr = r.rt.ReconcileOrphans(ctx, []runtime.Known{{Claim: loc.Claim, Locator: &loc}}, 0)
	})
	if reconcileErr == nil || !strings.Contains(reconcileErr.Error(), "timed out") {
		t.Errorf("ReconcileOrphans on a hung server = %v, want the listing's failure", reconcileErr)
	}
	if r.rt.probeInterval != r.rt.commandTimeout {
		t.Fatalf("the rig's probe interval %s is not its command timeout %s, which this row's sweeps rest on", r.rt.probeInterval, r.rt.commandTimeout)
	}
	sweepCtx, stop := context.WithCancel(ctx)
	defer stop()
	observations, err := r.rt.Observe(sweepCtx)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		what := fmt.Sprintf("sweep %d's report", i)
		var report sweepReport
		hung.outlast(t, r.clock, r.rt.commandTimeout, what, func() bool {
			select {
			case obs, open := <-observations:
				report = sweepReport{obs, open}
				return true
			default:
				return false
			}
		})
		if !report.open {
			t.Fatalf("%s: the sweep's channel closed", what)
		}
		if obs := report.obs; obs.Kind != runtime.Uncertain || obs.Locator.Incarnation != loc.Incarnation {
			t.Errorf("sweep %d reported %+v, want uncertain", i, obs)
		}
	}
}

func TestRealTmuxScrubRemovesAPlantedVariableAndKeepsThePaneEnvironment(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	loc, err := r.rt.Spawn(ctx, r.spec("LEGION-5", "LEGION-5", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	session := r.rt.Socket()
	r.mustTmux("set-environment", "-g", "PLANTED_TOKEN", "stale-secret")
	r.mustTmux("set-environment", "-g", "PLANTED_PEM", "-----BEGIN KEY-----\nMIIabc=\nHOME;=x\n\"; export HOME;\n-----END KEY-----")
	r.mustTmux("set-environment", "-t", session, "SSH_AUTH_SOCK", "/tmp/agent.sock")

	removed, err := r.rt.ScrubServerEnvironment(ctx)
	if err != nil {
		t.Fatalf("ScrubServerEnvironment: %v", err)
	}
	for _, name := range []string{"PLANTED_PEM", "PLANTED_TOKEN", "SSH_AUTH_SOCK"} {
		if !slices.Contains(removed, name) {
			t.Errorf("the scrub did not remove %s (removed %q)", name, removed)
		}
	}
	for _, name := range removed {
		if _, carried := r.rt.paneEnv[name]; carried {
			t.Errorf("the scrub removed %s, which the pane environment carries", name)
		}
	}
	globals := environmentOf(t, r.rt, globalTable)
	for name := range globals {
		if _, carried := r.rt.paneEnv[name]; !carried && !tmuxOwnGlobals[name] {
			t.Errorf("the global table still holds %s", name)
		}
	}
	for name, want := range r.rt.paneEnv {
		if got, there := globals[name]; !there || got != want {
			t.Errorf("the global table holds %s = %q (set %v) after the scrub, want the daemon's own value", name, got, there)
		}
	}
	if _, there := environmentOf(t, r.rt, sessionTable(session))["SSH_AUTH_SOCK"]; there {
		t.Errorf("the session table still holds SSH_AUTH_SOCK")
	}
	if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
		t.Errorf("the pane did not survive the scrub: %+v", obs)
	}
}

func TestRealTmuxScrubSetsCurrentValuesAndRemovesStaleNames(t *testing.T) {
	t.Parallel()
	const stale, current, ledger = "/opt/errands/old", "/opt/errands/now", "/opt/errands/ledger"
	r := newRig(t)
	ctx := testwait.Context(t)
	rt := r.newRuntime(func(o *Options) {
		o.Environ = []string{
			"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMUX_TMPDIR=" + r.dir,
			"ERRANDS_HOME=" + current, "ERRANDS_LEDGER=" + ledger,
		}
	})
	forked := []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMUX_TMPDIR=" + r.dir, "SHELL=" + rigShell,
		"ERRANDS_HOME=" + stale, "ERRANDS_SCRATCH=/opt/errands/scratch", "ERRANDS_TOKEN=planted",
	}
	session := rt.Socket()
	fork := exec.Command(r.tmuxPath, "-f", "/dev/null", "-L", session, "new-session", "-d", "-s", session, "sleep 300")
	fork.Env = forked
	if out, err := fork.CombinedOutput(); err != nil {
		t.Fatalf("fork a server under an older environment: %v: %s", err, out)
	}
	r.mustTmux("set-environment", "-t", session, "ERRANDS_HOME", "/opt/errands/session")

	removed, err := rt.ScrubServerEnvironment(ctx)
	if err != nil {
		t.Fatalf("ScrubServerEnvironment: %v", err)
	}

	for _, name := range []string{"ERRANDS_SCRATCH", "ERRANDS_TOKEN"} {
		if !slices.Contains(removed, name) {
			t.Errorf("the scrub did not remove %s (removed %q)", name, removed)
		}
	}
	globals := environmentOf(t, rt, globalTable)
	for name, want := range map[string]string{"ERRANDS_HOME": current, "ERRANDS_LEDGER": ledger} {
		if got := globals[name]; got != want {
			t.Errorf("the global table holds %s = %q after the scrub, want the daemon's own %q", name, got, want)
		}
	}
	for _, name := range []string{"ERRANDS_SCRATCH", "ERRANDS_TOKEN"} {
		if value, there := globals[name]; there {
			t.Errorf("the global table still holds %s = %q", name, value)
		}
	}
	if value, there := environmentOf(t, rt, sessionTable(session))["ERRANDS_HOME"]; there {
		t.Errorf("the session table still holds ERRANDS_HOME = %q, which outranks the daemon's own value", value)
	}
}

func environmentOf(t *testing.T, rt *Runtime, table envTable) map[string]string {
	t.Helper()
	contents, present, err := rt.environmentTable(testwait.Context(t), table)
	if err != nil {
		t.Fatalf("read the %s table: %v", table, err)
	}
	if !present {
		t.Fatalf("there is no %s table to read", table)
	}
	held := make(map[string]string, len(contents.entries))
	for _, entry := range contents.entries {
		held[entry.name] = entry.value
	}
	return held
}

func TestRealTmuxReconcilesAWindowWhoseReportWasLost(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-1", "LEGION-9", claim.RoleReviewer)
	base := r.rt.run
	crashed := false
	r.rt.run = func(ctx context.Context, argv []string) (result, error) {
		if crashed {
			return result{}, errors.New("the daemon crashed before it read the new-window report")
		}
		res, err := base(ctx, argv)
		if err == nil && verb(argv) == "new-window" {
			crashed = true
			return res, errors.New("the new-window report was lost")
		}
		return res, err
	}
	if _, err := r.rt.Spawn(ctx, spec); err == nil || !strings.Contains(err.Error(), "new-window report was lost") {
		t.Fatalf("Spawn after a lost report = %v, want the injected loss", err)
	}
	r.rt.run = base
	panes := func() string {
		return r.mustTmux("list-panes", "-a", "-F", "#{pane_id}\t#{window_id}\t#{@legion_owner}\t#{pane_start_command}")
	}
	testwait.Until(t, "the unrecorded worker-shim pane to mark its window", paced(costlyPace, func() (string, bool) {
		listing := panes()
		for _, line := range strings.Split(listing, "\n") {
			fields := strings.SplitN(line, "\t", 4)
			if len(fields) == 4 && fields[2] == r.rt.Socket() && strings.Contains(fields[3], "worker-shim") {
				return listing, true
			}
		}
		return listing, false
	}))
	if !strings.Contains(panes(), "sleep 3600") {
		t.Fatalf("the private server has no unmarked bootstrap pane before reconciliation:\n%s", panes())
	}
	if err := r.rt.ReconcileOrphans(ctx, nil, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	if listing := panes(); strings.Contains(listing, "worker-shim") {
		t.Fatalf("the lost-report worker pane survived reconciliation:\n%s", listing)
	} else if !strings.Contains(listing, "sleep 3600") {
		t.Fatalf("reconciliation reaped the unmarked private-server bootstrap pane too:\n%s", listing)
	}
}

func TestRealTmuxReconcileOrphans(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	live, err := r.rt.Spawn(ctx, r.spec("LEGION-4", "LEGION-4", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	session := r.rt.Socket()
	orphanPane := r.mustTmux("split-window", "-d", "-t", live.Tmux.Window, "-P", "-F", "#{pane_id}", "/bin/sh", "-c", "exec sleep 300 # legion worker-shim")
	orphanWindow := r.mustTmux("new-window", "-d", "-t", session, "-P", "-F", "#{window_id}", "/bin/sh", "-c", "exec sleep 300")
	r.mustTmux("set-option", "-w", "-t", orphanWindow, "@legion_owner", session)
	humans := r.mustTmux("new-window", "-d", "-t", session, "-P", "-F", "#{window_id}", "sleep 300")
	panes := func() string { return r.mustTmux("list-panes", "-a", "-F", "#{pane_id} #{window_id}") }

	if err := r.rt.ReconcileOrphans(ctx, nil, time.Hour); err != nil {
		t.Fatalf("ReconcileOrphans within the grace: %v", err)
	}
	if listing := panes(); !strings.Contains(listing, orphanPane+" ") || !strings.Contains(listing, orphanWindow) {
		t.Fatalf("something was reaped within the grace:\n%s", listing)
	}

	if err := r.rt.ReconcileOrphans(ctx, nil, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	listing := panes()
	if strings.Contains(listing, orphanPane+" ") {
		t.Errorf("the orphaned worker-shim pane %s survived:\n%s", orphanPane, listing)
	}
	if strings.Contains(listing, orphanWindow) {
		t.Errorf("the orphaned marked window %s survived:\n%s", orphanWindow, listing)
	}
	if !strings.Contains(listing, humans) {
		t.Errorf("the unmarked window %s was reaped:\n%s", humans, listing)
	}
	if obs := probe(t, r.rt, live); obs.Kind != runtime.Alive {
		t.Errorf("the recorded pane did not survive: %+v", obs)
	}

	restarted := r.newRuntime()
	known := []runtime.Known{{Claim: live.Claim, Locator: &live}, {Claim: "legion-t-LEGION-4-planner"}}
	if err := restarted.ReconcileOrphans(ctx, known, 0); err != nil {
		t.Fatalf("ReconcileOrphans after a restart: %v", err)
	}
	sweepCtx, stop := context.WithCancel(ctx)
	defer stop()
	observations, err := restarted.Observe(sweepCtx)
	if err != nil {
		t.Fatal(err)
	}
	if obs := awaitSweepReport(t, "the restarted daemon's sweep to report", observations); obs.Kind != runtime.Alive || obs.Locator.Incarnation != live.Incarnation {
		t.Errorf("the restarted daemon's sweep reported %+v, want the known pane alive", obs)
	}
}

func TestRealTmuxObserveReportsGoneOnce(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	loc, err := r.rt.Spawn(ctx, r.spec("LEGION-6", "LEGION-6", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	observations, err := r.rt.Observe(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if obs := awaitSweepReport(t, "the first sweep's report", observations); obs.Kind != runtime.Alive {
		t.Fatalf("first sweep = %+v, want alive", obs)
	}
	r.mustTmux("kill-pane", "-t", loc.Tmux.Pane)
	var last runtime.Observation
	for final := false; !final; {
		last = r.nextSweep(t, fmt.Sprintf("the sweep to report the killed pane gone (last report: %+v)", last), observations)
		final = last.Kind == runtime.Gone || last.Kind == runtime.NotRecordedProcess
	}
	testwait.Eventually(t, "the sweep to let the killed pane go after its final verdict", func() bool {
		for _, entry := range r.rt.trackedProcesses() {
			if entry.locator.Incarnation == loc.Incarnation {
				return false
			}
		}
		return true
	})
}

func TestRealTmuxNeverKillsAPaneThatIsNotTheRecordedProcess(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	live, err := r.rt.Spawn(ctx, r.spec("LEGION-7", "LEGION-7", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	inc, err := parseIncarnation(live.Incarnation)
	if err != nil {
		t.Fatal(err)
	}
	liveConn := r.stream.await(t, live.Claim)
	bystander := strings.Fields(r.mustTmux("new-window", "-d", "-t", r.rt.Socket(), "-P", "-F", "#{window_id} #{pane_id} #{pane_pid}", "exec sleep 300"))
	bystanderPid, _ := strconv.Atoi(bystander[2])
	bystanderTicks, alive, err := r.rt.startTicks(bystanderPid)
	if err != nil || !alive {
		t.Fatalf("read the bystander's start ticks: %v", err)
	}
	stale := func(window, pane string, pid int, ticks uint64) runtime.Locator {
		return runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       "legion-t-LEGION-7-architect",
			Incarnation: incarnation{pid: pid, ticks: ticks}.String(),
			Tmux:        &runtime.TmuxLocator{Window: window, Pane: pane},
		}
	}
	for _, tc := range []struct {
		name   string
		loc    runtime.Locator
		detail string
	}{
		{
			name:   "another pid in the pane",
			loc:    stale(live.Tmux.Window, live.Tmux.Pane, inc.pid+100000, inc.ticks),
			detail: fmt.Sprintf("pane %s now runs pid %d (recorded pid %d start %d)", live.Tmux.Pane, inc.pid, inc.pid+100000, inc.ticks),
		},
		{
			name:   "the same pid started at another moment",
			loc:    stale(live.Tmux.Window, live.Tmux.Pane, inc.pid, inc.ticks+1),
			detail: fmt.Sprintf("pane %s runs pid %d started at %d (recorded pid %d start %d)", live.Tmux.Pane, inc.pid, inc.ticks, inc.pid, inc.ticks+1),
		},
		{
			name:   "a process that is not OMP",
			loc:    stale(bystander[0], bystander[1], bystanderPid, bystanderTicks),
			detail: fmt.Sprintf("pane %s pid %d is not running OMP (recorded pid %d start %d)", bystander[1], bystanderPid, bystanderPid, bystanderTicks),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs := probe(t, r.rt, tc.loc)
			if obs.Kind != runtime.NotRecordedProcess || obs.Detail != tc.detail {
				t.Errorf("Probe = %+v, want not_recorded_process: %s", obs, tc.detail)
			}
			before := len(r.recorded())
			if err := r.rt.Stop(ctx, tc.loc); err != nil {
				t.Errorf("Stop: %v", err)
			}
			if err := r.rt.Release(ctx, runtime.Known{Claim: tc.loc.Claim, Locator: &tc.loc}); err != nil {
				t.Errorf("Release: %v", err)
			}
			if hasKillPane(r.recorded()[before:]) {
				t.Errorf("a suspend or release killed a pane that is not the recorded process")
			}
		})
	}
	if sent := liveConn.shutdowns.Load(); sent != 0 {
		t.Errorf("the live agent's connection carried %d shutdown frames: a stale locator reached the claim's live agent", sent)
	}
	if obs := probe(t, r.rt, live); obs.Kind != runtime.Alive {
		t.Errorf("the live agent did not survive: %+v", obs)
	}
	if panes := r.mustTmux("list-panes", "-a", "-F", "#{pane_id}"); !strings.Contains(panes, bystander[1]) {
		t.Errorf("the bystander's pane %s was killed:\n%s", bystander[1], panes)
	}
}

func TestRealTmuxVerifiesAPaneByItsConfiguredHarnessesMarkers(t *testing.T) {
	t.Parallel()
	claude := standinClaudeLauncher(t)
	r := newRig(t, func(o *Options) { o.Launchers[runtime.BackendClaude] = claude })
	ctx := testwait.Context(t)
	spec := r.spec("LEGION-2", "LEGION-2", claim.RoleImplementer)
	spec.Backend = runtime.BackendClaude
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	pid := panePid(t, loc)
	argv := testwait.Until(t, "pane process "+strconv.Itoa(pid)+" to exec the shim", paced(costlyPace, func() ([]string, bool) {
		argv := procCmdline(pid)
		return argv, len(argv) > 0 && filepath.Base(argv[0]) == "legion"
	}))
	if len(argv) < 2 || argv[1] != "worker-shim" || !slices.Contains(argv, "claude-bridge") {
		t.Fatalf("the pane's root process is %q, want the shim it exec'd running the bridge", argv)
	}
	if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
		t.Fatalf("Probe with both launchers = %+v, want alive", obs)
	}
	env := procEnviron(t, standinClaudePID(t, pid, r.workspace(spec.Issue), spec))
	secrets := filepath.Join(r.stateDir, "secrets")
	for name, want := range map[string]string{
		"PATH":                 filepath.Join(r.stateDir, "bin") + ":/legion-test-path-marker:" + os.Getenv("PATH"),
		"GH_CONFIG_DIR":        filepath.Join(secrets, string(spec.Claim)+"-gh", "acme"),
		"LEGION_GH_OWNERS_DIR": filepath.Join(secrets, string(spec.Claim)+"-gh"),
		"LEGION_GH_PATH":       fakeGH,
		"GH_TOKEN":             "",
		"GITHUB_TOKEN":         "",
		"GH_HOST":              "",
		"CLAUDE_CONFIG_DIR":    ClaudeConfigDir(r.stateDir, spec.Claim),
	} {
		if got, ok := env[name]; !ok || got != want {
			t.Errorf("Claude Code's %s = %q (set %v), want %q", name, got, ok, want)
		}
	}
	if hosts, err := os.ReadFile(filepath.Join(env["GH_CONFIG_DIR"], ghconfig.HostsFile)); err != nil {
		t.Errorf("the Claude Code pane's hosts.yml: %v", err)
	} else if token, err := ghconfig.TokenFromHosts(hosts); err != nil || token != staticOwnerToken(spec.Role, "acme") {
		t.Errorf("the Claude Code pane's hosts.yml holds %q (%v), want %q", token, err, staticOwnerToken(spec.Role, "acme"))
	}
	claudeOnly := r.newRuntime(func(o *Options) { o.Launchers = map[runtime.Backend]Launcher{runtime.BackendClaude: claude} })
	if obs := probe(t, claudeOnly, loc); obs.Kind != runtime.Alive {
		t.Fatalf("Probe with Claude Code's launcher alone = %+v, want alive", obs)
	}
	unmarked := r.newRuntime(func(o *Options) {
		o.Launchers = map[runtime.Backend]Launcher{runtime.BackendOmp: markedLauncher("no-such-harness")}
	})
	inc, err := parseIncarnation(loc.Incarnation)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("pane %s pid %d is not running OMP (recorded pid %d start %d)", loc.Tmux.Pane, pid, pid, inc.ticks)
	if obs := probe(t, unmarked, loc); obs.Kind != runtime.NotRecordedProcess || obs.Detail != want {
		t.Errorf("Probe by a runtime whose launcher's marker the pane does not hold = %+v, want not_recorded_process: %s", obs, want)
	}
}

type markedLauncher string

func (m markedLauncher) Launch(runtime.SpawnSpec, Host, string) (string, []string, error) {
	return "", nil, errors.New("markedLauncher launches nothing")
}

func (m markedLauncher) Marker() string { return string(m) }

func (m markedLauncher) SessionsDir(runtime.SpawnSpec, Host, map[string]string, string) (string, error) {
	return "", errors.New("markedLauncher keeps no sessions")
}

func TestRealTmuxProviderKeysReachOMPAndNothingElse(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	bin := t.TempDir()
	stub := "#!/bin/sh\ncase \"$2:$3\" in\n" +
		"  LEGION_TEST_PROVIDER_SECRET:--no-request) echo '{\"key\":\"LEGION_TEST_PROVIDER_SECRET\",\"tier\":\"agent\"}' ;;\n" +
		"  LEGION_TEST_PROVIDER_SECRET:--value) echo 'stub-provider-value' ;;\n" +
		"  *) exit 9 ;;\nesac\n"
	if err := testexec.WriteFile(filepath.Join(bin, "secrets"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	ageIdentity := filepath.Join(t.TempDir(), "keys.txt")
	daemonEnviron := append(slices.Clone(r.environ),
		"PATH="+bin+":"+os.Getenv("PATH"),
		"SOPS_AGE_KEY_FILE="+ageIdentity,
		"SECRETSD_CONFIG=/home/legion/.config/secretsd/config.toml",
	)
	dir, err := config.MaterializeProviderKeys([]config.ProviderKey{{Env: "LEGION_TEST_PROVIDER_ENV", Secret: "LEGION_TEST_PROVIDER_SECRET"}}, r.stateDir, daemonEnviron,
		paneuser.Modes{}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("MaterializeProviderKeys: %v", err)
	}
	r.environ = append(r.environ, "SOPS_AGE_KEY_FILE="+ageIdentity, "SECRETSD_CONFIG=/home/legion/.config/secretsd/config.toml")
	rt := r.newRuntime(func(o *Options) { o.ProviderEnvDir = dir })
	spec := r.spec("LEGION-8", "LEGION-8", claim.RoleArchitect)

	loc, err := rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	r.daemon.awaitReady(t, spec.BootToken)
	shim := descendant(t, panePid(t, loc), "legion")
	omp := descendant(t, shim, "omp")

	ompEnv, shimEnv := procEnviron(t, omp), procEnviron(t, shim)
	if ompEnv["LEGION_TEST_PROVIDER_ENV"] != "stub-provider-value" {
		t.Errorf("OMP's LEGION_TEST_PROVIDER_ENV has %d bytes, want the resolved value", len(ompEnv["LEGION_TEST_PROVIDER_ENV"]))
	}
	if _, ok := ompEnv["LEGION_TEST_PROVIDER_SECRET"]; ok {
		t.Errorf("OMP's environment carries the secretsd key's name; it must carry the variable OMP reads")
	}
	if _, ok := shimEnv["LEGION_TEST_PROVIDER_ENV"]; ok {
		t.Errorf("the shim's own environment carries the provider key; only OMP's may")
	}
	for _, env := range []map[string]string{ompEnv, shimEnv} {
		for _, name := range []string{"SOPS_AGE_KEY_FILE", "SOPS_AGE_KEY"} {
			if _, ok := env[name]; ok {
				t.Errorf("a pane process carries %s", name)
			}
		}
		for name, value := range env {
			if value == ageIdentity {
				t.Errorf("a pane process's %s names the daemon's age identity", name)
			}
		}
	}
	if _, carried := ompEnv["SECRETSD_CONFIG"]; !carried {
		t.Errorf("OMP's environment carries no SECRETSD_CONFIG, which it inherits from the daemon as any variable of the operator's own")
	}
	providerNeedle := "--provider-env-dir " + shellprefix.Word(dir) + " --"
	flagged := false
	for _, argv := range r.recorded() {
		for _, word := range argv {
			if strings.Contains(word, providerNeedle) {
				flagged = true
			}
			if strings.Contains(word, "stub-provider-value") {
				t.Errorf("a provider key's value reached tmux's argv")
			}
		}
	}
	if !flagged {
		t.Errorf("no pane command carried --provider-env-dir %s", dir)
	}
}

func TestRealTmuxOMPGetsTheConfiguredDispatchURLAndTokenFile(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	token := "dispatch-" + randomHex(t, 8)
	r := newRig(t, func(o *Options) {
		file, err := runtime.WriteDispatchTokenFile(o.StateDir, token, paneuser.Modes{})
		if err != nil {
			t.Fatalf("WriteDispatchTokenFile: %v", err)
		}
		o.DispatchURL = "http://127.0.0.1:18766"
		o.DispatchTokenFile = file
	})
	spec := r.spec("LEGION-9", "LEGION-9", claim.RoleArchitect)

	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	r.daemon.awaitReady(t, spec.BootToken)
	env := procEnviron(t, descendant(t, panePid(t, loc), "omp"))
	wantFile := filepath.Join(r.stateDir, "secrets", "dispatch-token")
	if env["DISPATCH_URL"] != "http://127.0.0.1:18766" {
		t.Errorf("OMP's DISPATCH_URL = %q, want the configured Dispatch URL", env["DISPATCH_URL"])
	}
	if env["DISPATCH_TOKEN_FILE"] != wantFile {
		t.Errorf("OMP's DISPATCH_TOKEN_FILE = %q, want %q", env["DISPATCH_TOKEN_FILE"], wantFile)
	}
	if _, ok := env["DISPATCH_TOKEN"]; ok {
		t.Errorf("OMP's environment carries DISPATCH_TOKEN; the token must stay in its file")
	}
	if info, err := os.Stat(wantFile); err != nil {
		t.Errorf("Dispatch token file: %v", err)
	} else if info.Mode().Perm() != 0o600 {
		t.Errorf("Dispatch token file mode %v, want 0600", info.Mode().Perm())
	}
	if got, _ := os.ReadFile(wantFile); string(got) != token {
		t.Errorf("Dispatch token file holds the wrong value")
	}
	for _, argv := range r.recorded() {
		for _, word := range argv {
			if strings.Contains(word, token) {
				t.Errorf("the Dispatch token reached tmux's argv")
			}
		}
	}
}

func TestRealTmuxPaneResolvesThisDaemonsLegionCLI(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	realGH := filepath.Join(t.TempDir(), "gh")
	help, err := filepath.Abs(filepath.Join("..", "..", "..", "cmd", "legion", "testdata", "gh-help"))
	if err != nil {
		t.Fatal(err)
	}
	stub := "#!/bin/sh\nfor last; do :; done\n" +
		"if [ \"$last\" = --help ]; then\n" +
		"  path=$(printf '%s ' \"$@\" | sed -e 's/--help $//' -e 's/ $//' -e 's/ /_/g')\n" +
		"  exec cat " + shellprefix.Literal(help) + "/\"${path:-gh}\".txt\nfi\n" +
		"case \" $* \" in\n\\ api\\ --hostname\\ github.com\\ *\\ --jq\\ .visibility\\ )\n  echo public\n  exit 0;;\nesac\n" +
		"printf 'real gh %s\\n' \"$LEGION_GH_ROUTED_DIR\"\n"
	if err := testexec.WriteFile(realGH, []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if found, err := exec.LookPath(leakguardtest.CheckName); err == nil {
		t.Fatalf("this machine carries %s at %s, on the PATH the daemon is given: the daemon would resolve that one before the pointer file", leakguardtest.CheckName, found)
	}
	data := filepath.Join(t.TempDir(), ".local", "share", "public-leak-check")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	check := leakguardtest.Write(t, data, leakguardtest.Passes)
	config := t.TempDir()
	if err := os.MkdirAll(filepath.Join(config, "public-leak-check"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(config, "public-leak-check", "path"), []byte(check+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	decoy := t.TempDir()
	for _, name := range []string{"legion", "gh"} {
		if err := testexec.WriteFile(filepath.Join(decoy, name), []byte("#!/bin/sh\necho decoy-"+name+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	r := newRig(t, func(o *Options) {
		o.GH = realGH
		o.Environ = append(slices.Clone(o.Environ), leakguard.CheckVar+"=", "XDG_CONFIG_HOME="+config)
		o.PaneEnv = map[string]string{"PATH": rigPaneEnvPath(o.StateDir, decoy)}
	})
	if err := workerbin.Install(r.stateDir, r.legion, os.Getenv("PATH"), paneuser.Modes{}); err != nil {
		t.Fatalf("workerbin.Install: %v", err)
	}
	spec := r.spec("LEGION-10", "LEGION-10", claim.RoleArchitect)
	wantPath := filepath.Join(r.stateDir, "bin") + ":" + decoy + ":" + os.Getenv("PATH")

	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	r.daemon.awaitReady(t, spec.BootToken)
	env := procEnviron(t, descendant(t, panePid(t, loc), "omp"))
	bin := filepath.Join(r.stateDir, "bin")
	launcher := filepath.Join(bin, "legion")
	if env["PATH"] != wantPath {
		t.Fatalf("OMP's PATH = %q, want %q", env["PATH"], wantPath)
	}
	if env[leakguard.CheckVar] != check {
		t.Fatalf("the pane's %s = %q, want the check the daemon resolved through its pointer file, %q", leakguard.CheckVar, env[leakguard.CheckVar], check)
	}
	shellEnv := make([]string, 0, 6)
	for _, name := range []string{"PATH", "HOME", "GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR", "LEGION_GH_PATH", "PUBLIC_LEAK_CHECK"} {
		shellEnv = append(shellEnv, name+"="+env[name])
	}
	out := paneShell(t, "legion and gh in the pane environment", t.TempDir(),
		"command -v legion; legion version; command -v gh; gh api repos/sjawhar/legion-smoke --jq .full_name; gh pr list", shellEnv)
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	root := runtime.GHConfigDir(r.stateDir, spec.Claim)
	if len(lines) != 5 || lines[0] != launcher || !strings.HasPrefix(lines[1], "legion ") || lines[2] != filepath.Join(bin, "gh") ||
		lines[3] != "real gh "+filepath.Join(root, "sjawhar") || lines[4] != "real gh "+filepath.Join(root, "acme") {
		t.Fatalf("pane legion and gh = %q, want the launcher %s printing the Go daemon's version, then the gh wrapper running the real gh in sjawhar's directory and then acme's", out, launcher)
	}
	if info, err := os.Stat(launcher); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("launcher stat = %v, %v; want mode 0700", info, err)
	}
	if _, err := os.Stat(filepath.Join(r.stateDir, "worker-bin")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the state directory holds a worker-bin (%v), want the launcher directory alone", err)
	}
}

func TestRealTmuxAPanesGitWrapperTrailsACommit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	requireTmux(t)
	git := fixturegit.CompiledGit(t)
	r := newRig(t, func(o *Options) {
		o.PaneEnv = map[string]string{"PATH": rigPaneEnvPath(o.StateDir, filepath.Dir(git))}
	})
	spec := r.spec("LEGION-11", "LEGION-11", claim.RoleArchitect)
	wantPath := filepath.Join(r.stateDir, "bin") + ":" + filepath.Dir(git) + ":" + os.Getenv("PATH")
	if err := workerbin.Install(r.stateDir, r.legion, wantPath, paneuser.Modes{}); err != nil {
		t.Fatalf("workerbin.Install: %v", err)
	}
	loc, err := r.rt.Spawn(ctx, spec)
	if err != nil {
		t.Fatalf("Spawn: %v", err)
	}
	r.daemon.awaitReady(t, spec.BootToken)
	env := procEnviron(t, descendant(t, panePid(t, loc), "omp"))
	bin := filepath.Join(r.stateDir, "bin")
	if env["PATH"] != wantPath || env["LEGION_ROLE"] != "architect" {
		t.Fatalf("OMP's PATH = %q and LEGION_ROLE = %q, want %q and architect", env["PATH"], env["LEGION_ROLE"], wantPath)
	}
	repo := filepath.Join(t.TempDir(), "repo")
	fixturegit.Isolated(t, t.TempDir()).Run(t.TempDir(), append([]string{git}, fixturegit.InitWorkTree(repo, "")[1:]...)...)
	session := "tmux-pane-" + randomHex(t, 4)
	shellEnv := make([]string, 0, 10)
	for _, name := range []string{"PATH", "HOME", "XDG_CONFIG_HOME", "LEGION_ROLE"} {
		shellEnv = append(shellEnv, name+"="+env[name])
	}
	shellEnv = append(shellEnv, "DISPATCH_HOST=omp", "DISPATCH_SESSION_ID="+session,
		"GIT_AUTHOR_NAME=Pane test", "GIT_AUTHOR_EMAIL=pane-test@example.invalid",
		"GIT_COMMITTER_NAME=Pane test", "GIT_COMMITTER_EMAIL=pane-test@example.invalid")
	out := paneShell(t, "git in the pane environment", repo, "command -v git && git commit --allow-empty -q -m pane && git log -1 --format=%B", shellEnv)
	got := strings.Split(strings.TrimRight(string(out), "\n"), "\n")
	want := []string{filepath.Join(bin, "git"), "pane", "", "Omp-Session: " + session, "Legion-Role: architect"}
	if !slices.Equal(got, want) {
		t.Fatalf("the pane's git and its commit = %q, want %q", got, want)
	}
}

func TestRealTmuxReviewerReadsTheRecordedDiffWithoutInterveningHistory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	r := newRig(t)
	git := fixturegit.CompiledGit(t)
	run := fixturegit.Isolated(t, t.TempDir())
	repo := ghrepo.MustParse("acme/widgets")
	control, err := workspace.Location(r.stateDir, repo, "LEGION-21")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(control.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	init := fixturegit.InitWorkTree("", "main")
	run.Run(control.Clone, append([]string{git}, init[1:]...)...)
	commit := func(body string) string {
		t.Helper()
		if err := os.WriteFile(filepath.Join(control.Clone, "notes.txt"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		run.Run(control.Clone, git, "add", "notes.txt")
		run.Run(control.Clone, git, "commit", "-qm", body)
		return run.Run(control.Clone, git, "rev-parse", "HEAD")
	}
	ancestor := commit("root\n")
	base := commit("target\n")
	run.Run(control.Clone, git, "checkout", "--quiet", "--detach", ancestor)
	middle := commit("middle\n")
	head := commit("reviewed\n")
	want := run.Out(control.Clone, git, "diff", "--full-index", "--no-renames", ancestor, head)
	if !strings.Contains(want, "\n-root\n+reviewed\n") {
		t.Fatalf("stock Git did not read the expected full comparison: %s", want)
	}
	treatment, err := workspace.Location(r.stateDir, repo, "LEGION-22")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{control.Dir, treatment.Dir} {
		run.Run(control.Clone, git, "worktree", "add", "--quiet", "--detach", dir, head)
	}
	if err := os.Remove(filepath.Join(control.Clone, ".git", "objects", middle[:2], middle[2:])); err != nil {
		t.Fatal(err)
	}
	if _, err := run.Try(control.Clone, git, "merge-base", base, head); err == nil {
		t.Fatal("stock Git could still traverse the intervening commit")
	}
	agent := filepath.Join(r.dir, "review-proof")
	if err := testexec.WriteFile(agent, []byte(`#!/bin/sh
proof=`+shellprefix.Literal(r.dir)+`/"$LEGION_ISSUE"
mkdir "$proof" || exit 1
pwd > "$proof/cwd"
evidence=`+shellprefix.Literal(r.legion)+`
"$evidence" review-read file --base notes.txt > "$proof/base" || exit 2
"$evidence" review-read file notes.txt > "$proof/head" || exit 3
"$evidence" review-read diff > "$proof/patch" 2> "$proof/diagnostic"
printf '%s\n' "$?" > "$proof/status"
exec `+shellprefix.Literal(r.omp)+` "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int64
	origin := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		http.NotFound(w, r)
	}))
	t.Cleanup(origin.Close)
	originCA := filepath.Join(t.TempDir(), "origin-ca.pem")
	if err := os.WriteFile(originCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	r.rt = r.newRuntime(func(o *Options) {
		o.Launchers = ompOnly(shellprefix.Word(agent))
		o.Environ = slices.DeleteFunc(slices.Clone(o.Environ), func(entry string) bool {
			return strings.HasPrefix(entry, "GIT_SSL_CAINFO=")
		})
	})
	for _, tc := range []struct{ issue, dir, proof, status string }{
		{issue: "LEGION-21", dir: control.Dir, status: "1"},
		{issue: "LEGION-22", dir: treatment.Dir, status: "0",
			proof: fmt.Sprintf(`{"repository":"acme/widgets","repository_id":47,"pull_request":9,"base":%q,"head":%q,"merge_base":%q,"state":"proved"}`, base, head, ancestor)},
	} {
		spec := r.spec(tc.issue, tc.issue, claim.RoleReviewer)
		spec.Repository, spec.DefaultBranch = repo, "main"
		spec.Env[workspace.ReviewBaseEnv], spec.Env[workspace.ReviewHeadEnv] = base, head
		spec.Env[workspace.ReviewGitExecEnv] = git
		spec.Env[workspace.GitBaseURLVariable], spec.Env[workspace.GitOriginCAFileVariable] = origin.URL, originCA
		spec.Env["NO_PROXY"], spec.Env["no_proxy"] = "127.0.0.1", "127.0.0.1"
		if tc.proof != "" {
			spec.Env[workspace.ReviewComparisonEnv] = tc.proof
		}
		requestsBefore := asked.Load()
		if _, err := r.rt.Spawn(ctx, spec); err != nil {
			t.Fatal(err)
		}
		r.daemon.awaitReady(t, spec.BootToken)
		read := func(name string) string {
			t.Helper()
			body, err := os.ReadFile(filepath.Join(r.dir, tc.issue, name))
			if err != nil {
				t.Fatal(err)
			}
			return string(body)
		}
		patch, diagnostic := read("patch"), read("diagnostic")
		if cwd, status := strings.TrimSpace(read("cwd")), strings.TrimSpace(read("status")); cwd != tc.dir || status != tc.status ||
			read("base") != "target\n" || read("head") != "reviewed\n" {
			t.Fatalf("%s: cwd=%q status=%q patch=%q diagnostic=%q", tc.issue, cwd, status, patch, diagnostic)
		}
		requests := asked.Load() - requestsBefore
		if tc.proof == "" {
			if patch != "" || !strings.Contains(diagnostic, "incomplete review ancestry") || requests != 2 {
				t.Fatalf("legacy control wrote %q and diagnostic %q after %d requests to the origin, want 2 requests", patch, diagnostic, requests)
			}
		} else if patch != want || strings.Contains(diagnostic, "merge-base took") || requests != 0 {
			t.Fatalf("recorded comparison wrote %q and diagnostic %q after %d requests to the origin, want %q without an ancestry walk or requests", patch, diagnostic, requests, want)
		}
	}
}

func paneShell(t *testing.T, what, dir, script string, env []string) []byte {
	t.Helper()
	ctx := testwait.Context(t)
	shell := exec.CommandContext(ctx, "/bin/sh", "-c", script)
	shell.Dir, shell.Env = dir, env
	shell.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	shell.Cancel = func() error { return syscall.Kill(-shell.Process.Pid, syscall.SIGKILL) }
	shell.WaitDelay = 5 * time.Second
	started := time.Now()
	out, err := shell.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("%s did not return within %s, its testwait bound, and its process group was killed: `%s` in %s printed %q", what, time.Since(started).Round(time.Millisecond), script, dir, out)
	}
	if err != nil {
		t.Fatalf("%s: %v: %s", what, err, out)
	}
	return out
}

func TestRealTmuxAReleasedClaimsPaneIsTheSweeps(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	worker, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-5", claim.RoleTester))
	if err != nil {
		t.Fatalf("Spawn worker: %v", err)
	}
	root, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-3", claim.RoleArchitect))
	if err != nil {
		t.Fatalf("Spawn root: %v", err)
	}
	launching, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-6", claim.RolePlanner))
	if err != nil {
		t.Fatalf("Spawn launching: %v", err)
	}
	run := r.rt.run
	r.rt.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "list-panes" && slices.Contains(argv, "-t") {
			return result{}, errors.New("tmux list-panes: server not answering")
		}
		return run(ctx, argv)
	}
	if err := r.rt.Release(ctx, runtime.Known{Claim: worker.Claim, Locator: &worker}); err == nil {
		t.Fatal("the worker's release succeeded with no pane lookup")
	}
	if err := r.rt.Stop(ctx, root); err == nil {
		t.Fatal("the root's suspend succeeded with no pane lookup")
	}
	r.rt.run = run
	if err := r.rt.Release(ctx, runtime.Known{Claim: root.Claim}); err != nil {
		t.Fatalf("Release of the suspended root: %v", err)
	}
	for _, loc := range []runtime.Locator{worker, root} {
		if obs := probe(t, r.rt, loc); obs.Kind != runtime.Alive {
			t.Fatalf("%s's pane is not running before the sweep: %+v", loc.Claim, obs)
		}
	}
	if err := r.rt.ReconcileOrphans(ctx, []runtime.Known{{Claim: launching.Claim}}, 0); err != nil {
		t.Fatalf("ReconcileOrphans: %v", err)
	}
	for _, loc := range []runtime.Locator{worker, root} {
		if obs := probe(t, r.rt, loc); obs.Kind != runtime.Gone {
			t.Errorf("%s's pane survived the sweep after its claim was released: %+v", loc.Claim, obs)
		}
	}
	if obs := probe(t, r.rt, launching); obs.Kind != runtime.Alive {
		t.Errorf("the in-flight launch's pane did not survive the sweep: %+v", obs)
	}
}

func TestRealTmuxAPaneAStaleSweepAdoptedIsReapedByTheNextSweep(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	worker, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-5", claim.RoleTester))
	if err != nil {
		t.Fatalf("Spawn worker: %v", err)
	}
	kept, err := r.rt.Spawn(ctx, r.spec("LEGION-3", "LEGION-6", claim.RoleReviewer))
	if err != nil {
		t.Fatalf("Spawn kept: %v", err)
	}
	staleKnown := []runtime.Known{{Claim: worker.Claim, Locator: &worker}, {Claim: kept.Claim, Locator: &kept}}
	run := r.rt.run
	r.rt.run = func(ctx context.Context, argv []string) (result, error) {
		if verb(argv) == "list-panes" && slices.Contains(argv, "-t") {
			return result{}, errors.New("tmux list-panes: server not answering")
		}
		return run(ctx, argv)
	}
	for _, loc := range []runtime.Locator{worker, kept} {
		if err := r.rt.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err == nil {
			t.Fatalf("%s's release succeeded with no pane lookup", loc.Claim)
		}
	}
	r.rt.run = run
	if err := r.rt.ReconcileOrphans(ctx, staleKnown, 0); err != nil {
		t.Fatalf("the sweep that read the claims before the releases: %v", err)
	}
	if err := r.rt.ReconcileOrphans(ctx, []runtime.Known{{Claim: kept.Claim, Locator: &kept}}, 0); err != nil {
		t.Fatalf("the next sweep: %v", err)
	}
	if obs := probe(t, r.rt, worker); obs.Kind != runtime.Gone {
		t.Errorf("the released pane survived the first sweep that no longer names its claim: %+v", obs)
	}
	if obs := probe(t, r.rt, kept); obs.Kind != runtime.Alive {
		t.Errorf("the pane of a claim the sweep still names did not survive: %+v", obs)
	}
}
