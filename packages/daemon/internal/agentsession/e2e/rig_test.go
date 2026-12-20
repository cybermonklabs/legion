package e2e

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The binaries a run starts. A Bazel test names each by its runfile path in the variable;
// a run outside Bazel builds each once with go build. A control run names a mutant legion here.
var binaries = map[string]struct{ env, pkg string }{
	"legion":          {"LEGION_HARNESS_E2E_LEGION", "github.com/sjawhar/legion/daemon/cmd/legion"},
	"legion-toolwrap": {"LEGION_HARNESS_E2E_TOOLWRAP", "github.com/sjawhar/legion/daemon/cmd/legion-toolwrap"},
	"mockmodel":       {"LEGION_HARNESS_E2E_MOCKMODEL", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/mockmodel"},
	"historyfixture":  {"LEGION_HARNESS_E2E_HISTORYFIXTURE", "github.com/sjawhar/legion/daemon/internal/agentsession/e2e/historyfixture"},
}

var builds struct {
	mu    sync.Mutex
	dir   string
	paths map[string]string
}

func TestMain(m *testing.M) {
	code := m.Run()
	if builds.dir != "" {
		if err := os.RemoveAll(builds.dir); err != nil {
			fmt.Fprintln(os.Stderr, "remove the built binaries:", err)
			code = max(code, 1)
		}
	}
	os.Exit(code)
}

// buildDir is the directory this process builds and copies binaries into; builds.mu is held.
func buildDir(t *testing.T) string {
	t.Helper()
	if builds.dir == "" {
		dir, err := os.MkdirTemp("", "harness-e2e-bin-")
		if err != nil {
			t.Fatal(err)
		}
		builds.dir, builds.paths = dir, map[string]string{}
	}
	return builds.dir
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
	path := filepath.Join(buildDir(t), name)
	if out, err := exec.Command("go", "build", "-o", path, b.pkg).CombinedOutput(); err != nil {
		t.Fatalf("go build %s: %v\n%s", b.pkg, err, out)
	}
	builds.paths[name] = path
	return path
}

// harnessBinary is the legion the rig starts, in a directory that holds legion-toolwrap too: the
// executor starts each tool under the legion-toolwrap beside its own binary. Binaries a variable
// names (Bazel's runfiles, a control's mutant) are copied into one directory once.
func harnessBinary(t *testing.T) string {
	t.Helper()
	legion, toolwrap := binary(t, "legion"), binary(t, "legion-toolwrap")
	if filepath.Dir(legion) == filepath.Dir(toolwrap) && filepath.Base(toolwrap) == "legion-toolwrap" {
		return legion
	}
	builds.mu.Lock()
	defer builds.mu.Unlock()
	if path, ok := builds.paths["harness"]; ok {
		return path
	}
	dir := filepath.Join(buildDir(t), "harness")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for from, to := range map[string]string{legion: "legion", toolwrap: "legion-toolwrap"} {
		src, err := os.Open(from)
		if err != nil {
			t.Fatal(err)
		}
		err = programfile.Write(filepath.Join(dir, to), os.O_EXCL, 0o755, src)
		_ = src.Close()
		if err != nil {
			t.Fatalf("copy %s beside legion: %v", from, err)
		}
	}
	builds.paths["harness"] = filepath.Join(dir, "legion")
	return builds.paths["harness"]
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

// rig is one harness under test: a database of its own, the mock model, and the harness's
// processes, which a test kills and starts again. The driver reaches Postgres through a proxy that
// counts the bytes Postgres sends it; in the together mode that is the whole harness.
type rig struct {
	t    *testing.T
	ctx  context.Context
	mode mode
	dir  string

	dsn, dsnFile string
	proxy        *countingProxy
	proxyDSNFile string
	log          *sessionlog.PG

	model        *mockModel
	modelsFile   string
	agentsDir    string
	executorDir  string
	workDir      string
	gatewayAddr  string
	executorAddr string
	// token is what a client authenticates to the gateway with; tokenFile holds it.
	token, tokenFile string

	mu       sync.Mutex
	procs    map[string]*proc
	started  int
	sessions []uuid.UUID
}

func newRig(t *testing.T, m mode) *rig {
	t.Helper()
	r := &rig{t: t, ctx: testwait.Context(t), mode: m, dir: t.TempDir(), procs: map[string]*proc{}}
	r.dsn = testdb.PlainDatabase(t, "harness_e2e")
	r.dsnFile = r.file("dsn", r.dsn+"\n")
	r.proxy = newCountingProxy(t, r.dsn)
	r.proxyDSNFile = r.file("proxy-dsn", r.proxy.dsn+"\n")
	log, err := sessionlog.Open(r.ctx, r.dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(r.ctx); err != nil {
		t.Fatal(err)
	}
	r.log = log
	r.model = startMockModel(t, r.dir)
	token := r.file("model-token", "e2e\n")
	r.modelsFile = r.file("models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: %s
    token_file: %s
    account: e2e
    api_version: "2023-06-01"
roles:
  default: [mock/mock-model]
`, r.model.url, token))
	r.agentsDir = r.mkdir("agents")
	r.file("agents/worker.md", "---\nname: worker\ndescription: The end-to-end tests' agent.\nmodel: mock/mock-model\n---\nYou are the harness's end-to-end test agent. Do what the mock model's scenario says.\n")
	r.executorDir = r.mkdir("executor")
	r.workDir = r.mkdir("work")
	r.mkdir("home")
	r.gatewayAddr = freeAddr(t)
	r.executorAddr = freeAddr(t)
	r.token = "e2e-gateway-token"
	r.tokenFile = r.file("gateway-token", r.token+"\n")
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
	model := []string{"--models-file", r.modelsFile, "--agents-dir", r.agentsDir}
	tools := []string{"--executor-dir", r.executorDir, "--workdir", r.workDir}
	switch role {
	case "run":
		args := []string{"harness", "run", "--postgres-dsn-file", r.proxyDSNFile, "--listen", r.gatewayAddr, "--token-file", r.tokenFile, "--agent", "worker", "--executor-id", executorID}
		return append(append(append(args, model...), tools...), timing...)
	case "gateway":
		return []string{"harness", "gateway", "--postgres-dsn-file", r.dsnFile, "--listen", r.gatewayAddr, "--token-file", r.tokenFile, "--agent", "worker", "--executor-id", executorID}
	case "driver":
		args := []string{"harness", "driver", "--postgres-dsn-file", r.proxyDSNFile}
		return append(append(args, model...), timing...)
	case "executor":
		args := []string{"harness", "executor", "--postgres-dsn-file", r.dsnFile, "--executor-id", executorID,
			"--executor-listen", r.executorAddr, "--executor-token-file", r.tokenFile}
		return append(args, tools...)
	}
	r.t.Fatalf("no harness role %q", role)
	return nil
}

// start starts role's process, and waits for the port it serves on.
func (r *rig) start(role string) *proc {
	r.t.Helper()
	r.mu.Lock()
	r.started++
	n := r.started
	r.mu.Unlock()
	logPath := filepath.Join(r.dir, fmt.Sprintf("%02d-%s.log", n, role))
	out, err := os.Create(logPath)
	if err != nil {
		r.t.Fatal(err)
	}
	cmd := exec.Command(harnessBinary(r.t), r.args(role)...)
	cmd.Dir = r.workDir
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + filepath.Join(r.dir, "home"), "TMPDIR=" + os.TempDir()}
	cmd.Stdout, cmd.Stderr = out, out
	if err := cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	p := &proc{role: role, cmd: cmd, log: logPath, exited: make(chan struct{})}
	go func() {
		p.err = cmd.Wait()
		_ = out.Close()
		close(p.exited)
	}()
	r.mu.Lock()
	r.procs[role] = p
	r.mu.Unlock()
	switch role {
	case "run", "gateway":
		r.waitListening(p, r.gatewayAddr)
	case "executor":
		r.waitListening(p, r.executorAddr)
	}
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
	paths, _ := filepath.Glob(filepath.Join(r.executorDir, "*", "*.json"))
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
	return filepath.Join(r.executorDir, sid.String(), call+".json")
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

// countingProxy is a TCP proxy to the rig's Postgres that counts the bytes the server sends
// through it.
type countingProxy struct {
	dsn  string
	sent atomic.Int64
}

func newCountingProxy(t *testing.T, dsn string) *countingProxy {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	upstream := parsed.Host
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	parsed.Host = ln.Addr().String()
	p := &countingProxy{dsn: parsed.String()}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var conns []net.Conn
	done := make(chan struct{})
	t.Cleanup(func() {
		close(done)
		_ = ln.Close()
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		mu.Unlock()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			client, err := ln.Accept()
			if err != nil {
				return
			}
			server, err := net.Dial("tcp", upstream)
			if err != nil {
				_ = client.Close()
				continue
			}
			mu.Lock()
			select {
			case <-done:
				mu.Unlock()
				_ = client.Close()
				_ = server.Close()
				return
			default:
			}
			conns = append(conns, client, server)
			mu.Unlock()
			wg.Add(2)
			go func() {
				defer wg.Done()
				_, _ = copyCounting(server, client, nil)
				_ = server.Close()
			}()
			go func() {
				defer wg.Done()
				_, _ = copyCounting(client, server, &p.sent)
				_ = client.Close()
			}()
		}
	}()
	return p
}

func copyCounting(dst, src net.Conn, count *atomic.Int64) (int64, error) {
	buf := make([]byte, 64<<10)
	var total int64
	for {
		n, err := src.Read(buf)
		if n > 0 {
			if count != nil {
				count.Add(int64(n))
			}
			if _, werr := dst.Write(buf[:n]); werr != nil {
				return total, werr
			}
			total += int64(n)
		}
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return total, nil
			}
			return total, err
		}
	}
}
