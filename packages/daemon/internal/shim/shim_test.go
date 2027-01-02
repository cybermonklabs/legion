package shim_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const fakeOMPEnv = "LEGION_SHIM_FAKE_OMP"

const reapHelperEnv = "SHIM_REAPER_TEST_HELPER"

const (
	bootToken = "boot-token-for-the-pane"
	grace     = 3 * time.Second
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeOMPEnv) == "1" {
		os.Exit(fakeOMP())
	}
	if runfiles := os.Getenv("TEST_SRCDIR"); runfiles != "" && os.Getenv(reapHelperEnv) == "" {
		prefix := filepath.Clean(runfiles) + string(os.PathSeparator)
		for _, name := range []string{"git", "jj"} {
			path, err := exec.LookPath(name)
			if err != nil || !strings.HasPrefix(filepath.Clean(path), prefix) {
				fmt.Fprintf(os.Stderr, "Bazel must provide %s from runfiles: resolved %q (%v)\n", name, path, err)
				os.Exit(1)
			}
		}
	}
	fixtureenv.MustGuard()
	tools, err := installFixtureTools()
	if err != nil {
		_ = os.RemoveAll(tools)
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	code := testwait.Run(m)
	_ = os.RemoveAll(tools)
	os.Exit(code)
}

func fakeOMPCopy(t *testing.T) string {
	t.Helper()
	if err := fakeOMPCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

func fakeOMPCopyRefusal() error {
	if os.Getenv(fakeOMPEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a test started it as the fake OMP, but it runs the tests: this build of the tests has no TestMain that runs the fake, and a copy started here would run the tests again", fakeOMPEnv)
	}
	return nil
}

const (
	fakePromptNoTurn   = "fake: no turn"
	fakePromptTurnRuns = "fake: the turn runs"
	fakePromptTurnErrs = "fake: the turn errs"
)

func fakeOMP() int {
	var mu sync.Mutex
	emit := func(lines ...string) {
		mu.Lock()
		defer mu.Unlock()
		for _, line := range lines {
			_, _ = os.Stdout.WriteString(line + "\n")
		}
	}
	if err := os.WriteFile(os.Getenv("FAKE_OMP_MARKER"), []byte(strings.Join(os.Environ(), "\n")), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: write the marker: %v\n", err)
		return 3
	}
	record, err := os.OpenFile(os.Getenv("FAKE_OMP_LOG"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: open the log: %v\n", err)
		return 3
	}

	signal.Reset(syscall.SIGTERM)
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGUSR1)
	if os.Getenv("FAKE_OMP_IGNORE_SIGTERM") == "1" {
		signal.Notify(signals, syscall.SIGTERM)
	}
	go func() {
		for sig := range signals {
			switch sig {
			case syscall.SIGTERM:
				emit(`{"type":"fake_sigterm"}`)
			case syscall.SIGUSR1:
				for n := range 1200 {
					emit(fmt.Sprintf(`{"type":"fake_frame","n":%d}`, n))
				}
				emit(`{"type":"agent_end"}`)
			}
		}
	}()

	if hold := os.Getenv("FAKE_OMP_HOLD_READY"); hold != "" {
		conn, err := net.Dial("unix", hold)
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake omp: dial the ready gate: %v\n", err)
			return 3
		}
		_, err = io.Copy(io.Discard, conn)
		_ = conn.Close()
		if err != nil {
			fmt.Fprintf(os.Stderr, "fake omp: wait for the ready gate: %v\n", err)
			return 3
		}
	}
	script, err := readScript(os.Getenv("FAKE_OMP_SCRIPT"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: %v\n", err)
		return 3
	}
	holds := &fakeHolds{left: script.holds}
	holds.changed = sync.NewCond(&holds.mu)
	stateBytes, _ := strconv.Atoi(os.Getenv("FAKE_OMP_STATE_BYTES"))
	emit(fmt.Sprintf(`{"type":"fake_ready","pid":%d}`, os.Getpid()))
	if message := os.Getenv("FAKE_OMP_EXTENSION_ERROR"); message != "" {
		emit(fmt.Sprintf(`{"type":"extension_error","extensionPath":"/opt/legion/pi-legion/dist/legion.js","event":"session_start","error":%q}`, message))
	}
	if args := os.Getenv("FAKE_OMP_TOOL_ARGS"); args != "" {
		emit(`{"type":"tool_execution_start","toolCallId":"toolu_1","toolName":"bash","args":` + args + `}`)
	}
	if os.Getenv("FAKE_OMP_HUGE_LINE") == "1" {
		emit(`{"type":"fake_huge","pad":"` + strings.Repeat("x", 2<<20) + `"}`)
	}
	if len(script.actions) > 0 {
		go func() {
			if err := runScript(script.actions, holds, emit); err != nil {
				fmt.Fprintf(os.Stderr, "fake omp: %v\n", err)
				os.Exit(4)
			}
		}()
	}

	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(make([]byte, 64<<10), 2<<20)
	for lines.Scan() {
		line := lines.Bytes()
		_, _ = record.Write(append(bytes.Clone(line), '\n'))
		var frame struct{ Type, ID, Message string }
		_ = json.Unmarshal(line, &frame)
		switch frame.Type {
		case "prompt":
			emit(fmt.Sprintf(`{"type":"response","id":%q,"command":"prompt","success":true}`, frame.ID))
			if frame.Message == fakePromptNoTurn {
				emit(fmt.Sprintf(`{"type":"prompt_result","id":%q,"agentInvoked":false,"status":"error","error":{"message":"no model","retryable":false}}`, frame.ID))
				break
			}
			emit(`{"type":"agent_start"}`)
			switch frame.Message {
			case "hold":
			case fakePromptTurnRuns:
				emit(`{"type":"agent_end"}`, fmt.Sprintf(`{"type":"prompt_result","id":%q,"agentInvoked":true,"status":"completed"}`, frame.ID))
			case fakePromptTurnErrs:
				emit(`{"type":"agent_end"}`, fmt.Sprintf(`{"type":"prompt_result","id":%q,"agentInvoked":true,"status":"error","error":{"message":"overloaded","httpStatus":529,"retryable":true}}`, frame.ID))
			default:
				emit(`{"type":"agent_end"}`)
			}
		case "fake_end_turn":
			emit(`{"type":"agent_end"}`)
		case "fake_emit":
			emit(frame.Message)
		case "fake_end_turn_chunked":
			emit(chunkedAgentEnd()...)
		case "fake_go":
			holds.wentOn()
		case "get_state":
			if !holds.hold(frame.ID) {
				emit(stateAnswer(frame.ID, os.Getenv("FAKE_OMP_MODEL"), stateBytes)...)
			}
		case "fake_orphan":
			out, err := exec.Command("/bin/sh", "-c", "/bin/sleep "+frame.Message+" </dev/null >/dev/null 2>&1 & echo $!").Output()
			if err != nil {
				fmt.Fprintf(os.Stderr, "fake omp: leave an orphan: %v\n", err)
				return 3
			}
			emit(fmt.Sprintf(`{"type":"fake_orphan","pid":%s}`, strings.TrimSpace(string(out))))
		case "fake_detached_writer":
			cmd := exec.Command("/bin/sh", "-c", `while printf 'writing\n' >> "$1"; do /bin/sleep 0.05; done`, "writer", frame.Message)
			cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
			if err := cmd.Start(); err != nil {
				fmt.Fprintf(os.Stderr, "fake omp: start detached writer: %v\n", err)
				return 3
			}
			pid := cmd.Process.Pid
			_ = cmd.Process.Release()
			emit(fmt.Sprintf(`{"type":"fake_detached_writer","pid":%d}`, pid))
		case "fake_exit":
			code := 0
			_, _ = fmt.Sscan(frame.Message, &code)
			return code
		case "fake_die":
			_ = syscall.Kill(os.Getpid(), syscall.SIGKILL)
		}
	}
	return 0
}

type fakeScript struct {
	actions []string
	holds   int
}

func readScript(path string) (fakeScript, error) {
	if path == "" {
		return fakeScript{}, nil
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return fakeScript{}, fmt.Errorf("read the script: %w", err)
	}
	var script fakeScript
	for line := range strings.Lines(string(body)) {
		if line = strings.TrimSpace(line); line != "" {
			script.actions = append(script.actions, line)
			if line == "await-get-state" {
				script.holds++
			}
		}
	}
	return script, nil
}

type fakeHolds struct {
	mu      sync.Mutex
	changed *sync.Cond
	left    int
	held    []string
	taken   int
	goes    int
}

func (h *fakeHolds) hold(id string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.left == 0 {
		return false
	}
	h.left--
	h.held = append(h.held, id)
	h.taken++
	h.changed.Broadcast()
	return true
}

func (h *fakeHolds) wentOn() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.goes++
	h.changed.Broadcast()
}

func (h *fakeHolds) await(done func() bool) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for !done() {
		h.changed.Wait()
	}
}

func runScript(actions []string, holds *fakeHolds, emit func(...string)) error {
	progress, err := os.OpenFile(os.Getenv("FAKE_OMP_PROGRESS"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open the progress file: %w", err)
	}
	awaited, went := 0, 0
	var rest []string
	for _, action := range actions {
		f := strings.Fields(action)
		switch {
		case f[0] == "ready" && len(f) == 1:
			emit(`{"type":"ready","protocolVersion":1}`)
		case f[0] == "claude-init":
			emit(`{"type":"legion_claude_initialized"}`)
			emit(`{"type":"after_init"}`)
		case f[0] == "end" && (len(f) == 3 || len(f) == 4 && f[3] == "error"):
			stopReason := "stop"
			if len(f) == 4 {
				stopReason = "error"
			}
			emit(string(messageEnd(f[1], f[2], stopReason, 0)))
		case f[0] == "end-as" && len(f) == 4:
			emit(string(roleMessageEnd(f[1], f[2], f[3], "stop", 0)))
		case f[0] == "set-model" && len(f) == 3:
			emit(fmt.Sprintf(`{"type":"legion_set_model","provider":%q,"id":%q}`, f[1], f[2]))
		case (f[0] == "end-chunked" || f[0] == "end-chunked-half") && len(f) == 4:
			size, err := strconv.Atoi(f[3])
			if err != nil {
				return fmt.Errorf("%q: %w", action, err)
			}
			chunks := chunkLines(messageEnd(f[1], f[2], "stop", size))
			if f[0] == "end-chunked" {
				emit(chunks...)
				break
			}
			emit(chunks[:len(chunks)/2]...)
			rest = chunks[len(chunks)/2:]
		case f[0] == "agent-end-chunked-half" && len(f) == 1:
			chunks := chunkedAgentEnd()
			emit(chunks[:len(chunks)/2]...)
			rest = chunks[len(chunks)/2:]
		case f[0] == "end-chunked-rest" && len(f) == 1:
			emit(rest...)
			rest = nil
		case f[0] == "await-get-state" && len(f) == 1:
			awaited++
			holds.await(func() bool { return holds.taken >= awaited })
		case f[0] == "answer-held" && len(f) == 2:
			holds.mu.Lock()
			if len(holds.held) == 0 {
				holds.mu.Unlock()
				return fmt.Errorf("%q: no get_state is held", action)
			}
			id := holds.held[0]
			holds.held = holds.held[1:]
			holds.mu.Unlock()
			emit(stateAnswer(id, f[1], 0)...)
		case f[0] == "await-go" && len(f) == 1:
			went++
			holds.await(func() bool { return holds.goes >= went })
		case f[0] == "models" && len(f) == 2:
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return fmt.Errorf("%q: %w", action, err)
			}
			for i := range n {
				emit(string(messageEnd("acme", fmt.Sprintf("model-%02d", i), "stop", 0)))
			}
		case f[0] == "noise" && len(f) == 2:
			n, err := strconv.Atoi(f[1])
			if err != nil {
				return fmt.Errorf("%q: %w", action, err)
			}
			for i := 1; i <= n; i++ {
				emit(noiseLine(i))
			}
		case f[0] == "exit" && len(f) == 2:
			code, err := strconv.Atoi(f[1])
			if err != nil {
				return fmt.Errorf("%q: %w", action, err)
			}
			os.Exit(code)
		default:
			return fmt.Errorf("the script's action %q is not one the fake knows", action)
		}
		if _, err := fmt.Fprintln(progress, action); err != nil {
			return fmt.Errorf("record the action %q: %w", action, err)
		}
	}
	return nil
}

func noiseLine(n int) string {
	return fmt.Sprintf("fake noise %d: a line that is not JSON", n)
}

func messageEnd(provider, model, stopReason string, size int) []byte {
	return roleMessageEnd("assistant", provider, model, stopReason, size)
}

func roleMessageEnd(role, provider, model, stopReason string, size int) []byte {
	head := fmt.Sprintf(`{"type":"message_end","message":{"role":%q,"provider":%q,"model":%q,"stopReason":%q,"content":[{"type":"text","text":"`, role, provider, model, stopReason)
	const tail = `"}]}}`
	text := "done"
	if size > 0 {
		text = strings.Repeat("x", size-len(head)-len(tail))
	}
	return []byte(head + text + tail)
}

func stateAnswer(id, model string, size int) []string {
	data := map[string]any{"isStreaming": false}
	if provider, name, ok := strings.Cut(model, "/"); ok {
		data["model"] = map[string]string{"provider": provider, "id": name}
	}
	answer := map[string]any{"type": "response", "id": id, "command": "get_state", "success": true, "data": data}
	line, err := json.Marshal(answer)
	if err != nil {
		panic(err)
	}
	if size > len(line) {
		data["pad"] = ""
		bare, err := json.Marshal(answer)
		if err != nil {
			panic(err)
		}
		data["pad"] = strings.Repeat("x", size-len(bare))
		if line, err = json.Marshal(answer); err != nil {
			panic(err)
		}
	}
	if len(line) < shimwire.MaxFrameBytes {
		return []string{string(line)}
	}
	return chunkLines(line)
}

func chunkedAgentEnd() []string {
	return chunkLines([]byte(`{"type":"agent_end","messages":[{"pad":"` + strings.Repeat("x", 2<<20) + `"}]}`))
}

var fakeChunkIDs atomic.Int64

func chunkLines(frame []byte) []string {
	chunks, err := shimwire.SplitChunks(fmt.Sprintf("fake-chunk-%d", fakeChunkIDs.Add(1)), frame)
	if err != nil {
		panic(err)
	}
	lines := make([]string, len(chunks))
	for i, chunk := range chunks {
		line, err := json.Marshal(chunk)
		if err != nil {
			panic(err)
		}
		lines[i] = string(line)
	}
	return lines
}

type omp struct {
	marker, log, progress string
	env                   []string
}

func newOMP(t *testing.T, env ...string) *omp {
	t.Helper()
	dir := t.TempDir()
	o := &omp{marker: filepath.Join(dir, "started"), log: filepath.Join(dir, "stdin.ndjson"), progress: filepath.Join(dir, "progress")}
	o.env = append(os.Environ(), fakeOMPEnv+"=1", "FAKE_OMP_MARKER="+o.marker, "FAKE_OMP_LOG="+o.log, "FAKE_OMP_PROGRESS="+o.progress)
	o.env = append(o.env, env...)
	return o
}

func scripted(t *testing.T, model string, actions ...string) *omp {
	t.Helper()
	script := filepath.Join(t.TempDir(), "script")
	if err := os.WriteFile(script, []byte(strings.Join(actions, "\n")+"\n"), 0o600); err != nil {
		t.Fatalf("write the fake OMP's script: %v", err)
	}
	return newOMP(t, "FAKE_OMP_SCRIPT="+script, "FAKE_OMP_MODEL="+model)
}

func (o *omp) awaitProgress(t *testing.T, n int) {
	t.Helper()
	done := func() int {
		body, _ := os.ReadFile(o.progress)
		return strings.Count(string(body), "\n")
	}
	testwait.Until(t, fmt.Sprintf("the fake OMP's script to do %d actions", n), func() (string, bool) {
		got := done()
		return fmt.Sprintf("%d actions done", got), got >= n
	})
}

func (o *omp) started() bool {
	_, err := os.Stat(o.marker)
	return err == nil
}

func (o *omp) environment(t *testing.T) map[string]string {
	t.Helper()
	testwait.Eventually(t, "the fake OMP to start and record its environment", o.started)
	body, err := os.ReadFile(o.marker)
	if err != nil {
		t.Fatalf("read the fake OMP's environment: %v", err)
	}
	env := map[string]string{}
	for _, entry := range strings.Split(string(body), "\n") {
		if name, value, ok := strings.Cut(entry, "="); ok {
			env[name] = value
		}
	}
	return env
}

func (o *omp) received(t *testing.T) []shimwire.Frame {
	t.Helper()
	body, err := os.ReadFile(o.log)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatalf("read the fake OMP's stdin record: %v", err)
	}
	var frames []shimwire.Frame
	for line := range bytes.Lines(body) {
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode a line the fake OMP read: %v", err)
		}
		frames = append(frames, frame)
	}
	return frames
}

type fakeClock struct {
	*clocktest.Fake
	mu       sync.Mutex
	waits    []clockWait
	taken    int
	released bool
}

type clockWait struct {
	clock *fakeClock
	d     time.Duration
	at    time.Time
}

func newClock() *fakeClock {
	return &fakeClock{Fake: clocktest.New(time.Date(2026, 9, 22, 12, 0, 0, 0, time.UTC))}
}

func (c *fakeClock) After(d time.Duration) <-chan time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.released {
		fired := make(chan time.Time, 1)
		fired <- c.Now()
		return fired
	}
	c.waits = append(c.waits, clockWait{clock: c, d: d, at: c.Now().Add(d)})
	return c.Fake.After(d)
}

func (c *fakeClock) nextAny(t *testing.T, what string) clockWait {
	t.Helper()
	testwait.Until(t, "the shim to wait "+what, func() ([]time.Duration, bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		asked := make([]time.Duration, len(c.waits))
		for i, w := range c.waits {
			asked[i] = w.d
		}
		return asked, len(c.waits) > c.taken
	})
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.waits[c.taken]
	c.taken++
	return w
}

func (c *fakeClock) next(t *testing.T, d time.Duration) clockWait {
	t.Helper()
	w := c.nextAny(t, fmt.Sprintf("%v", d))
	if w.d != d {
		t.Fatalf("the shim waited %v, want %v", w.d, d)
	}
	return w
}

func (w clockWait) elapse() {
	c := w.clock
	c.mu.Lock()
	defer c.mu.Unlock()
	c.Advance(max(w.at.Sub(c.Now()), 0))
}

func (c *fakeClock) release() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.released = true
	if armed := c.Armed(); len(armed) > 0 {
		c.Advance(max(armed[len(armed)-1].Sub(c.Now()), 0))
	}
}

func (c *fakeClock) idle(t *testing.T) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.waits) > c.taken {
		t.Fatalf("the shim waited %v; it should not have waited at all", c.waits[c.taken].d)
	}
}

type syncBuffer struct {
	testlog.Buffer
}

func newSyncBuffer() *syncBuffer { return &syncBuffer{} }

func (b *syncBuffer) count(substr string) int {
	n := 0
	for line := range strings.Lines(b.String()) {
		if strings.Contains(line, substr) {
			n++
		}
	}
	return n
}

func (b *syncBuffer) await(t *testing.T, substr string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the shim to log %q %d time(s)", substr, n), func() (string, bool) {
		return "log: " + b.String(), b.count(substr) >= n
	})
}

func (b *syncBuffer) awaitLine(t *testing.T, line string, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the shim to log the line %q %d time(s)", line, n), func() (string, bool) {
		got := 0
		for l := range strings.Lines(b.String()) {
			if strings.TrimSpace(l) == line {
				got++
			}
		}
		return "log: " + b.String(), got >= n
	})
}

type running struct {
	cancel  context.CancelFunc
	done    chan struct{}
	code    int
	failure error
	log     *syncBuffer
}

func run(t *testing.T, cfg shim.Config, clock *fakeClock) *running {
	t.Helper()
	r := &running{done: make(chan struct{}), log: newSyncBuffer()}
	cfg.Log = r.log
	cfg.Clock = clock
	var ctx context.Context
	ctx, r.cancel = context.WithCancel(context.Background())
	go func() {
		r.code, r.failure = shim.Run(ctx, cfg)
		close(r.done)
	}()
	t.Cleanup(func() {
		clock.release()
		r.cancel()
		r.awaitExit(t)
	})
	return r
}

func (r *running) awaitExit(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the shim to exit", func() (string, bool) {
		return "log: " + r.log.String(), r.exited()
	})
}

func (r *running) stop(t *testing.T) {
	t.Helper()
	r.cancel()
	r.awaitExit(t)
}

func (r *running) err() string {
	if r.failure == nil {
		return ""
	}
	return r.failure.Error()
}

func (r *running) wait(t *testing.T) int {
	t.Helper()
	r.awaitExit(t)
	if r.failure != nil {
		t.Fatalf("shim.Run: %v; log:\n%s", r.failure, r.log)
	}
	return r.code
}

func (r *running) exited() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

type stub struct {
	ln   net.Listener
	path string
}

func socketPath(t *testing.T) string {
	t.Helper()
	return testtmp.Socket(t, "s")
}

func listen(t *testing.T, path string) *stub {
	t.Helper()
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("listen on %s: %v", path, err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return &stub{ln: ln, path: path}
}

func (s *stub) accept(t *testing.T) *peer {
	t.Helper()
	accepted := make(chan net.Conn, 1)
	go func() {
		conn, err := s.ln.Accept()
		if err == nil {
			accepted <- conn
		}
	}()
	conn := testwait.Receive(t, "the shim to dial the listener", accepted)
	t.Cleanup(func() { _ = conn.Close() })
	return &peer{conn: conn, r: shimwire.NewReader(conn), w: shimwire.NewWriter(conn)}
}

type peer struct {
	conn   net.Conn
	r      *shimwire.Reader
	w      *shimwire.Writer
	chunks shimwire.Reassembler
	last   []byte
	ahead  chan []byte
}

func (p *peer) next(t *testing.T) shimwire.Frame {
	t.Helper()
	frame, ok := p.read(t)
	if !ok {
		t.Fatal("the shim closed the stream before its next frame")
	}
	return frame
}

func (p *peer) readAhead(t *testing.T) {
	t.Helper()
	if err := p.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatalf("clear the read deadline: %v", err)
	}
	lines := make(chan []byte, 1<<12)
	p.ahead = lines
	go func() {
		defer close(lines)
		for {
			line, err := p.r.ReadLine()
			if err != nil {
				return
			}
			lines <- bytes.Clone(line)
		}
	}()
}

func (p *peer) read(t *testing.T) (shimwire.Frame, bool) {
	t.Helper()
	line, ok := p.readLine(t)
	if !ok {
		return nil, false
	}
	p.last = bytes.Clone(line)
	frame, err := shimwire.Decode(line)
	if err != nil {
		t.Fatalf("decode a frame from the shim: %v", err)
	}
	return frame, true
}

func (p *peer) readLine(t *testing.T) ([]byte, bool) {
	t.Helper()
	if p.ahead != nil {
		select {
		case line, ok := <-p.ahead:
			return line, ok
		case <-testwait.Context(t).Done():
			t.Fatal("the shim wrote no frame before the shared wait gave up")
			return nil, false
		}
	}
	deadline, _ := testwait.Context(t).Deadline()
	if err := p.conn.SetReadDeadline(deadline); err != nil {
		t.Fatalf("set a read deadline: %v", err)
	}
	line, err := p.r.ReadLine()
	if errors.Is(err, io.EOF) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("read a frame from the shim: %v", err)
	}
	return line, true
}

func (p *peer) nextWhole(t *testing.T) shimwire.Frame {
	t.Helper()
	frame, ok := p.readWhole(t)
	if !ok {
		t.Fatal("the shim closed the stream before its next frame")
	}
	return frame
}

func (p *peer) readWhole(t *testing.T) (shimwire.Frame, bool) {
	t.Helper()
	for {
		frame, ok := p.read(t)
		if !ok {
			if err := p.chunks.Interrupt(); err != nil {
				t.Fatalf("the shim closed the stream inside a chunk sequence: %v", err)
			}
			return nil, false
		}
		chunk, isChunk := frame.(shimwire.RPCChunk)
		if !isChunk {
			if err := p.chunks.Interrupt(); err != nil {
				t.Fatalf("the shim wrote a %s frame inside a chunk sequence, so the daemon's reader drops it: %v", frame.FrameType(), err)
			}
			return frame, true
		}
		whole, err := p.chunks.Push(chunk)
		if err != nil {
			t.Fatalf("the shim wrote a chunk sequence the daemon's reader drops: %v", err)
		}
		if whole == nil {
			continue
		}
		joined, err := shimwire.Decode(whole)
		if err != nil {
			t.Fatalf("decode a frame of %d bytes joined from chunks: %v", len(whole), err)
		}
		return joined, true
	}
}

func (p *peer) expect(t *testing.T, want shimwire.Frame) {
	t.Helper()
	if got := p.next(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("the shim sent %#v, want %#v", got, want)
	}
}

func (p *peer) expectRaw(t *testing.T, typ string) shimwire.Raw {
	t.Helper()
	frame := p.next(t)
	raw, ok := frame.(shimwire.Raw)
	if !ok || raw.Type != typ {
		t.Fatalf("the shim sent %#v, want a %s frame", frame, typ)
	}
	return raw
}

func (p *peer) send(t *testing.T, frame shimwire.Frame) {
	t.Helper()
	if err := p.w.WriteFrame(frame); err != nil {
		t.Fatalf("write a %s frame to the shim: %v", frame.FrameType(), err)
	}
}

func (p *peer) sendLine(t *testing.T, line string) {
	t.Helper()
	if err := p.w.WriteLine([]byte(line)); err != nil {
		t.Fatalf("write %s to the shim: %v", line, err)
	}
}

func (p *peer) expectHello(t *testing.T) {
	t.Helper()
	frame := p.next(t)
	hello, ok := frame.(shimwire.Hello2)
	if !ok || hello.BootToken != bootToken {
		t.Fatalf("the shim's first frame was %#v, want hello2 with boot token %q", frame, bootToken)
	}
}

func (p *peer) open(t *testing.T) int {
	t.Helper()
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	return readyPID(t, p.expectRaw(t, "fake_ready"))
}

func readyPID(t *testing.T, raw shimwire.Raw) int {
	t.Helper()
	var ready struct{ PID int }
	if err := json.Unmarshal(raw.JSON, &ready); err != nil || ready.PID == 0 {
		t.Fatalf("the fake OMP's ready frame %s carries no pid: %v", raw.JSON, err)
	}
	return ready.PID
}

func config(t *testing.T, path string, o *omp) shim.Config {
	return shim.Config{
		Network:   "unix",
		Address:   path,
		BootToken: bootToken,
		Argv:      []string{fakeOMPCopy(t)},
		Env:       o.env,
		Grace:     grace,
	}
}

func frameTypes(frames []shimwire.Frame) []string {
	types := make([]string, len(frames))
	for i, frame := range frames {
		types[i] = frame.FrameType()
	}
	return types
}

func TestOMPIsSpawnedOnlyAfterTheHelloAck(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	sh := run(t, config(t, path, child), newClock())

	p := daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.Prompt{ID: "early", DeliveryID: "d0", Message: "not yet"})
	sh.log.await(t, "ignoring a frame received before hello_ack", 1)
	if child.started() || sh.log.count("[worker-shim] spawned ") != 0 {
		t.Fatalf("OMP was spawned before the daemon acked the hello; log:\n%s", sh.log)
	}

	p.send(t, shimwire.HelloAck{})
	p.expectRaw(t, "fake_ready")
	p.send(t, shimwire.GetState{ID: "probe"})
	if raw := p.next(t).(shimwire.Response); raw.ID != "probe" {
		t.Fatalf("the probe was answered as %#v", raw)
	}
	if got := frameTypes(child.received(t)); !reflect.DeepEqual(got, []string{shimwire.TypeGetState}) {
		t.Fatalf("OMP read %v; the pre-ack prompt must never reach it", got)
	}
}

func TestPreparedShimRedialsAfterAckWithoutStartingAnotherClient(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, "ready")
	cfg := config(t, path, child)
	cfg.HarnessReadyPath = filepath.Join(t.TempDir(), shimwire.HarnessReadyDir)
	clock := newClock()
	sh := run(t, cfg, clock)
	p := daemon.accept(t)
	p.expectHello(t)
	if _, err := os.Stat(cfg.HarnessReadyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ready before the boot credential was accepted: %v", err)
	}
	p.send(t, shimwire.HelloAck{})
	p.expectRaw(t, "fake_ready")
	p.expectRaw(t, "ready")
	if info, err := os.Stat(cfg.HarnessReadyPath); err != nil || !info.IsDir() {
		t.Fatalf("the launcher received no readiness signal: %v", err)
	}
	// The publisher disappears after acknowledging this client. The first
	// redial cannot authenticate while startup is waiting for the launcher.
	_ = p.conn.Close()
	p = daemon.accept(t)
	p.expectHello(t)
	_ = p.conn.Close()
	clock.next(t, 200*time.Millisecond).elapse()
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "probe"})
	if raw := p.next(t).(shimwire.Response); raw.ID != "probe" {
		t.Fatalf("the probe was answered as %#v", raw)
	}
	if !child.started() || sh.log.count("[worker-shim] spawned ") != 1 {
		t.Fatal("recovered stream did not retain exactly one client")
	}
}

func TestReplacementSignalsReadinessOnlyAfterTheAgentIsReady(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, "ready")
	cfg := config(t, path, child)
	cfg.HarnessReadyPath = filepath.Join(t.TempDir(), shimwire.HarnessReadyDir)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.expectHello(t)
	if _, err := os.Stat(cfg.HarnessReadyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("ready before the boot credential was accepted: %v", err)
	}
	p.send(t, shimwire.HelloAck{})
	p.expectRaw(t, "fake_ready")
	p.expectRaw(t, "ready")
	if info, err := os.Stat(cfg.HarnessReadyPath); err != nil || !info.IsDir() {
		t.Fatalf("the launcher received no readiness signal: %v", err)
	}
}

func TestPreparedClaudeSignalsOnlyTheAuthenticatedLauncher(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := scripted(t, modelA, "claude-init")
	cfg := config(t, path, child)
	cfg.HarnessReadyPath = filepath.Join(t.TempDir(), shimwire.HarnessReadyDir)
	run(t, cfg, newClock())
	p := daemon.accept(t)
	p.expectHello(t)
	if _, err := os.Stat(cfg.HarnessReadyPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("signaled before credential acceptance")
	}
	p.send(t, shimwire.HelloAck{})
	p.expectRaw(t, "fake_ready")
	p.expectRaw(t, "after_init")
	if info, err := os.Stat(cfg.HarnessReadyPath); err != nil || !info.IsDir() {
		t.Fatal("no private launcher receipt", err)
	}
	if got := frameTypes(child.received(t)); len(got) != 0 {
		t.Fatalf("bridge initialization triggered an agent totals query: %v", got)
	}
}

const theTag = "leak-check-v15"

var installedFiles = map[string]string{
	leakguardtest.CheckName:    "#!/bin/sh\n" + leakguardtest.AnswersHelp(os.DevNull),
	leakguardtest.ProgramName:  leakguardtest.Program,
	leakguardtest.ReadmeName:   leakguardtest.Readme,
	leakguardtest.MustPassName: leakguardtest.MustPass,
}

var theChecker = leakguard.CheckerVar + "=" + func() string {
	digest, err := leakguard.Manifest(theTag, func(name string) ([]byte, error) { return []byte(installedFiles[name]), nil })
	if err != nil {
		panic(err)
	}
	return digest
}()

func installedCheck(t *testing.T, tag string) string {
	t.Helper()
	members := map[string]leakguardtest.Member{}
	for name, body := range installedFiles {
		mode := int64(0o644)
		if name == leakguardtest.CheckName {
			mode = 0o755
		}
		members[name] = leakguardtest.Member{Body: body, Mode: mode}
	}
	raw := leakguardtest.GitHubTarball(t, members)
	body, _, err := leakguard.PackTarballManifest(tag, bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "leak-check")
	ctx := testwait.Context(t)
	if _, err := leakguard.InstallServed(ctx, leakguard.ServedInstall{Dir: dir, BuildDir: t.TempDir(), Tag: tag, Body: body, Start: procgroup.NoReaper}); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestAnInstallOfThePinStartsTheAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		already string
		want    func(dir string) string
	}{
		{"the environment names none, so the installed check is what the child is told", "",
			func(dir string) string { return filepath.Join(dir, leakguardtest.CheckName) }},
		{"the environment names one, so the daemon's value is what the child is told", "/opt/another/public-leak-check.sh",
			func(string) string { return "/opt/another/public-leak-check.sh" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			extra := []string{leakguard.TagVariable + "=" + theTag, theChecker}
			if tc.already != "" {
				extra = append(extra, leakguard.CheckVar+"="+tc.already)
			}
			child := newOMP(t, extra...)
			cfg := config(t, path, child)
			cfg.LeakCheckDir = installedCheck(t, theTag)
			sh := run(t, cfg, newClock())

			daemon.accept(t).open(t)
			if got, want := child.environment(t)[leakguard.CheckVar], tc.want(cfg.LeakCheckDir); got != want {
				t.Errorf("the child was told %s=%q, want %q; log:\n%s", leakguard.CheckVar, got, want, sh.log)
			}
			line := "[worker-shim] the shared public leak check " + theTag + " the pod's launcher installed is at " +
				filepath.Join(cfg.LeakCheckDir, leakguardtest.CheckName)
			if sh.log.count(line) != 1 {
				t.Errorf("the shim did not log %q once; log:\n%s", line, sh.log)
			}
		})
	}
}

func TestAnInstallThatIsNotThePinsStartsNoAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		dir  func(t *testing.T) string
		want []string
	}{
		{"an absent install", func(t *testing.T) string { return filepath.Join(t.TempDir(), "leak-check") },
			[]string{"LEAK CHECK SETUP ERROR", leakguard.TagVariable + "=" + theTag, "installed no check"}},
		{"an install of another tag", func(t *testing.T) string { return installedCheck(t, "leak-check-v14") },
			[]string{"LEAK CHECK SETUP ERROR", leakguard.TagVariable + "=" + theTag, "is of leak-check-v14"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, leakguard.TagVariable+"="+theTag, theChecker)
			cfg := config(t, path, child)
			cfg.LeakCheckDir = tc.dir(t)
			sh := run(t, cfg, newClock())

			p := daemon.accept(t)
			p.expectHello(t)
			p.send(t, shimwire.HelloAck{})
			sh.awaitExit(t)
			if sh.code != 1 {
				t.Errorf("the shim ended %d, want 1", sh.code)
			}
			for _, want := range tc.want {
				if !strings.Contains(sh.err(), want) {
					t.Errorf("the shim ended with %q, want it to name %q", sh.err(), want)
				}
			}
			if child.started() {
				t.Error("the agent was started with no install of the pin")
			}
		})
	}
}

func TestWithNoPinOrNoCheckerTheAgentStartsWithNoInstall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		env  []string
	}{
		{"no pin", nil},
		{"the pin and no checker", []string{leakguard.TagVariable + "=" + theTag}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, tc.env...)
			cfg := config(t, path, child)
			cfg.LeakCheckDir = filepath.Join(t.TempDir(), "leak-check")
			sh := run(t, cfg, newClock())

			daemon.accept(t).open(t)
			if got, ok := child.environment(t)[leakguard.CheckVar]; ok {
				t.Errorf("the child was told %s=%q, want no check named by the shim; log:\n%s", leakguard.CheckVar, got, sh.log)
			}
			if sh.log.count("the shared public leak check") != 0 {
				t.Errorf("the shim logged an install it should not have read; log:\n%s", sh.log)
			}
		})
	}
}

func TestTheCodegraphWarmUpStartsOnTheChildsFirstFrameOnce(t *testing.T) {
	t.Parallel()
	const workspace = "/legion/workspaces/acme/widgets/widgets-7"
	path := socketPath(t)
	daemon := listen(t, path)
	hold := socketPath(t)
	ready := listen(t, hold)
	child := newOMP(t, "LEGION_WORKSPACE="+workspace, "FAKE_OMP_HOLD_READY="+hold)
	var mu sync.Mutex
	var warmed []string
	calls := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(warmed)
	}
	cfg := config(t, path, child)
	cfg.WarmCodegraph = func(_ context.Context, _ procgroup.Starter, dir string, _ time.Time) {
		mu.Lock()
		defer mu.Unlock()
		warmed = append(warmed, dir)
	}
	sh := run(t, cfg, newClock())

	p := daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	sh.log.await(t, "[worker-shim] spawned ", 1)
	gate := ready.accept(t)
	if !child.started() {
		t.Fatal("the fake OMP reached the ready gate before recording that it started")
	}
	if got := calls(); len(got) != 0 {
		t.Fatalf("the warm-up started at the spawn, before the child wrote anything: %v", got)
	}
	if err := gate.conn.Close(); err != nil {
		t.Fatal(err)
	}
	p.expectRaw(t, "fake_ready")
	testwait.Until(t, "the warm-up to start after the child's first frame", func() (string, bool) {
		return "log: " + sh.log.String(), len(calls()) > 0
	})
	if got := calls(); !slices.Equal(got, []string{workspace}) {
		t.Fatalf("the warm-up was started with %v, want once with %q", got, workspace)
	}

	p.send(t, shimwire.Prompt{ID: "p1", DeliveryID: "d1", Message: "go"})
	p.expect(t, shimwire.Response{ID: "p1", Command: "prompt", Success: true})
	p.expect(t, shimwire.AgentStart{})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
	_ = p.conn.Close()
	sh.log.await(t, "reconnecting", 1)
	p = daemon.accept(t)
	p.expectHello(t)
	p.send(t, shimwire.HelloAck{})
	p.send(t, shimwire.GetState{ID: "probe"})
	if raw := p.next(t).(shimwire.Response); raw.ID != "probe" {
		t.Fatalf("the probe was answered as %#v", raw)
	}
	if got := calls(); !slices.Equal(got, []string{workspace}) {
		t.Fatalf("later frames and a redial started the warm-up again: %v", got)
	}

	t.Run("nothing runs without the hook", func(t *testing.T) {
		path := socketPath(t)
		daemon := listen(t, path)
		child := newOMP(t, "LEGION_WORKSPACE="+workspace)
		sh := run(t, config(t, path, child), newClock())
		p := daemon.accept(t)
		p.open(t)
		p.send(t, shimwire.GetState{ID: "probe"})
		if raw := p.next(t).(shimwire.Response); raw.ID != "probe" {
			t.Fatalf("the probe was answered as %#v", raw)
		}
		if sh.log.count("warm-up") != 0 {
			t.Fatalf("a shim with no hook said something of a warm-up; log:\n%s", sh.log)
		}
	})
}

func TestTheShimTellsItsAgentWhetherItBuildsTheWorkspacesIndex(t *testing.T) {
	t.Parallel()
	const told = "LEGION_WARM_CODEGRAPH"
	for _, tc := range []struct {
		name      string
		warms     bool
		inherited bool
		want      string
	}{
		{name: "a shim that builds the index", warms: true, want: "1"},
		{name: "a shim that builds none, started with the variable set", inherited: true, want: "unset"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, "LEGION_WORKSPACE="+t.TempDir())
			if tc.inherited {
				child.env = append(child.env, told+"=1")
			}
			cfg := config(t, path, child)
			if tc.warms {
				cfg.WarmCodegraph = func(context.Context, procgroup.Starter, string, time.Time) {}
			}
			sh := run(t, cfg, newClock())
			p := daemon.accept(t)
			p.open(t)
			value, set := child.environment(t)[told]
			if !set {
				value = "unset"
			}
			if value != tc.want {
				t.Errorf("the agent was started with %s %q, want %q", told, value, tc.want)
			}
			sh.stop(t)
		})
	}
}

func TestTheShimEndsOnlyOnceAnInFlightWarmUpHasReturned(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t, "LEGION_WORKSPACE=/legion/workspaces/acme/widgets/widgets-7", "FAKE_OMP_IGNORE_SIGTERM=1")
	ended, release := make(chan struct{}), make(chan struct{})
	cfg := config(t, path, child)
	cfg.StopGrace = grace + 500*time.Millisecond
	cfg.WarmCodegraph = func(ctx context.Context, _ procgroup.Starter, _ string, _ time.Time) {
		<-ctx.Done()
		close(ended)
		<-release
	}
	clock := newClock()
	sh := run(t, cfg, clock)
	p := daemon.accept(t)
	p.open(t)

	p.send(t, shimwire.Shutdown{})
	p.expectRaw(t, "fake_sigterm")
	expired := clock.next(t, grace)
	testwait.Receive(t, "the warm-up's context to end when the child was told to stop", ended)
	expired.elapse()
	clock.next(t, shim.MinWarmUpDrain)
	select {
	case <-sh.done:
		t.Fatalf("Run returned with the warm-up still running; log:\n%s", sh.log)
	default:
	}
	close(release)
	if code := sh.wait(t); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("the shim exited %d, want the child's %d", code, 128+int(syscall.SIGKILL))
	}
}

func TestTheWaitForTheWarmUpIsBoundedByTheStopGrace(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t, "LEGION_WORKSPACE=/legion/workspaces/acme/widgets/widgets-7")
	cfg := config(t, path, child)
	cfg.StopGrace = grace + 500*time.Millisecond
	never := make(chan struct{})
	cfg.WarmCodegraph = func(ctx context.Context, _ procgroup.Starter, _ string, _ time.Time) { <-never }
	defer close(never)
	clock := newClock()
	sh := run(t, cfg, clock)
	p := daemon.accept(t)
	p.open(t)

	p.send(t, shimwire.Shutdown{})
	clock.next(t, grace)
	clock.next(t, shim.MinWarmUpDrain).elapse()
	if code := sh.wait(t); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("the shim exited %d, want the child's %d", code, 128+int(syscall.SIGTERM))
	}
	if sh.log.count(fmt.Sprintf("the CodeGraph warm-up is still running %v", shim.MinWarmUpDrain)) != 1 {
		t.Fatalf("the shim left without saying the warm-up still ran %v; log:\n%s", shim.MinWarmUpDrain, sh.log)
	}
}

func TestARefusedHelloIsRedialledWithBackoffAndNeverSpawnsOMP(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	child := newOMP(t)
	clock := newClock()
	sh := run(t, config(t, path, child), clock)

	clock.next(t, 200*time.Millisecond).elapse()
	last := clock.next(t, 400*time.Millisecond)
	daemon := listen(t, path)
	last.elapse()
	for _, want := range []time.Duration{800, 1600, 3200, 5000, 5000, 5000} {
		p := daemon.accept(t)
		p.expectHello(t)
		_ = p.conn.Close()
		clock.next(t, want*time.Millisecond).elapse()
	}
	if child.started() || sh.log.count("[worker-shim] spawned ") != 0 {
		t.Fatalf("OMP was spawned although the daemon never acked a hello; log:\n%s", sh.log)
	}

	daemon.accept(t).expectHello(t)
	sh.cancel()
	if code := sh.wait(t); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("the shim exited %d, want %d", code, 128+int(syscall.SIGTERM))
	}
	if child.started() || sh.log.count("[worker-shim] spawned ") != 0 {
		t.Fatalf("OMP was spawned by a shim told to stop before any ack; log:\n%s", sh.log)
	}
}

func TestAnAckedConnectionResetsTheBackoff(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	child := newOMP(t)
	clock := newClock()
	run(t, config(t, path, child), clock)

	clock.next(t, 200*time.Millisecond).elapse()
	clock.next(t, 400*time.Millisecond).elapse()
	last := clock.next(t, 800*time.Millisecond)
	daemon := listen(t, path)
	last.elapse()
	p := daemon.accept(t)
	p.open(t)

	_ = p.conn.Close()
	p = daemon.accept(t)
	p.expectHello(t)
	clock.idle(t)
	_ = p.conn.Close()
	clock.next(t, 200*time.Millisecond)
}

func TestFramesFromADroppedConnectionReplayInOrderAfterTheNextAck(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	clock := newClock()
	sh := run(t, config(t, path, child), clock)
	p := daemon.accept(t)
	pid := p.open(t)

	for round := 1; round <= 2; round++ {
		_ = p.conn.Close()
		sh.log.await(t, "reconnecting", round)
		if err := syscall.Kill(pid, syscall.SIGUSR1); err != nil {
			t.Fatalf("signal the fake OMP: %v", err)
		}
		sh.log.awaitLine(t, "agent_end", round)

		p = daemon.accept(t)
		p.expectHello(t)
		p.send(t, shimwire.HelloAck{})
		for want := 201; want < 1200; want++ {
			var frame struct{ N int }
			if err := json.Unmarshal(p.expectRaw(t, "fake_frame").JSON, &frame); err != nil {
				t.Fatalf("decode a replayed frame: %v", err)
			}
			if frame.N != want {
				t.Fatalf("round %d replayed frame %d where frame %d was due", round, frame.N, want)
			}
		}
		p.expect(t, shimwire.AgentEnd{TurnEnd: uint64(round)})
	}
	if got := sh.log.count("the oldest frames beyond the newest 1000 lines that wait for the daemon are dropped"); got != 1 {
		t.Fatalf("the backlog overflow was logged %d times, want once for the shim's life; log:\n%s", got, sh.log)
	}
	clock.idle(t)
}

func TestATurnEndTheDaemonHasNotAcknowledgedIsSentAgainAfterTheNextHelloAck(t *testing.T) {
	t.Parallel()
	acks := shimwire.HelloAck{TurnEndAcks: true}
	older := shimwire.HelloAck{}
	type link struct {
		t      *testing.T
		daemon *stub
		sh     *running
		p      *peer
		round  int
	}
	start := func(t *testing.T, ack shimwire.HelloAck) (*link, *omp) {
		path := socketPath(t)
		daemon := listen(t, path)
		child := newOMP(t)
		sh := run(t, config(t, path, child), newClock())
		p := daemon.accept(t)
		p.expectHello(t)
		p.send(t, ack)
		p.expectRaw(t, "fake_ready")
		return &link{t: t, daemon: daemon, sh: sh, p: p}, child
	}
	redial := func(l *link, ack shimwire.HelloAck) {
		l.t.Helper()
		_ = l.p.conn.Close()
		l.round++
		l.sh.log.await(l.t, "reconnecting", l.round)
		l.p = l.daemon.accept(l.t)
		l.p.expectHello(l.t)
		l.p.send(l.t, ack)
	}
	sendsNoTurnEnd := func(l *link, what string) {
		l.t.Helper()
		l.p.send(l.t, shimwire.GetState{ID: "probe"})
		frame := l.p.next(l.t)
		if got, ok := frame.(shimwire.Response); !ok || got.ID != "probe" {
			l.t.Fatalf("the shim sent %#v first, want the answer to the probe: %s", frame, what)
		}
	}
	turn := func(l *link, id, delivery string) {
		l.t.Helper()
		l.p.send(l.t, shimwire.Prompt{ID: id, DeliveryID: delivery, Message: "hold"})
		l.p.expect(l.t, shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true})
		l.p.expect(l.t, shimwire.AgentStart{})
	}

	t.Run("until the daemon acknowledges it", func(t *testing.T) {
		t.Parallel()
		l, child := start(t, acks)
		turn(l, "r1", "d1")
		l.p.sendLine(t, `{"type":"fake_end_turn"}`)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})

		redial(l, acks)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
		redial(l, acks)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
		l.p.send(t, shimwire.TurnEndAck{TurnEnd: 1})
		sendsNoTurnEnd(l, "the acknowledged turn end is not sent again on the same connection")

		redial(l, acks)
		sendsNoTurnEnd(l, "the acknowledged turn end is not sent again on the next connection")
		for _, frame := range child.received(t) {
			if frame.FrameType() == shimwire.TypeTurnEndAck {
				t.Fatalf("OMP read %v; the daemon's acknowledgement is the shim's alone", frameTypes(child.received(t)))
			}
		}
	})

	t.Run("only to a daemon whose hello_ack says it acknowledges turn ends", func(t *testing.T) {
		t.Parallel()
		l, _ := start(t, older)
		turn(l, "r1", "d1")
		l.p.sendLine(t, `{"type":"fake_end_turn"}`)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})

		redial(l, older)
		sendsNoTurnEnd(l, "an older daemon acknowledges no turn end, so it is sent none again")
		redial(l, acks)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
	})

	t.Run("until the next turn starts", func(t *testing.T) {
		t.Parallel()
		l, _ := start(t, acks)
		turn(l, "r1", "d1")
		l.p.sendLine(t, `{"type":"fake_end_turn"}`)
		l.p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
		turn(l, "r2", "d2")

		redial(l, acks)
		sendsNoTurnEnd(l, "a turn started after the end, so the daemon that read that start read the end before it")
	})
}

func TestShutdownSendsSIGTERMThenKillsTheChildAfterTheGrace(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		trigger func(*testing.T, *running, *peer)
	}{
		{"the daemon's shutdown frame", func(t *testing.T, _ *running, p *peer) { p.send(t, shimwire.Shutdown{}) }},
		{"the shim's own SIGTERM", func(_ *testing.T, sh *running, _ *peer) { sh.cancel() }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, "FAKE_OMP_IGNORE_SIGTERM=1")
			clock := newClock()
			sh := run(t, config(t, path, child), clock)
			p := daemon.accept(t)
			p.open(t)

			tc.trigger(t, sh, p)
			p.expectRaw(t, "fake_sigterm")
			expired := clock.next(t, grace)
			p.send(t, shimwire.GetState{ID: "during-grace"})
			if got := p.next(t).(shimwire.Response); got.ID != "during-grace" {
				t.Fatalf("the bridge answered %#v during the grace", got)
			}
			if sh.exited() {
				t.Fatal("the shim exited before the grace ran out")
			}

			expired.elapse()
			if code := sh.wait(t); code != 128+int(syscall.SIGKILL) {
				t.Fatalf("the shim exited %d, want %d (the child killed)", code, 128+int(syscall.SIGKILL))
			}
			if got := frameTypes(child.received(t)); !reflect.DeepEqual(got, []string{shimwire.TypeGetState}) {
				t.Fatalf("OMP read %v; shutdown must never be forwarded", got)
			}
		})
	}
}

func TestShutdownOfAChildThatHonoursSIGTERMExitsWithItsStatus(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	clock := newClock()
	sh := run(t, config(t, path, child), clock)
	p := daemon.accept(t)
	p.open(t)

	p.send(t, shimwire.Shutdown{})
	clock.next(t, grace)
	if code := sh.wait(t); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("the shim exited %d, want %d", code, 128+int(syscall.SIGTERM))
	}
}

func TestShimForwardsAnUnknownRescueFrameToItsChild(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)

	const older = `{"type":"rescue-unpushed","id":"r1"}`
	p.sendLine(t, older)
	p.send(t, shimwire.GetState{ID: "after"})
	if answer, ok := p.next(t).(shimwire.Response); !ok || answer.ID != "after" {
		t.Fatalf("the shim sent %#v, want OMP's answer to the get_state after the older daemon's frame", answer)
	}
	got := child.received(t)
	if len(got) != 2 || got[1].FrameType() != shimwire.TypeGetState {
		t.Fatalf("OMP read %v, want the older daemon's frame and then the get_state", frameTypes(got))
	}
	if raw, ok := got[0].(shimwire.Raw); !ok || string(raw.JSON) != older {
		t.Fatalf("OMP read %#v, want the older daemon's line unchanged: %s", got[0], older)
	}
}

func TestARepeatedDeliveryReachesOMPOnceAndIsAnsweredLocally(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r1"))
	p.expect(t, shimwire.AgentStart{})

	p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r2"))
	p.expect(t, shimwire.AgentStart{DeliveryID: "d1"})

	p.sendLine(t, `{"type":"fake_end_turn"}`)
	p.expect(t, shimwire.AgentEnd{TurnEnd: 1})

	p.send(t, shimwire.Prompt{ID: "r3", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r3"))
	p.expect(t, shimwire.AgentStart{DeliveryID: "d1"})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 2})

	p.send(t, shimwire.Prompt{ID: "r4", DeliveryID: "d2", Message: "the next task"})
	p.expect(t, ack("r4"))
	p.expect(t, shimwire.AgentStart{})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 3})

	var prompts []string
	for _, frame := range child.received(t) {
		if prompt, ok := frame.(shimwire.Prompt); ok {
			prompts = append(prompts, prompt.ID)
		}
	}
	if !reflect.DeepEqual(prompts, []string{"r1", "r4"}) {
		t.Fatalf("OMP was prompted with %v, want [r1 r4]: d1 once, d2 once", prompts)
	}
}

func TestAnAgentEndTheAgentGoesOnFromEndsNoTurn(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	run(t, config(t, path, newOMP(t)), newClock())
	p := daemon.accept(t)
	p.open(t)
	emit := func(line string) { p.sendLine(t, fmt.Sprintf(`{"type":"fake_emit","message":%q}`, line)) }
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: "hold"})
	p.expect(t, ack("r1"))
	p.expect(t, shimwire.AgentStart{})

	for _, goesOn := range []string{
		`{"type":"agent_end","messages":[],"isTerminal":false,"yielded":false}`,
		`{"type":"agent_end","messages":[],"isTerminal":false}`,
	} {
		emit(goesOn)
		emit(`{"type":"fake_between_attempts"}`)
		if frame := p.next(t); typeOf(frame) != "fake_between_attempts" {
			t.Fatalf("after %s the shim sent %#v, want nothing for that end", goesOn, frame)
		}
		p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: "hold"})
		p.expect(t, ack("r2"))
		p.expect(t, shimwire.AgentStart{DeliveryID: "d1"})
		emit(`{"type":"agent_start"}`)
		p.expect(t, shimwire.AgentStart{})
	}

	emit(`{"type":"agent_end","messages":[],"isTerminal":true,"yielded":true}`)
	p.expect(t, shimwire.AgentEnd{TurnEnd: 1})

	emit(`{"type":"agent_start"}`)
	p.expect(t, shimwire.AgentStart{})
	emit(`{"type":"agent_end","messages":[],"isTerminal":false,"yielded":true,"awaitingAsyncWork":true}`)
	p.expect(t, shimwire.AgentEnd{TurnEnd: 2})
}

func TestADeliveryWhoseResultRanNoTurnOrErredReachesOMPAgain(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	run(t, config(t, path, child), newClock())
	p := daemon.accept(t)
	p.open(t)
	ack := func(id string) shimwire.Response {
		return shimwire.Response{ID: id, Command: shimwire.TypePrompt, Success: true}
	}
	noTurn := func(id string) shimwire.PromptResult {
		return shimwire.PromptResult{ID: id, Status: "error", Error: &shimwire.PromptError{Message: "no model"}}
	}
	erred := func(id string) shimwire.PromptResult {
		return shimwire.PromptResult{ID: id, AgentInvoked: true, Status: "error",
			Error: &shimwire.PromptError{Message: "overloaded", HTTPStatus: 529, Retryable: true}}
	}

	p.send(t, shimwire.Prompt{ID: "r1", DeliveryID: "d1", Message: fakePromptNoTurn})
	p.expect(t, ack("r1"))
	p.expect(t, noTurn("r1"))
	p.send(t, shimwire.Prompt{ID: "r2", DeliveryID: "d1", Message: fakePromptNoTurn})
	p.send(t, shimwire.Prompt{ID: "r3", DeliveryID: "d2", Message: fakePromptTurnErrs})
	p.expect(t, ack("r2"))
	p.expect(t, noTurn("r2"))

	p.expect(t, ack("r3"))
	p.expect(t, shimwire.AgentStart{})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 1})
	p.expect(t, erred("r3"))
	p.send(t, shimwire.Prompt{ID: "r4", DeliveryID: "d2", Message: fakePromptTurnRuns})
	p.expect(t, ack("r4"))
	p.expect(t, shimwire.AgentStart{})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 2})
	p.expect(t, shimwire.PromptResult{ID: "r4", AgentInvoked: true, Status: "completed"})

	p.send(t, shimwire.Prompt{ID: "r5", DeliveryID: "d2", Message: fakePromptTurnRuns})
	p.send(t, shimwire.Prompt{ID: "r6", DeliveryID: "d3", Message: fakePromptNoTurn})
	p.expect(t, ack("r5"))
	p.expect(t, shimwire.AgentStart{DeliveryID: "d2"})
	p.expect(t, shimwire.AgentEnd{TurnEnd: 3})
	p.expect(t, shimwire.PromptResult{ID: "r5", AgentInvoked: true, Status: "completed"})
	p.expect(t, ack("r6"))
	p.expect(t, noTurn("r6"))

	var prompts []string
	for _, frame := range child.received(t) {
		if prompt, ok := frame.(shimwire.Prompt); ok {
			prompts = append(prompts, prompt.ID)
		}
	}
	if !reflect.DeepEqual(prompts, []string{"r1", "r2", "r3", "r4", "r6"}) {
		t.Fatalf("OMP was prompted with %v, want [r1 r2 r3 r4 r6]: d1 again after its result ran no turn, d2 again after its turn erred, and not after its turn ran", prompts)
	}
}

func TestAnOverlongLineFromOMPEndsTheChild(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t, "FAKE_OMP_HUGE_LINE=1")
	clock := newClock()
	sh := run(t, config(t, path, child), clock)
	daemon.accept(t).open(t)

	clock.next(t, grace)
	if code := sh.wait(t); code != 128+int(syscall.SIGTERM) {
		t.Fatalf("the shim exited %d, want %d", code, 128+int(syscall.SIGTERM))
	}
	if sh.log.count("exceeds the plain-frame limit") != 1 {
		t.Fatalf("the shim did not say why it ended the child; log:\n%s", sh.log)
	}
}

func TestAToolCallSummaryCutsTheArgumentsAfterTheURLRule(t *testing.T) {
	t.Parallel()
	const url = "https://legion-reader@github.com/o/r.git?token=planted-query-token-4463"
	for _, tc := range []struct {
		name string
		cut  string
	}{
		{"the cut inside the userinfo", "https://legion"},
		{"the cut inside the query", "https://legion-reader@github.com/o/r.git?token=planted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			head := `{"command":"` + strings.Repeat("x", 80-len(`{"command":" `)-len(tc.cut)) + " "
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, "FAKE_OMP_TOOL_ARGS="+head+url+`"}`)
			sh := run(t, config(t, path, child), newClock())
			daemon.accept(t).open(t)

			sh.log.await(t, shimwire.TypeToolExecutionStart+" ", 1)
			for line := range strings.Lines(sh.log.String()) {
				if strings.HasPrefix(line, shimwire.TypeToolExecutionStart+" ") && (strings.Contains(line, "legion") || strings.Contains(line, "planted")) {
					t.Fatalf("the summary %q holds a part of the URL's user name or of its query", line)
				}
			}
			left := []rune(redact.URLCredentials(head + url + `"}`))
			summary := string(left)
			if len(left) > 80 {
				summary = string(left[:79]) + "…"
			}
			sh.log.awaitLine(t, shimwire.TypeToolExecutionStart+" bash "+summary, 1)
		})
	}
}

func jjRun(t *testing.T, home, dir string, args ...string) string {
	t.Helper()
	return workspaceCommand(t, home, dir, append([]string{"jj"}, args...))
}

func jjGit(t *testing.T, home, dir string, args ...string) string {
	t.Helper()
	return workspaceCommand(t, home, dir, append([]string{"git"}, args...))
}

func workspaceCommand(t *testing.T, home, dir string, args []string) string {
	t.Helper()
	return fixturegit.Isolated(t, home).With(
		"JJ_USER=tester", "JJ_EMAIL=tester@example.test",
		"GIT_AUTHOR_NAME=tester", "GIT_AUTHOR_EMAIL=tester@example.test",
		"GIT_COMMITTER_NAME=tester", "GIT_COMMITTER_EMAIL=tester@example.test",
	).Run(dir, args...)
}
