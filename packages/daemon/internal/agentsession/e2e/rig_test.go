package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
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
	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const legionPackage = "github.com/sjawhar/legion/daemon/cmd/legion"

// The binaries a run starts. A Bazel test names each by its runfile path in the variable;
// a run outside Bazel builds each once with go build. A control run can name a mutant.
var binaries = map[string]struct{ env, pkg string }{
	"legion-harness":  {"LEGION_HARNESS_E2E_HARNESS", "github.com/sjawhar/legion/daemon/cmd/legion-harness"},
	"legion":          {"LEGION_HARNESS_E2E_LEGION", legionPackage},
	"legion-toolwrap": {"LEGION_HARNESS_E2E_TOOLWRAP", "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap"},
	"mockmodel":       {"LEGION_HARNESS_E2E_MOCKMODEL", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/mockmodel"},
	"historyfixture":  {"LEGION_HARNESS_E2E_HISTORYFIXTURE", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/historyfixture"},
}

var builds struct {
	mu    sync.Mutex
	pair  string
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

// binary is the path of the named binary.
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
	var cmd *exec.Cmd
	if b.pkg == legionPackage {
		cmd = exec.Command("go", "build", "-o", path, "-ldflags", leakguardtest.NoNetworkLinked, legionPackage)
	} else {
		cmd = exec.Command("go", "build", "-o", path, b.pkg)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", b.pkg, err, out)
	}
	builds.paths[name] = path
	return path
}

// initBuildDir runs with builds.mu held.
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

// legionBinary gives Legion and its companion real adjacent paths. Bazel's
// runfiles live in separate directories, and a symlink would not change
// what os.Executable reports after launching it.
func legionBinary(t *testing.T) string {
	t.Helper()
	legion, harness := binary(t, "legion"), binary(t, "legion-harness")
	if filepath.Dir(legion) == filepath.Dir(harness) &&
		filepath.Base(legion) == "legion" && filepath.Base(harness) == "legion-harness" {
		return legion
	}
	builds.mu.Lock()
	defer builds.mu.Unlock()
	if builds.pair == "" {
		initBuildDir(t)
		dir, err := os.MkdirTemp(builds.dir, "pair-")
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range []struct{ from, name string }{{legion, "legion"}, {harness, "legion-harness"}} {
			to := filepath.Join(dir, file.name)
			if err := copyExecutable(file.from, to); err != nil {
				t.Fatalf("stage %s: %v", file.name, err)
			}
		}
		builds.pair = filepath.Join(dir, "legion")
	}
	return builds.pair
}

func copyExecutable(from, to string) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	return programfile.Write(to, os.O_EXCL, 0o700, src)
}

// mode is how the harness runs: every part in one `legion harness run`, or the gateway, the driver
// and the executor each in a process of its own.
type mode string

const (
	together mode = "run"
	apart    mode = "split"
)

var modes = []mode{together, apart}

// forEachMode runs test once in each mode, the two at once: each has its own database, ports and
// processes.
func forEachMode(t *testing.T, test func(t *testing.T, m mode)) {
	for _, m := range modes {
		t.Run(string(m), func(t *testing.T) {
			t.Parallel()
			test(t, m)
		})
	}
}

// Short lease timing, so a driver killed mid-turn hands its sessions on within seconds.
const (
	lease = 3 * time.Second
	renew = 500 * time.Millisecond
	stop  = 2 * time.Second
)

// executorID names the rig's one executor, whose work directory a session's cwd is.
const executorID = "e2e"

const rigOwnerActor = "person:e2e-owner@example.com"

// rig is one harness under test: a database of its own, the mock model, and the harness's
// processes, which a test kills and starts again. The driver reaches Postgres through a proxy that
// counts the bytes Postgres sends it (testdb.Counted); in the together mode that is the whole
// harness.
type rig struct {
	t    *testing.T
	ctx  context.Context
	mode mode
	dir  string

	dsn, dsnFile string
	dbRead       *atomic.Int64
	proxyDSNFile string
	log          *sessionlog.PG

	model             *mockModel
	modelsFile        string
	agentsDir         string
	recordDir         string
	outputDir         string
	workDir           string
	toolUser          string
	gatewayAddr       string
	executorAddr      string
	executorTokenFile string
	gatewayArgs       []string
	driverArgs        []string
	callerTokens      map[string]string
	noAutoCompaction  bool
	idlePressure      bool

	mu       sync.Mutex
	procs    map[string]*proc
	started  int
	sessions []uuid.UUID
}

const memoryTeardown = 3 * time.Second

type rigOptions struct {
	memoryTest   bool
	memorySpan   time.Duration
	idlePressure bool
	wrapModel    func(string) string
}

func newRig(t *testing.T, m mode) *rig {
	t.Helper()
	return newConfiguredRig(t, m, rigOptions{})
}

func newConfiguredRig(t *testing.T, m mode, opts rigOptions) *rig {
	t.Helper()
	var ctx context.Context
	if opts.memoryTest {
		// The 60-second Bazel wrapper already leaves time for teardown.
		span := opts.memorySpan
		if span == 0 {
			span = 5 * time.Minute
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(context.Background(), testwait.Bounded(t, span, memoryTeardown))
		t.Cleanup(cancel)
	} else {
		ctx = testwait.Context(t)
	}
	r := &rig{t: t, ctx: ctx, mode: m, idlePressure: opts.idlePressure, dir: t.TempDir(), procs: map[string]*proc{}}
	r.dsn = testdb.PlainDatabase(t, "harness_e2e")
	r.dsnFile = r.file("dsn", r.dsn+"\n")
	proxyDSN, dbRead := testdb.Counted(t, r.dsn)
	r.dbRead = dbRead
	r.proxyDSNFile = r.file("proxy-dsn", proxyDSN+"\n")
	// The schema comes from the binary under test, as a deployment brings it forward.
	if out, err := exec.CommandContext(r.ctx, legionBinary(t), "harness", "migrate", "--postgres-dsn-file", r.dsnFile).CombinedOutput(); err != nil {
		t.Fatalf("legion harness migrate: %v\n%s", err, out)
	}
	log, err := sessionlog.Open(r.ctx, r.dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	r.log = log
	r.model = startMockModel(t, r.dir, !opts.memoryTest)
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
	r.recordDir, err = os.MkdirTemp("/dev/shm", "legion-e2e-")
	if err != nil {
		t.Fatalf("make tmpfs record directory: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(r.recordDir); err != nil {
			t.Errorf("remove tmpfs record directory: %v", err)
		}
	})
	r.outputDir = r.mkdir("output")
	r.workDir = r.mkdir("work")
	r.mkdir("home")
	r.gatewayAddr = freeAddr(t)
	r.executorAddr = freeAddr(t)
	const operator = "e2e-operator@example.com"
	r.gatewayArgs = []string{"--listen", r.gatewayAddr}
	r.callerTokens = make(map[string]string)
	// The first-caller control depends on the owner being first.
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
	t.Cleanup(r.stopAll)
	return r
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

// freeAddr is a loopback address with a port nothing listens on now.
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

// roles is the processes of the rig's mode.
func (r *rig) roles() []string {
	if r.mode == together {
		return []string{"run"}
	}
	return []string{"executor", "driver", "gateway"}
}

// driverRole is the process that drives sessions: all of the harness together, the driver apart.
func (r *rig) driverRole() string {
	if r.mode == together {
		return "run"
	}
	return "driver"
}

// startAll starts the harness's processes and waits until clients can reach it.
func (r *rig) startAll() {
	r.t.Helper()
	for _, role := range r.roles() {
		r.start(role)
	}
}

func (r *rig) args(role string) []string {
	timing := []string{"--lease", lease.String(), "--renew", renew.String(), "--stop", stop.String()}
	routes := []string{"--models-file", r.modelsFile, "--agents-dir", r.agentsDir}
	model := routes[:len(routes):len(routes)]
	if r.noAutoCompaction {
		model = append(model, "--compact-at", "0")
	}
	model = append(model, r.driverArgs...)
	switch role {
	case "run":
		args := []string{"harness", "run", "--postgres-dsn-file", r.proxyDSNFile, "--agent", "worker", "--executor-id", executorID}
		args = append(args, r.gatewayArgs...)
		return append(append(append(args, model...), r.toolArgs(r.recordDir, r.outputDir, r.workDir)...), timing...)
	case "gateway":
		args := []string{"harness", "gateway", "--postgres-dsn-file", r.dsnFile, "--agent", "worker", "--executor-id", executorID}
		return append(append(args, r.gatewayArgs...), routes...)
	case "driver":
		args := []string{"harness", "driver", "--postgres-dsn-file", r.proxyDSNFile}
		return append(append(args, model...), timing...)
	case "executor":
		return r.executorArgs(executorID, r.executorAddr, r.recordDir, r.outputDir, r.workDir)
	}
	r.t.Fatalf("no harness role %q", role)
	return nil
}

func (r *rig) executorArgs(id, addr, records, output, work string) []string {
	args := []string{"harness", "executor", "--postgres-dsn-file", r.dsnFile, "--executor-id", id,
		"--executor-listen", addr, "--executor-token-file", r.executorTokenFile}
	return append(args, r.toolArgs(records, output, work)...)
}

func (r *rig) toolArgs(records, output, work string) []string {
	// Use the test's toolwrap even when it lives apart from the Legion binary (for example under Bazel).
	args := []string{"--record-dir", records, "--output-dir", output, "--workdir", work, "--toolwrap", binary(r.t, "legion-toolwrap")}
	if r.toolUser != "" {
		args = append(args, "--tool-user", r.toolUser)
	}
	return args
}

// start starts role's process, and waits for the port it serves on.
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
	cmd := exec.Command(legionBinary(r.t), args...)
	cmd.Dir = workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	cmd.Stdout, cmd.Stderr = out, out
	p := &proc{role: name, cmd: cmd, log: logPath, exited: make(chan struct{})}
	if r.idlePressure {
		cmd.Env = append(cmd.Env, "GOGC=off", "GOMEMLIMIT=256MiB")
	}
	if err := cmd.Start(); err != nil {
		_ = out.Close()
		r.t.Fatal(err)
	}
	go func() {
		p.err = cmd.Wait()
		_ = out.Close()
		close(p.exited)
	}()
	r.mu.Lock()
	r.procs[name] = p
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

// proc is one harness process the rig started.
type proc struct {
	role   string
	cmd    *exec.Cmd
	log    string
	exited chan struct{}
	err    error
}

func (p *proc) pid() int { return p.cmd.Process.Pid }

// kill9 kills role's process with SIGKILL, as a crash does, and waits for it to go.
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

// proc is role's newest process.
func (r *rig) proc(role string) *proc {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.procs[role]
}

// stopAll ends every process the rig started and every tool process its executor records
// name, and logs each process's output when the test failed.
func (r *rig) stopAll() {
	r.mu.Lock()
	procs := make([]*proc, 0, len(r.procs))
	for _, p := range r.procs {
		procs = append(procs, p)
	}
	r.mu.Unlock()
	for _, p := range procs {
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
	}
	for _, p := range procs {
		select {
		case <-p.exited:
		case <-time.After(10 * time.Second):
			_ = p.cmd.Process.Signal(syscall.SIGKILL)
			<-p.exited
		}
	}
	for _, rec := range r.records() {
		killGroup(rec)
	}
	if r.t.Failed() {
		entries, _ := filepath.Glob(filepath.Join(r.dir, "*.log"))
		for _, path := range entries {
			r.t.Logf("%s:\n%s", filepath.Base(path), tail(path))
		}
		r.mu.Lock()
		sessions := slices.Clone(r.sessions)
		r.mu.Unlock()
		for _, sid := range sessions {
			r.dumpLog(sid)
		}
	}
}

// dumpLog logs each event of sid's log, its body cut to 400 bytes, for a failed test's reader.
func (r *rig) dumpLog(sid uuid.UUID) {
	evs, err := r.log.Range(context.WithoutCancel(r.ctx), sid, 1, math.MaxInt64)
	if err != nil {
		r.t.Logf("the log of %s: %v", sid, err)
		return
	}
	var b strings.Builder
	for _, ev := range evs {
		body := string(ev.Body)
		if len(body) > 400 {
			body = body[:400] + "…"
		}
		fmt.Fprintf(&b, "%d %s %s@%d: %s\n", ev.Seq, ev.Kind, ev.Author, ev.Epoch, body)
	}
	r.t.Logf("the log of %s:\n%s", sid, b.String())
}

// killGroup kills a call's toolwrap and its tool's process group.
func killGroup(rec toolwrap.Record) {
	if rec.Supervisor > 0 {
		_ = syscall.Kill(rec.Supervisor, syscall.SIGKILL)
	}
	if rec.PGID > 0 {
		_ = syscall.Kill(-rec.PGID, syscall.SIGKILL)
	}
}

// records is every executor record of the rig's executor directory.
func (r *rig) records() []toolwrap.Record {
	paths, _ := filepath.Glob(filepath.Join(r.recordDir, "*", "*.json"))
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

// record reads a call's executor record.
func (r *rig) record(sid uuid.UUID, call string) (toolwrap.Record, bool) {
	data, err := os.ReadFile(r.recordPath(sid, call))
	if err != nil {
		return toolwrap.Record{}, false
	}
	var rec toolwrap.Record
	return rec, json.Unmarshal(data, &rec) == nil
}

// tail is the last 64 KiB of a log file.
func tail(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	if len(data) > 64<<10 {
		data = data[len(data)-64<<10:]
	}
	return string(data)
}

// events is every event of sid's log.
func (r *rig) events(sid uuid.UUID) []event.Event {
	r.t.Helper()
	evs, err := r.log.Range(r.ctx, sid, 1, math.MaxInt64)
	if err != nil {
		r.t.Fatal(err)
	}
	return evs
}

// waitEvent waits until sid's log holds an event of kind that match accepts, and answers it.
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

// waitTurnEnd waits for sid's turn_ended of turn and answers it.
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

// ofKind is the events of kind among evs.
func ofKind(evs []event.Event, kind event.Kind) []event.Event {
	var out []event.Event
	for _, ev := range evs {
		if ev.Kind == kind {
			out = append(out, ev)
		}
	}
	return out
}

// resultOf is the tool_result of call among evs.
func resultOf(t *testing.T, evs []event.Event, call string) (event.Event, event.ToolResult, bool) {
	t.Helper()
	for _, ev := range ofKind(evs, event.KindToolResult) {
		if res := decode[event.ToolResult](t, ev); res.CallID == call {
			return ev, res, true
		}
	}
	return event.Event{}, event.ToolResult{}, false
}

// resultText is the text of a tool result's content.
func resultText(res event.ToolResult) string {
	var parts []string
	for _, c := range res.Result.Content {
		parts = append(parts, c.Text)
	}
	return strings.Join(parts, "\n")
}

// heldLeases is the number of the rig's sessions whose lease a holder has not released or let
// expire, by the database's clock.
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

// anonMemory is the anonymous memory a process holds resident, RssAnon of /proc/<pid>/status, in
// bytes.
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
