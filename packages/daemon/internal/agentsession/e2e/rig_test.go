package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var binaries = map[string]struct{ env, pkg string }{
	"legion-harness":  {"LEGION_HARNESS_E2E_HARNESS", "github.com/sjawhar/legion/daemon/cmd/legion-harness"},
	"legion-toolwrap": {"LEGION_HARNESS_E2E_TOOLWRAP", "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap"},
	"mockmodel":       {"LEGION_HARNESS_E2E_MOCKMODEL", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/mockmodel"},
	"historyfixture":  {"LEGION_HARNESS_E2E_HISTORYFIXTURE", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/historyfixture"},
	"hookfixture":     {"LEGION_HARNESS_E2E_HOOKFIXTURE", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/hookfixture"},
	"mcptestserver":   {"LEGION_HARNESS_E2E_MCPSERVER", "github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient/testserver/mcptestserver"},
}

var builds struct {
	mu    sync.Mutex
	dir   string
	paths map[string]string
}

func TestMain(m *testing.M) {
	code := testwait.Run(m)
	if builds.dir != "" {
		if err := os.RemoveAll(builds.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove the built binaries:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

func binary(t *testing.T, name string) string {
	t.Helper()
	b := binaries[name]
	if path := os.Getenv(b.env); path != "" {
		if !filepath.IsAbs(path) {
			path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
		}
		return path
	}
	builds.mu.Lock()
	defer builds.mu.Unlock()
	if path, ok := builds.paths[name]; ok {
		return path
	}
	initBuildDir(t)
	path := filepath.Join(builds.dir, name)
	cmd := exec.Command("go", "build", "-o", path, b.pkg)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", b.pkg, err, out)
	}
	builds.paths[name] = path
	return path
}

func initBuildDir(t *testing.T) {
	t.Helper()
	if builds.dir == "" {
		dir, err := os.MkdirTemp("", "harness-e2e-bin-")
		if err != nil {
			t.Fatal(err)
		}
		builds.dir, builds.paths = dir, map[string]string{}
	}
}

type mode string

const (
	together mode = "run"
	apart    mode = "split"
)

var modes = []mode{together, apart}

func forEachMode(t *testing.T, test func(t *testing.T, m mode)) {
	for _, m := range modes {
		t.Run(string(m), func(t *testing.T) {
			t.Parallel()
			test(t, m)
		})
	}
}

const (
	lease = 3 * time.Second
	renew = 500 * time.Millisecond
	stop  = 2 * time.Second
)

const executorID = "e2e"

const rigOwnerActor = "person:e2e-owner@example.com"

type rig struct {
	t            *testing.T
	ctx          context.Context
	mode         mode
	dir          string
	dsn, dsnFile string
	dbRead       *atomic.Int64
	proxyDSNFile string
	log          *sessionlog.PG

	model             *mockModel
	modelsFile        string
	agentsDir         string
	recordDir         string
	extraRecordDirs   []string
	outputDir         string
	workDir           string
	toolUser          string
	gatewayAddr       string
	executorAddr      string
	executorTokenFile string
	gatewayArgs       []string
	driverArgs        []string
	harnessConfig     string
	driverToolUser    string
	debugExecutor     bool
	callerTokens      map[string]string
	denyReadSetup     bool
	noAutoCompaction  bool
	idlePressure      bool
	budget            time.Duration

	mu       sync.Mutex
	procs    map[string]*proc
	allProcs []*proc
	started  int
	sessions []uuid.UUID
	planned  float64
}

const rigTeardown = 3 * time.Second

const (
	rigTermGrace   = 1500 * time.Millisecond
	rigReapLimit   = 2 * time.Second
	rigCleanupTime = 2500 * time.Millisecond
	rigLogReadTime = 500 * time.Millisecond
)

type rigOptions struct {
	memoryTest    bool
	memorySpan    time.Duration
	untilTeardown bool
	idlePressure  bool
	wrapModel     func(string) string
	restrictReads bool
	scenario      func(*rig) string
}

func newRig(t *testing.T, m mode) *rig {
	t.Helper()
	return newConfiguredRig(t, m, rigOptions{})
}

func newRigWithScenario(t *testing.T, m mode, scenario string) *rig {
	t.Helper()
	return newConfiguredRig(t, m, rigOptions{scenario: func(*rig) string {
		return filepath.Join("testdata", scenario)
	}})
}

func newConfiguredRig(t *testing.T, m mode, opts rigOptions) *rig {
	t.Helper()
	var ctx context.Context
	if opts.memoryTest || opts.untilTeardown {
		span := opts.memorySpan
		if span == 0 {
			span = 5 * time.Minute
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), testwait.Bounded(t, span, rigTeardown))
		t.Cleanup(cancel)
	} else {
		ctx = testwait.Context(t)
	}
	r := &rig{t: t, ctx: ctx, mode: m, idlePressure: opts.idlePressure, dir: t.TempDir(), procs: map[string]*proc{}}
	if opts.restrictReads {
		r.dsn = ownedRigDatabase(t, r.ctx)
	} else {
		r.dsn = testdb.PlainDatabase(t, "harness_e2e")
	}
	r.dsnFile = r.file("dsn", r.dsn+"\n")
	proxyDSN, dbRead := testdb.Counted(t, r.dsn)
	r.dbRead = dbRead
	r.proxyDSNFile = r.file("proxy-dsn", proxyDSN+"\n")
	if out, err := exec.CommandContext(r.ctx, binary(t, "legion-harness"), "migrate", "--postgres-dsn-file", r.dsnFile).CombinedOutput(); err != nil {
		t.Fatalf("legion-harness migrate: %v\n%s", err, out)
	}
	log, err := sessionlog.Open(r.ctx, r.dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	r.log = log
	var scenarioPath string
	if opts.scenario != nil {
		scenarioPath = opts.scenario(r)
	}
	r.recordDir, err = os.MkdirTemp("/dev/shm", "legion-e2e-")
	if err != nil {
		t.Fatalf("make tmpfs record directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(r.recordDir); err != nil {
			t.Errorf("remove tmpfs record directory: %v", err)
		}
	})
	// Register last even on setup failure, so the processes stop before their services.
	defer t.Cleanup(r.stopAll)
	r.model = r.startMockModel(scenarioPath, !opts.memoryTest)
	modelURL, modelSpec := r.model.url, "vision: true"
	if opts.wrapModel != nil {
		modelURL = opts.wrapModel(modelURL)
		modelSpec += ", context_window: 100000000"
		r.noAutoCompaction = true
	}
	token := r.file("model-token", "e2e\n")
	r.modelsFile = r.file("models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
    models:
      mock-model: {%s}
      provider-count: {vision: true}
      plain: {vision: false}
      tight-plain: {vision: false, context_window: 600}
      limited: {vision: true, image_limit: 1}
      small-window: {context_window: 1024}
      large-window: {vision: true, context_window: 8192}
      tool-narrow: {vision: false, context_window: 300}
      tool-compaction: {vision: true, context_window: 2400}
      image-window: {vision: true, context_window: 500}
  azure:
    api: azure-anthropic
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
    models:
      claude-byte-budget: {vision: true}
roles:
  default: [mock/mock-model]
`, modelURL, token, modelSpec, r.model.url, token))
	r.agentsDir = r.mkdir("agents")
	r.file("agents/worker.md", "---\nname: worker\ndescription: The end-to-end tests' agent.\nmodel: mock/mock-model\n---\nYou are the harness's end-to-end test agent. Do what the mock model's scenario says.\n")
	r.outputDir = r.mkdir("output")
	r.workDir = r.mkdir("work")
	r.mkdir("home")
	r.gatewayAddr = freeAddr(t)
	r.executorAddr = freeAddr(t)
	const operator = "e2e-operator@example.com"
	r.gatewayArgs = []string{"--listen", r.gatewayAddr}
	r.callerTokens = make(map[string]string)
	for _, caller := range []struct{ name, actor string }{
		{"owner", rigOwnerActor},
		{"peer", "person:e2e-peer@example.com"},
		{"operator", "person:" + operator},
		{"service", "service:e2e-dispatch"},
	} {
		token := "e2e-gateway-" + caller.name + "-token"
		r.callerTokens[caller.name] = token
		file := r.file("gateway-token-"+caller.name, token+"\n")
		r.gatewayArgs = append(r.gatewayArgs, "--caller", caller.actor+"="+file)
	}
	r.gatewayArgs = append(r.gatewayArgs, "--operator", operator)
	r.executorTokenFile = r.file("executor-token", "e2e-executor-token\n")
	end, _ := r.ctx.Deadline()
	r.budget = time.Until(end)
	return r
}

const spansPlan = 0.9

type span struct {
	t       *testing.T
	name    string
	setup   bool
	bound   time.Duration
	of      string
	began   time.Time
	ctx     context.Context
	cancel  context.CancelFunc
	stop    chan struct{}
	stopped chan struct{}
	halted  sync.Once
}

func (r *rig) setup(what string, share float64) *span {
	r.t.Helper()
	return r.begin("setup "+what, true, share)
}

func (r *rig) measure(what string, share float64) *span {
	r.t.Helper()
	return r.begin("measure "+what, false, share)
}

func (r *rig) begin(name string, setup bool, share float64) *span {
	t := r.t
	t.Helper()
	r.mu.Lock()
	r.planned += share
	planned := r.planned
	r.mu.Unlock()
	if planned > spansPlan+1e-9 {
		t.Fatalf("%s takes %.0f%% of the rig's %s, and the test's spans then plan %.0f%% of it, over %.0f%%",
			name, share*100, r.budget.Round(time.Millisecond), planned*100, spansPlan*100)
	}
	bound := time.Duration(share * float64(r.budget)).Round(time.Millisecond)
	s := &span{t: t, name: name, setup: setup, bound: bound, began: time.Now(), stop: make(chan struct{}), stopped: make(chan struct{}),
		of: fmt.Sprintf("%.0f%% of the rig's %s", share*100, r.budget.Round(time.Millisecond))}
	if end, _ := r.ctx.Deadline(); s.began.Add(bound).After(end) {
		t.Fatalf("%s needs its %s bound (%s), and the rig's time ends in %s: the parts no span covers took the rest",
			name, bound, s.of, end.Sub(s.began).Round(time.Millisecond))
	}
	s.ctx, s.cancel = context.WithTimeout(r.ctx, bound)
	s.say("began, bound %s (%s)", bound, s.of)
	go s.tick()
	t.Cleanup(s.halt)
	return s
}

func (s *span) say(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "span: %s: %s: %s %s\n", s.t.Name(), s.name, time.Now().UTC().Format("15:04:05.000Z"), fmt.Sprintf(format, args...))
}

func (s *span) tick() {
	defer close(s.stopped)
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for over := false; ; {
		select {
		case <-s.stop:
			return
		case now := <-ticker.C:
			switch elapsed := now.Sub(s.began).Round(time.Second); {
			case elapsed < s.bound:
				s.say("%s of its %s bound", elapsed, s.bound)
			case !over:
				over = true
				s.say("%s, over its %s bound", elapsed, s.bound)
			}
		}
	}
}

func (s *span) halt() {
	s.halted.Do(func() {
		close(s.stop)
		<-s.stopped
		s.cancel()
	})
}

func (s *span) end() {
	s.t.Helper()
	took := time.Since(s.began).Round(time.Millisecond)
	s.halt()
	if took <= s.bound {
		s.say("took %s of its %s bound", took, s.bound)
		s.t.Logf("%s took %s of its %s bound (%s)", s.name, took, s.bound, s.of)
		return
	}
	s.say("took %s, over its %s bound", took, s.bound)
	if s.setup {
		s.t.Fatalf("%s took %s, over its %s bound (%s)", s.name, took, s.bound, s.of)
	}
	s.t.Errorf("%s took %s, over its %s bound (%s)", s.name, took, s.bound, s.of)
}

func (s *span) fatalf(format string, args ...any) {
	s.t.Helper()
	took, ended := time.Since(s.began).Round(time.Millisecond), s.ctx.Err() != nil
	s.halt()
	if ended || took > s.bound {
		s.say("took %s, over its %s bound", took, s.bound)
		s.t.Fatalf("%s took %s, over its %s bound (%s): %s", s.name, took, s.bound, s.of, fmt.Sprintf(format, args...))
	}
	s.t.Fatalf(format, args...)
}

func (r *rig) mkdir(name string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.MkdirAll(path, 0o755); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func (r *rig) file(name, content string) string {
	r.t.Helper()
	path := filepath.Join(r.dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return path
}

func freeAddr(t *testing.T) string {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

func (r *rig) roles() []string {
	if r.mode == together {
		return []string{"run"}
	}
	return []string{"executor", "driver", "gateway"}
}

func (r *rig) driverRole() string {
	if r.mode == together {
		return "run"
	}
	return "driver"
}

func (r *rig) startAll() {
	r.t.Helper()
	for _, role := range r.roles() {
		r.start(role)
	}
}

func (r *rig) args(role string) []string {
	args := r.roleArgs(role)
	if r.harnessConfig != "" {
		args = append(args, "--config", r.harnessConfig)
	}
	if role == "driver" && r.driverToolUser != "" {
		args = append(args, "--tool-user", r.driverToolUser)
	}
	if role == "executor" && r.debugExecutor {
		args = append(args, "--debug")
	}
	if role == r.driverRole() {
		args = append(args, r.driverArgs...)
	}
	return args
}

func (r *rig) roleArgs(role string) []string {
	timing := []string{"--lease", lease.String(), "--renew", renew.String(), "--stop", stop.String()}
	routes := []string{"--models-file", r.modelsFile, "--agents-dir", r.agentsDir}
	model := routes[:len(routes):len(routes)]
	if r.noAutoCompaction {
		model = append(model, "--compact-at", "0", "--memory-budget", "0")
	}
	switch role {
	case "run":
		args := []string{"run", "--postgres-dsn-file", r.proxyDSNFile, "--agent", "worker", "--executor-id", executorID}
		args = append(args, r.gatewayArgs...)
		return append(append(append(args, model...), r.toolArgs(r.recordDir, r.outputDir)...), timing...)
	case "gateway":
		args := []string{"gateway", "--postgres-dsn-file", r.dsnFile, "--agent", "worker", "--executor-id", executorID}
		return append(append(args, r.gatewayArgs...), routes...)
	case "driver":
		args := []string{"driver", "--postgres-dsn-file", r.proxyDSNFile}
		return append(append(args, model...), timing...)
	case "executor":
		return r.executorArgs(executorID, r.executorAddr, r.recordDir, r.outputDir)
	}
	r.t.Fatalf("no harness role %q", role)
	return nil
}

func (r *rig) executorArgs(id, addr, records, output string) []string {
	if records != r.recordDir && !slices.Contains(r.extraRecordDirs, records) {
		r.extraRecordDirs = append(r.extraRecordDirs, records)
	}
	args := []string{"executor", "--postgres-dsn-file", r.dsnFile, "--executor-id", id,
		"--executor-listen", addr, "--executor-token-file", r.executorTokenFile}
	return append(args, r.toolArgs(records, output)...)
}

func (r *rig) toolArgs(records, output string) []string {
	args := []string{"--record-dir", records, "--output-dir", output, "--toolwrap", binary(r.t, "legion-toolwrap")}
	if r.toolUser != "" {
		args = append(args, "--tool-user", r.toolUser)
	}
	return args
}

func (r *rig) start(role string) *proc {
	r.t.Helper()
	p := r.spawn(role)
	switch role {
	case "run", "gateway":
		r.waitListening(p, r.gatewayAddr)
	case "executor":
		r.waitListening(p, r.executorAddr)
	}
	return p
}

func (r *rig) spawn(role string) *proc {
	r.t.Helper()
	return r.spawnCommand(role, r.workDir, r.args(role))
}

func (r *rig) spawnCommand(name, workDir string, args []string) *proc {
	r.t.Helper()
	r.mu.Lock()
	r.started++
	n := r.started
	r.mu.Unlock()
	logPath := filepath.Join(r.dir, fmt.Sprintf("%02d-%s.log", n, name))
	out, err := os.Create(logPath)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(binary(r.t, "legion-harness"), args...)
	cmd.Dir = workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	cmd.Stdout, cmd.Stderr = out, out
	if r.idlePressure {
		cmd.Env = append(cmd.Env, "GOGC=off", "GOMEMLIMIT=256MiB")
	}
	return r.startProc(name, cmd, logPath, out)
}

func (r *rig) startProc(name string, cmd *exec.Cmd, logPath string, outputs ...*os.File) *proc {
	r.t.Helper()
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	err := cmd.Start()
	for _, out := range outputs {
		_ = out.Close()
	}
	if err != nil {
		r.t.Fatalf("start %s: %v", name, err)
	}
	p := &proc{role: name, cmd: cmd, log: logPath, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		close(p.exited)
	}()
	r.mu.Lock()
	r.procs[name] = p
	r.allProcs = append(r.allProcs, p)
	r.mu.Unlock()
	return p
}

func (r *rig) waitListening(p *proc, addr string) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("%s listening on %s", p.role, addr), func() bool {
		select {
		case <-p.exited:
			r.t.Fatalf("%s exited before it listened (%v):\n%s", p.role, p.err, tail(p.log))
		default:
		}
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
}

type proc struct {
	role   string
	cmd    *exec.Cmd
	log    string
	exited chan struct{}
	err    error
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

func (r *rig) kill9(role string) {
	r.t.Helper()
	r.mu.Lock()
	p := r.procs[role]
	r.mu.Unlock()
	if p == nil {
		r.t.Fatalf("no %s process to kill", role)
	}
	_ = p.cmd.Process.Signal(syscall.SIGKILL)
	<-p.exited
}

func (r *rig) proc(role string) *proc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[role]
}

func TestRigTeardown(t *testing.T) {
	if dsn := os.Getenv("LEGION_E2E_RIG_DIAGNOSTIC_CHILD"); dsn != "" {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		r := &rig{t: t, ctx: ctx, dir: t.TempDir(), log: log, sessions: []uuid.UUID{uuid.New(), uuid.New()}}
		r.file("driver.log", "fixture process evidence\n")
		t.Error("fixture assertion before teardown")
		cancel()
		r.stopAll()
		return
	}

	t.Run("shared_process_budget", func(t *testing.T) {
		r := &rig{t: t, dir: t.TempDir(), procs: map[string]*proc{}}
		start := func(owner *rig, role, handler string) *proc {
			cmd := exec.Command("sh", "-c", handler+`; echo ready; read unused`)
			in, err := cmd.StdinPipe()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = in.Close() })
			read, write, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			cmd.Stdout = write
			p := owner.startProc(role, cmd, "", write)
			t.Cleanup(func() {
				_ = p.cmd.Process.Kill()
				<-p.exited
			})
			_ = read.SetReadDeadline(time.Now().Add(time.Second))
			line, err := bufio.NewReader(read).ReadString('\n')
			_ = read.Close()
			if err != nil || line != "ready\n" {
				t.Fatalf("%s did not install its SIGTERM handler: %q (%v)", role, line, err)
			}
			return p
		}
		var children []*proc
		for _, role := range []string{"driver", "driver", "gateway", "mockmodel"} {
			children = append(children, start(r, role, "trap '' TERM"))
		}
		graceful := start(r, "executor", "trap 'exit 0' TERM")
		tools := &rig{t: t, procs: map[string]*proc{}}
		tool := start(tools, "tool", "trap '' TERM")
		records := r.mkdir("replacement-records")
		r.extraRecordDirs = []string{records}
		rec, err := json.Marshal(toolwrap.Record{PGID: tool.pid()})
		if err != nil {
			t.Fatal(err)
		}
		r.mkdir("replacement-records/session")
		r.file("replacement-records/session/call.json", string(rec))
		// Release the broken implementation without letting the test binary time out.
		release := time.AfterFunc(3100*time.Millisecond, func() {
			for _, p := range children {
				_ = p.cmd.Process.Kill()
			}
		})
		defer release.Stop()
		began := time.Now()
		r.stopAll()
		if elapsed := time.Since(began); elapsed >= 3*time.Second {
			t.Errorf("rig teardown exceeded its 3s reserve: %s", elapsed)
		} else {
			t.Logf("rig teardown took %s", elapsed)
		}
		for _, p := range children {
			select {
			case <-p.exited:
				if status, ok := p.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
					t.Errorf("%s exit = %v, want SIGKILL", p.role, p.err)
				}
			default:
				t.Errorf("%s was not reaped before teardown returned", p.role)
			}
		}
		select {
		case <-graceful.exited:
			if graceful.err != nil {
				t.Errorf("graceful executor exit: %v", graceful.err)
			}
		default:
			t.Error("graceful executor was not reaped before teardown returned")
		}
		select {
		case <-tool.exited:
			if status, ok := tool.cmd.ProcessState.Sys().(syscall.WaitStatus); !ok || status.Signal() != syscall.SIGKILL {
				t.Errorf("recorded tool exit = %v, want SIGKILL", tool.err)
			}
		case <-time.After(250 * time.Millisecond):
			t.Error("recorded tool process group survived teardown")
		}
	})

	t.Run("blocked_diagnostic_query", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		dsn := testdb.PlainDatabase(t, "harness_teardown")
		log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
		if err != nil {
			t.Fatal(err)
		}
		defer log.Close()
		if _, err := log.Migrate(ctx); err != nil {
			t.Fatal(err)
		}
		conn, err := pgxConnect(ctx, dsn)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(ctx)
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "LOCK TABLE events IN ACCESS EXCLUSIVE MODE"); err != nil {
			t.Fatal(err)
		}
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		// The lock stays held until the child reports the result of its diagnostic read.
		// A server-side timeout lets the unbounded-read control return a distinct error.
		childDSN, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		params := childDSN.Query()
		params.Set("lock_timeout", "2s")
		childDSN.RawQuery = params.Encode()
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestRigTeardown$", "-test.timeout=4s")
		cmd.Env = append(os.Environ(), "LEGION_E2E_RIG_DIAGNOSTIC_CHILD="+childDSN.String())
		out, err := cmd.CombinedOutput()
		text := string(out)
		exit, ok := err.(*exec.ExitError)
		if !ok || exit.ExitCode() != 1 || !strings.Contains(text, "fixture assertion before teardown") ||
			!strings.Contains(text, "fixture process evidence") ||
			!strings.Contains(text, "sessionlog: range ") || !strings.Contains(text, "context deadline exceeded") ||
			!strings.Contains(text, "1 session logs not collected") {
			t.Fatalf("did not report a bounded diagnostic read alongside failure evidence (%v):\n%s", err, text)
		}
		t.Logf("failed rig reported:\n%s", text)
	})
}

func (r *rig) stopAll() {
	began := time.Now()
	r.mu.Lock()
	procs := slices.Clone(r.allProcs)
	sessions := slices.Clone(r.sessions)
	r.mu.Unlock()

	for _, p := range procs {
		if err := p.cmd.Process.Signal(syscall.SIGTERM); err != nil && !errors.Is(err, os.ErrProcessDone) {
			r.t.Errorf("terminate %s (pid %d): %v", p.role, p.pid(), err)
		}
	}
	grace, cancel := context.WithDeadline(context.Background(), began.Add(rigTermGrace))
	waitRigProcesses(grace, procs)
	cancel()

	// Descendants can still be in the group after its leader exits.
	for _, p := range procs {
		if err := syscall.Kill(-p.pid(), syscall.SIGKILL); err != nil && !errors.Is(err, syscall.ESRCH) {
			r.t.Errorf("kill %s process group %d: %v", p.role, p.pid(), err)
		}
	}
	reap, cancel := context.WithDeadline(context.Background(), began.Add(rigReapLimit))
	waitRigProcesses(reap, procs)
	cancel()
	for _, p := range procs {
		select {
		case <-p.exited:
		default:
			r.t.Errorf("teardown did not reap %s (pid %d) before its deadline", p.role, p.pid())
		}
	}
	// Tools can have process groups or PID namespaces of their own.
	for _, dir := range append([]string{r.recordDir}, r.extraRecordDirs...) {
		for _, rec := range recordsIn(dir) {
			killGroup(rec)
		}
	}

	if !r.t.Failed() {
		return
	}
	limit, cancel := context.WithDeadline(context.Background(), began.Add(rigCleanupTime))
	defer cancel()
	entries, _ := filepath.Glob(filepath.Join(r.dir, "*.log"))
	for i, path := range entries {
		if limit.Err() != nil {
			r.t.Logf("teardown deadline: %d process logs not collected", len(entries)-i)
			break
		}
		r.t.Logf("%s:\n%s", filepath.Base(path), tail(path))
	}
	diagnostics, cancel := context.WithTimeout(limit, rigLogReadTime)
	defer cancel()
	for i, sid := range sessions {
		if diagnostics.Err() != nil {
			r.t.Logf("teardown deadline: %d session logs not collected", len(sessions)-i)
			break
		}
		r.dumpLog(diagnostics, sid)
	}
}

func waitRigProcesses(ctx context.Context, procs []*proc) {
	for _, p := range procs {
		select {
		case <-p.exited:
		case <-ctx.Done():
			return
		}
	}
}

func (r *rig) dumpLog(ctx context.Context, sid uuid.UUID) {
	evs, err := r.log.Range(ctx, sid, 1, math.MaxInt64)
	if err != nil {
		r.t.Logf("the log of %s: %v", sid, err)
		return
	}
	var b strings.Builder
	for i, ev := range evs {
		if ctx.Err() != nil {
			fmt.Fprintf(&b, "diagnostic deadline: %d events not printed\n", len(evs)-i)
			break
		}
		body := ev.Body
		suffix := ""
		if len(body) > 400 {
			body, suffix = body[:400], "…"
		}
		fmt.Fprintf(&b, "%d %s %s@%d: %s%s\n", ev.Seq, ev.Kind, ev.Author, ev.Epoch, body, suffix)
	}
	r.t.Logf("the log of %s:\n%s", sid, b.String())
}

func killGroup(rec toolwrap.Record) {
	if rec.Supervisor > 0 {
		_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
	}
	if rec.PGID > 0 {
		_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
	}
}

func (r *rig) records() []toolwrap.Record {
	return recordsIn(r.recordDir)
}

func recordsIn(dir string) []toolwrap.Record {
	if dir == "" {
		return nil
	}
	paths, _ := filepath.Glob(filepath.Join(dir, "*", "*.json"))
	var out []toolwrap.Record
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var rec toolwrap.Record
		if json.Unmarshal(data, &rec) == nil {
			out = append(out, rec)
		}
	}
	return out
}

func (r *rig) recordPath(sid uuid.UUID, call string) string {
	return filepath.Join(r.recordDir, sid.String(), call+".json")
}

func (r *rig) record(sid uuid.UUID, call string) (toolwrap.Record, bool) {
	data, err := os.ReadFile(r.recordPath(sid, call))
	if err != nil {
		return toolwrap.Record{}, false
	}
	var rec toolwrap.Record
	return rec, json.Unmarshal(data, &rec) == nil
}

func tail(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return err.Error()
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err.Error()
	}
	const limit = 64 << 10
	data := make([]byte, min(info.Size(), limit))
	n, err := f.ReadAt(data, max(0, info.Size()-limit))
	if err != nil && !errors.Is(err, io.EOF) {
		return err.Error()
	}
	return string(data[:n])
}

func (r *rig) events(sid uuid.UUID) []event.Event {
	r.t.Helper()
	evs, err := r.log.Range(r.ctx, sid, 1, math.MaxInt64)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

func (r *rig) waitEvent(sid uuid.UUID, what string, kind event.Kind, match func(event.Event) bool) event.Event {
	r.t.Helper()
	return testwait.Until(r.t, what, func() (event.Event, bool) {
		for _, ev := range r.events(sid) {
			if ev.Kind == kind && (match == nil || match(ev)) {
				return ev, true
			}
		}
		return event.Event{}, false
	})
}

func (r *rig) waitTurnEnd(sid uuid.UUID, turn int) event.TurnEnded {
	r.t.Helper()
	ev := r.waitEvent(sid, fmt.Sprintf("turn %d of %s to end", turn, sid), event.KindTurnEnded, func(ev event.Event) bool {
		return decode[event.TurnEnded](r.t, ev).Turn == turn
	})
	return decode[event.TurnEnded](r.t, ev)
}

func decode[T any](t *testing.T, ev event.Event) T {
	t.Helper()
	v, err := event.Decode[T](ev.Body)
	if err != nil {
		t.Fatalf("seq %d (%s): %v", ev.Seq, ev.Kind, err)
	}
	return v
}

func ofKind(evs []event.Event, kind event.Kind) []event.Event {
	var out []event.Event
	for _, ev := range evs {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

func resultOf(t *testing.T, evs []event.Event, call string) (event.Event, event.ToolResult, bool) {
	t.Helper()
	for _, ev := range ofKind(evs, event.KindToolResult) {
		if res := decode[event.ToolResult](t, ev); res.CallID == call {
			return ev, res, true
		}
	}
	return event.Event{}, event.ToolResult{}, false
}

func resultText(res event.ToolResult) string {
	var parts []string
	for _, c := range res.Result.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

func (r *rig) heldLeases() int {
	r.t.Helper()
	conn, err := pgxConnect(r.ctx, r.dsn)
	if err != nil {
		r.t.Fatal(err)
	}
	defer conn.Close(r.ctx)
	var n int
	if err := conn.QueryRow(r.ctx, `select count(*) from sessions where lease_owner is not null and lease_expires_at > clock_timestamp()`).Scan(&n); err != nil {
		r.t.Fatal(err)
	}
	return n
}

func anonMemory(t *testing.T, pid int) int64 {
	t.Helper()
	f, err := os.Open(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		if rest, ok := strings.CutPrefix(scan.Text(), "RssAnon:"); ok {
			kb, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(rest), "kB")), 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			return kb << 10
		}
	}
	t.Fatalf("/proc/%d/status has no RssAnon line", pid)
	return 0
}
