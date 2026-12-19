package stream_test

// The shim–listener integration test: the real `legion worker-shim` binary, built from
// cmd/legion (by Bazel, or by this test under go test: buildLegion), dials the real Listener —
// over a unix socket and over TCP — and bridges a fake Oh My Pi, which is this test binary
// re-executed. Neither end is a stand-in: the hello, its ack, the spawn that waits for the ack,
// the prompt and its turn, the shim's dedupe of a repeated delivery, and the reconnect across a
// daemon restart all run through the code that ships.

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/envoy/testgo"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testbin"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeOMPEnv makes this test binary the fake OMP: the shim passes its own environment to the
// process it wraps, so the variable set on the shim reaches the child.
const fakeOMPEnv = "LEGION_STREAM_FAKE_OMP"

const (
	integrationClaim      claim.Token = "legion-integration-legion-1-implementer"
	integrationToken                  = "integration-boot-token"
	integrationGeneration uint64      = 4
	// gapTurns is how many turns the fake OMP reports while no daemon is listening.
	gapTurns = 25
	// integrationRPCTimeout is the listener's worker_rpc_timeout_seconds, 200 s as in the
	// deployment the comment on the listener's defaultLauncherWait names: the hello's read
	// deadline on the socket, which a slow real shim's hello must never miss. Main's listener
	// takes no clock of its own, so this bound, and every request's, runs on real time: it is the
	// deployment's value, not a wait of this test's.
	integrationRPCTimeout = 200 * time.Second
	// slowCommandTimeout is slow_command_timeout_seconds's default (internal/config), which the
	// daemon gives a shim's adoption as its own bound (AdoptTimeout). It runs on real time too.
	slowCommandTimeout = 300 * time.Second
)

var (
	legionOnce sync.Once
	// legionDir is the directory a go test run builds `legion` into, which TestMain removes; a
	// Bazel run names its built binary and makes none.
	legionDir  string
	legionPath string
	legionErr  error
)

// TestMain runs this binary as the fake OMP where fakeOMPEnv is set, and runs the tests otherwise.
// Only TestMain makes the fake of a copy the shim starts: in a build of these tests without it,
// such a copy runs the tests, each of which starts shims whose copies run them again.
// fakeOMPCopy refuses to start a shim in such a process (fakeOMPCopyRefusal), and so does
// buildLegion, before it builds anything; TestACopyStartedAsTheFakeOMPRunsAsTheFake fails in such a
// build by name.
func TestMain(m *testing.M) {
	if os.Getenv(fakeOMPEnv) == "1" {
		os.Exit(fakeOMP())
	}
	// The shim this package starts runs the real jj of a real adoption, and inherits this
	// process's environment: in a Legion issue pod that names the pod's own live workspace, its
	// git configuration and its credential, so the guard takes them out first, after the branch
	// above where this binary runs as the shim's child (docs/testing.md).
	if err := fixtureenv.Guard(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	os.Exit(runRemovingTheBuiltLegion(m))
}

// fakeOMPCopy is the path of this test binary, which the shim a test starts runs as the fake OMP,
// with fakeOMPEnv=1 in its environment. It fails t where fakeOMPCopyRefusal refuses.
func fakeOMPCopy(t *testing.T) string {
	t.Helper()
	if err := fakeOMPCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return self
}

// fakeOMPCopyRefusal is why this process may start no copy of this test binary, nil when it may. A
// process that has fakeOMPEnv=1 was started as the fake OMP, and TestMain runs such a process as
// the fake, so one that runs the tests runs in a build without TestMain, and a copy started there
// would run the tests again.
func fakeOMPCopyRefusal() error {
	if os.Getenv(fakeOMPEnv) == "1" {
		return fmt.Errorf("this process has %s=1, so a shim started it as the fake OMP, but it runs the tests: this build of the tests has no TestMain that runs the fake, and a copy started here would run the tests again", fakeOMPEnv)
	}
	return nil
}

// fakeOMPCopyRefusal, which fakeOMPCopy and buildLegion ask first, refuses a process that has
// fakeOMPEnv=1 and no other. While TestMain is in the build no copy reaches it, so this test is
// what holds the refusal.
func TestAProcessStartedAsTheFakeOMPStartsNoCopy(t *testing.T) {
	fixtureenv.Unset(t, fakeOMPEnv)
	if err := fakeOMPCopyRefusal(); err != nil {
		t.Fatalf("with %s unset: %v, want no refusal", fakeOMPEnv, err)
	}
	t.Setenv(fakeOMPEnv, "1")
	if err := fakeOMPCopyRefusal(); err == nil || !strings.Contains(err.Error(), fakeOMPEnv+"=1") {
		t.Fatalf("with %s=1: %v, want a refusal that names it", fakeOMPEnv, err)
	}
}

// A copy started with fakeOMPEnv=1 runs as the fake OMP: it publishes its pid. The fake does not
// read -h. In a build without TestMain, the testing package reads -h before any test runs, prints
// its own flag usage and exits, so the copy publishes nothing, this test fails there by name, and
// the copy starts no copy of its own.
func TestACopyStartedAsTheFakeOMPRunsAsTheFake(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	pidFile := filepath.Join(dir, "omp.pid")
	cmd := exec.Command(fakeOMPCopy(t), "-h")
	cmd.Env = append(os.Environ(), fakeOMPEnv+"=1", "FAKE_OMP_STDIN="+filepath.Join(dir, "stdin"), "FAKE_OMP_PID="+pidFile)
	out, err := cmd.CombinedOutput()
	published, readErr := os.ReadFile(pidFile)
	if err != nil || readErr != nil || string(published) != strconv.Itoa(cmd.Process.Pid) {
		t.Fatalf("a copy started as the fake OMP with -h: %v, published %q (%v), want exit 0 and its pid %d\n%s", err, published, readErr, cmd.Process.Pid, out)
	}
}

func TestTheTestProcessIsGuarded(t *testing.T) {
	fixtureenv.RequireGuarded(t)
}

// runRemovingTheBuiltLegion runs the package's tests and removes the directory the built
// `legion` sits in afterwards. The build happens during a test, not here, so the deferred call
// reads legionDir when it runs rather than taking its value now, when it is still empty. Being
// deferred, the removal also runs when setup here panics. A run killed by a signal still keeps
// the directory, which nothing here can help.
func runRemovingTheBuiltLegion(m *testing.M) int {
	defer func() {
		if legionDir != "" {
			os.RemoveAll(legionDir)
		}
	}()
	return m.Run()
}

// fakeOMP speaks the RPC frames the listener sends as Oh My Pi does — the negotiation answered, a
// prompt acknowledged and then its turn reported — records every line it reads, and on SIGUSR1
// reports gapTurns turns of its own. Those turns carry `deliveryId` markers, which OMP's own
// agent_start never does, so the order in which they reach the listener is observable.
func fakeOMP() int {
	// The test binary's main under Bazel (rules_go's RegisterTimeoutHandler, which every process of
	// it runs once TEST_TIMEOUT is set, a copy started here included) catches SIGTERM and does
	// nothing with it; the fake, like Oh My Pi, ends on it, from before it publishes its pid.
	signal.Reset(syscall.SIGTERM)
	var mu sync.Mutex
	emit := func(line string) {
		mu.Lock()
		defer mu.Unlock()
		_, _ = os.Stdout.WriteString(line + "\n")
	}
	record, err := os.OpenFile(os.Getenv("FAKE_OMP_STDIN"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: open the stdin record: %v\n", err)
		return 3
	}
	pidFile := os.Getenv("FAKE_OMP_PID")
	if err := os.WriteFile(pidFile+".tmp", []byte(strconv.Itoa(os.Getpid())), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: write the pid: %v\n", err)
		return 3
	}
	if err := os.Rename(pidFile+".tmp", pidFile); err != nil {
		fmt.Fprintf(os.Stderr, "fake omp: publish the pid: %v\n", err)
		return 3
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		for range signals {
			for n := range gapTurns {
				emit(fmt.Sprintf(`{"type":"agent_start","deliveryId":"gap-%d"}`, n))
				emit(`{"type":"agent_end"}`)
			}
		}
	}()

	lines := bufio.NewScanner(os.Stdin)
	lines.Buffer(make([]byte, 64<<10), 2<<20)
	for lines.Scan() {
		line := lines.Bytes()
		_, _ = record.Write(append(bytes.Clone(line), '\n'))
		var frame struct{ Type, ID string }
		_ = json.Unmarshal(line, &frame)
		switch frame.Type {
		case shimwire.TypeNegotiateProtocol, shimwire.TypePrompt:
			emit(fmt.Sprintf(`{"type":"response","id":%q,"command":%q,"success":true}`, frame.ID, frame.Type))
			if frame.Type == shimwire.TypePrompt {
				emit(`{"type":"agent_start"}`)
				emit(`{"type":"agent_end"}`)
			}
		}
	}
	return 0
}

// buildLegion is cmd/legion's `legion`, once per test binary: the shim under test is the real
// command. Under Bazel it is the binary the target names in LEGION_TEST_BUILD_LEGION
// (testbin.Built); under go test this binary builds it in the checkout. A copy started as the fake
// OMP builds nothing (fakeOMPCopyRefusal): it runs no shim, and in a build without TestMain no
// TestMain would remove what it built.
func buildLegion(t *testing.T) string {
	t.Helper()
	if err := fakeOMPCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	legionOnce.Do(func() {
		var built bool
		if legionPath, built, legionErr = testbin.Built("LEGION_TEST_BUILD_LEGION"); built || legionErr != nil {
			return
		}
		if legionDir, legionErr = os.MkdirTemp("", "legion-it-bin"); legionErr != nil {
			return
		}
		legionPath = filepath.Join(legionDir, "legion")
		build := exec.Command("go", "build", "-o", legionPath, "github.com/sjawhar/legion/daemon/cmd/legion")
		if build.Dir, legionErr = testcheckout.Find(); legionErr != nil {
			return
		}
		if _, err := testgo.Output(build); err != nil {
			legionErr = fmt.Errorf("go build cmd/legion: %v", err)
		}
	})
	if legionErr != nil {
		t.Fatal(legionErr)
	}
	return legionPath
}

// lockedBuffer collects one process's output or one listener's log while the test reads it.
type lockedBuffer struct {
	testlog.Buffer
}

// lines is every complete line written so far.
func (b *lockedBuffer) lines() []string {
	text := b.String()
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return strings.Split(text[:i], "\n")
	}
	return nil
}

// gate is the hello resolver: it refuses the boot token until opened, and counts every hello
// that named it.
type gate struct {
	mu     sync.Mutex
	open   bool
	hellos int
}

func (g *gate) resolve(bootToken string) (claim.Token, uint64, bool, bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if bootToken != integrationToken {
		return "", 0, false, false, nil
	}
	g.hellos++
	return integrationClaim, integrationGeneration, false, g.open, nil
}

func (g *gate) state() (open bool, hellos int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.open, g.hellos
}

func (g *gate) opened() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.open = true
}

// daemonEnd is one real listener and the log it writes.
type daemonEnd struct {
	listener *stream.Listener
	cancel   context.CancelFunc
	log      *lockedBuffer
}

func listen(t *testing.T, addr string, resolve stream.HelloResolver) *daemonEnd {
	t.Helper()
	log := &lockedBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	listener, err := stream.Listen(ctx, addr, resolve, stream.Options{
		RPCTimeout: integrationRPCTimeout,
		Log:        slog.New(slog.NewTextHandler(log, nil)),
	})
	if err != nil {
		cancel()
		t.Fatalf("Listen(%q): %v", addr, err)
	}
	d := &daemonEnd{listener: listener, cancel: cancel, log: log}
	t.Cleanup(cancel)
	return d
}

// next is the listener's next event.
func (d *daemonEnd) next(t *testing.T) stream.Event {
	t.Helper()
	event := testwait.Receive(t, "the listener's next event", d.listener.Events())
	if event == nil {
		t.Fatal("Events() closed while an event was expected")
	}
	return event
}

func (d *daemonEnd) expect(t *testing.T, want ...stream.Event) {
	t.Helper()
	for i, w := range want {
		if got := d.next(t); got != w {
			t.Fatalf("event %d of %d = %#v, want %#v", i+1, len(want), got, w)
		}
	}
}

// expectFinalTotals reads the last totals the real shim sends as its harness exits. The fake OMP
// answers no call, so the totals hold the final read alone. FinalTotals holds a slice, so it is
// compared by value, not with expect's !=.
func (d *daemonEnd) expectFinalTotals(t *testing.T) {
	t.Helper()
	want := stream.FinalTotals{Claim: integrationClaim, Generation: integrationGeneration, Totals: shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{}}}
	if got := d.next(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("the shim's event as its harness exited = %#v, want its final totals %#v", got, want)
	}
}

// close ends the listener — the daemon going away — and returns every event it had not yet handed
// out, through the channel's close.
func (d *daemonEnd) close(t *testing.T) []stream.Event {
	t.Helper()
	d.cancel()
	var rest []stream.Event
	for {
		event := testwait.Receive(t, "Events() to close after the listener's context ended", d.listener.Events())
		if event == nil {
			return rest
		}
		rest = append(rest, event)
	}
}

// warnings is every line the listener logged other than the rejected hellos this test causes.
func (d *daemonEnd) warnings() []string {
	var other []string
	for _, line := range d.log.lines() {
		if !strings.Contains(line, "worker-stream: rejected hello (unknown boot token)") {
			other = append(other, line)
		}
	}
	return other
}

func count(lines []string, want string) int {
	n := 0
	for _, line := range lines {
		if line == want {
			n++
		}
	}
	return n
}

// childFrames is every line the fake OMP read on its stdin, as the frame type and the delivery id
// a prompt carries.
func childFrames(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the fake OMP's stdin record: %v", err)
	}
	var frames []string
	for line := range bytes.Lines(body) {
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("decode a line the fake OMP read: %v", err)
		}
		entry := frame.FrameType()
		if prompt, ok := frame.(shimwire.Prompt); ok {
			entry += " " + prompt.DeliveryID
		}
		frames = append(frames, entry)
	}
	return frames
}

// fakeOMPShim is the real worker shim and its fake OMP child. It owns the process lifetime that
// every real-shim integration test needs, but leaves each test's assertions about its exit to it.
type fakeOMPShim struct {
	output      *lockedBuffer
	pidPath     string
	stdinRecord string
	exited      chan struct{}
	waitErr     error
	process     *exec.Cmd
}

// startFakeOMPShim starts the real shim against addr. env is appended to the environment the
// shim inherits and passes on to the process it wraps, which is how a test names the workspace
// the shim adopts (LEGION_WORKSPACE) and the home its jj reads its configuration from; a test
// that needs neither passes nil.
func startFakeOMPShim(t *testing.T, legion, addr string, env []string, flags ...string) *fakeOMPShim {
	t.Helper()
	work := t.TempDir()
	tokenPath := filepath.Join(work, "boot-token")
	if err := os.WriteFile(tokenPath, []byte(integrationToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	self := fakeOMPCopy(t)
	shim := &fakeOMPShim{
		output:      &lockedBuffer{},
		pidPath:     filepath.Join(work, "omp.pid"),
		stdinRecord: filepath.Join(work, "omp-stdin.ndjson"),
		exited:      make(chan struct{}),
	}
	args := append([]string{"worker-shim", "--connect", addr, "--boot-token-file", tokenPath}, flags...)
	shim.process = exec.Command(legion, append(args, "--", self)...)
	shim.process.Env = append(append(os.Environ(), fakeOMPEnv+"=1",
		"FAKE_OMP_STDIN="+shim.stdinRecord, "FAKE_OMP_PID="+shim.pidPath), env...)
	shim.process.Stdout = shim.output
	shim.process.Stderr = shim.output
	// The fake OMP writes its stderr into the shim's, so a test that fails with the child alive
	// would otherwise wait on that pipe after the shim is gone.
	shim.process.WaitDelay = time.Second
	if err := shim.process.Start(); err != nil {
		t.Fatalf("start the shim: %v", err)
	}
	go func() {
		shim.waitErr = shim.process.Wait()
		close(shim.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-shim.exited:
		default:
			_ = shim.process.Process.Kill()
			if pid, err := os.ReadFile(shim.pidPath); err == nil {
				if childPID, err := strconv.Atoi(string(pid)); err == nil {
					_ = syscall.Kill(childPID, syscall.SIGKILL)
				}
			}
			<-shim.exited
		}
		if t.Failed() {
			t.Logf("the shim's output:\n%s", shim.output.String())
		}
	})
	return shim
}

func (s *fakeOMPShim) childStarted() bool {
	_, err := os.Stat(s.pidPath)
	return err == nil
}

func (s *fakeOMPShim) childPID(t *testing.T) int {
	t.Helper()
	pid, err := os.ReadFile(s.pidPath)
	if err != nil {
		t.Fatal(err)
	}
	childPID, err := strconv.Atoi(string(pid))
	if err != nil {
		t.Fatalf("the fake OMP's pid %q: %v", pid, err)
	}
	return childPID
}

// The real shim against the real listener, over both address families the listener speaks.
func TestTheRealShimBridgesAFakeOMPToTheRealListener(t *testing.T) {
	legion := buildLegion(t)
	for _, family := range []string{"unix", "tcp"} {
		t.Run(family, func(t *testing.T) {
			addr := "tcp://127.0.0.1:0"
			if family == "unix" {
				addr = "unix://" + testtmp.Socket(t, "worker-stream.sock")
			}
			bridge(t, legion, addr)
		})
	}
}

// The real shim, started with an enrolled pod's flags, answers the real listener's token request
// itself with the token its mount holds at the request — after the kubelet rewrote it since the
// hello — and nothing of the request reaches Oh My Pi.
func TestTheRealShimReadsItsProjectedTokenAgainForTheRealListener(t *testing.T) {
	legion := buildLegion(t)
	work := t.TempDir()
	keyDir := filepath.Join(work, "keys")
	if err := os.Mkdir(keyDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const thumbprint = "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs"
	agentSecrets := filepath.Join(work, "agent-secrets")
	keygen := "#!/bin/sh\n[ \"$1\" = keygen ] || exit 2\nprintf 'key\\n' >\"$3/key.pem\"\necho " + thumbprint + "\n"
	if err := execfile.Write(agentSecrets, []byte(keygen), 0o700); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(work, "token")
	const atHello, rotated = "eyJhbGciOiJSUzI1NiJ9.eyJleHAiOjF9.hello", "eyJhbGciOiJSUzI1NiJ9.eyJleHAiOjJ9.rotated"
	if err := os.WriteFile(tokenFile, []byte(atHello+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d := listen(t, "tcp://127.0.0.1:0", (&gate{open: true}).resolve)
	shim := startFakeOMPShim(t, legion, d.listener.Addr(), nil,
		"--agent-secrets-key-dir", keyDir, "--pod-token-file", tokenFile, "--agent-secrets-bin", agentSecrets)
	hello, ok := d.next(t).(stream.Hello)
	if !ok || hello.AgentSecrets == nil || *hello.AgentSecrets != (stream.AgentSecretsIdentity{Thumbprint: thumbprint, PodToken: atHello}) {
		t.Fatalf("hello %#v, want the identity with the token the mount held at the hello", hello)
	}
	testwait.Eventually(t, "the shim to spawn OMP after the ack", shim.childStarted)
	ctx := testwait.Context(t)
	conn, err := d.listener.Await(ctx, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}

	if err := os.WriteFile(tokenFile, []byte(rotated+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	token, err := conn.AgentSecretsToken(ctx)
	if err != nil || token != rotated {
		t.Fatalf("AgentSecretsToken = %q, %v, want the rewritten token", token, err)
	}
	if frames := childFrames(t, shim.stdinRecord); len(frames) != 0 {
		t.Fatalf("the fake OMP read %q; the token request is the shim's alone", frames)
	}
}

// The adoption the daemon sends ahead of every task is the shim's own command, run with the real
// jj on the workspace its pod gave it, and a working copy jj cannot write is answered `ok:false`
// rather than by taking the agent down: a stale `.git/index.lock` another role's container left
// behind wedges every jj in that workspace until the pod is replaced. The daemon side reads that
// answer as the typed refusal the supervisor records on the pending task, carrying the shim's own
// words — which name the lock's path and its age — so the reason is on the claim's record rather
// than only in a log line inside the pod.
func TestTheRealShimRefusesAnAdoptionAStaleLockWedges(t *testing.T) {
	legion := buildLegion(t)
	jj := fixturegit.CompiledJJ(t)
	home, workspace := t.TempDir(), t.TempDir()
	// The init takes no -R and opens no workspace, so with no Dir jj would walk up from the test
	// process's directory to the closest .jj and write that repository (docs/testing.md).
	fixturegit.Isolated(t, home).With("JJ_USER=implementer", "JJ_EMAIL=implementer@example.test").
		Run(workspace, append([]string{jj}, fixturegit.JJInit(workspace, true)[1:]...)...)
	// The adoption's commands take no snapshot (--ignore-working-copy); changing @'s author from
	// implementer to legion-implementer[bot] writes an operation whose Git HEAD reset writes the
	// git index it cannot lock.
	lock := filepath.Join(workspace, ".git", "index.lock")
	if err := os.WriteFile(lock, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	written := time.Now().Add(-31 * time.Minute)
	if err := os.Chtimes(lock, written, written); err != nil {
		t.Fatal(err)
	}

	d := listen(t, "unix://"+testtmp.Socket(t, "worker-stream.sock"), (&gate{open: true}).resolve)
	shim := startFakeOMPShim(t, legion, d.listener.Addr(),
		append(fixtureenv.Home(home), "LEGION_WORKSPACE="+workspace))
	if _, ok := d.next(t).(stream.Hello); !ok {
		t.Fatal("the shim's first event was not its hello")
	}
	testwait.Eventually(t, "the shim to spawn OMP after the ack", shim.childStarted)
	ctx := testwait.Context(t)
	conn, err := d.listener.Await(ctx, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}

	_, err = conn.AdoptWorkingCopy(ctx, runtime.GitIdentity{
		Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com",
	}, "", slowCommandTimeout)

	var refused *stream.RefusedError
	if !errors.As(err, &refused) || !errors.Is(err, runtime.ErrAdoptRefused) {
		t.Fatalf("AdoptWorkingCopy = %v, want a *stream.RefusedError that is runtime.ErrAdoptRefused", err)
	}
	if !strings.Contains(refused.Reason, lock) {
		t.Fatalf("the refusal's reason %q does not name the lock %s the adoption failed on", refused.Reason, lock)
	}
	if errors.Is(err, runtime.ErrPromptRefused) {
		t.Fatalf("the refused adoption %v reads as a refused prompt", err)
	}
	if _, err := os.Lstat(lock); err != nil {
		t.Fatalf("the lock after the failed adoption: %v, want it left in place", err)
	}
	if frames := childFrames(t, shim.stdinRecord); len(frames) != 0 {
		t.Fatalf("the fake OMP read %q; the adoption is the shim's own command", frames)
	}
}

// A working copy another workspace left stale is brought up to date by the real shim's adoption,
// with the pinned jj (fixturegit.PinnedJJ, whose debug output the shim's freshness check reads),
// and the daemon side reads the shim's answer whole: the adoption succeeds, and it names the
// commit in which `jj workspace update-stale` left the edits that no jj command had recorded — a
// changed tracked file and a new file, written after the other workspace rebased the working-copy
// commit — which hold both edits and are no longer on disk. The shim's own log line names that
// commit too.
func TestTheRealShimNamesTheCommitThatHoldsAStaleWorkspacesEdits(t *testing.T) {
	legion := buildLegion(t)
	jj := fixturegit.PinnedJJ(t)
	home, root := t.TempDir(), t.TempDir()
	main, ws := filepath.Join(root, "main"), filepath.Join(root, "ws")
	if err := os.Mkdir(main, 0o755); err != nil {
		t.Fatal(err)
	}
	fixture := fixturegit.Isolated(t, home).With("JJ_USER=implementer", "JJ_EMAIL=implementer@example.test")
	in := func(dir string, args ...string) string {
		t.Helper()
		return fixture.Run(dir, append([]string{jj}, args...)...)
	}
	write := func(dir, name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// The init takes no -R and opens no workspace, so with no Dir jj would walk up from the test
	// process's directory to the closest .jj and write that repository (docs/testing.md).
	fixture.Run(main, append([]string{jj}, fixturegit.JJInit(main, true)[1:]...)...)
	write(main, "README.md", "smoke\n")
	in(main, "commit", "-m", "the default branch")
	in(main, "workspace", "add", ws)
	in(ws, "status")
	// The other workspace rebases ws's working-copy commit onto a commit that changes a file, so
	// ws's working copy is stale; then a role edits ws with no jj command between.
	write(main, "other.txt", "another role's file\n")
	in(main, "describe", "-m", "another role's change")
	in(main, "rebase", "-r", "ws@", "-d", "@")
	edits := map[string]string{"README.md": "smoke, edited by a role\n", "new.txt": "a file no jj command recorded\n"}
	for name, body := range edits {
		write(ws, name, body)
	}

	d := listen(t, "unix://"+testtmp.Socket(t, "worker-stream.sock"), (&gate{open: true}).resolve)
	shim := startFakeOMPShim(t, legion, d.listener.Addr(), append(fixtureenv.Home(home), "LEGION_WORKSPACE="+ws,
		"PATH="+filepath.Dir(jj)+string(os.PathListSeparator)+os.Getenv("PATH")))
	if _, ok := d.next(t).(stream.Hello); !ok {
		t.Fatal("the shim's first event was not its hello")
	}
	testwait.Eventually(t, "the shim to spawn OMP after the ack", shim.childStarted)
	ctx := testwait.Context(t)
	conn, err := d.listener.Await(ctx, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}

	adoption, err := conn.AdoptWorkingCopy(ctx, runtime.GitIdentity{
		Name: "legion-implementer[bot]", Email: "7+legion-implementer[bot]@users.noreply.github.com",
	}, "", slowCommandTimeout)
	if err != nil || len(adoption.EditsCommits) != 1 {
		t.Fatalf("AdoptWorkingCopy = %+v, %v; want success naming the one commit that holds the edits; the shim's output:\n%s", adoption, err, shim.output.String())
	}
	commit := adoption.EditsCommits[0]
	for name, body := range edits {
		if got := strings.TrimSpace(fixture.Out(ws, jj, "--ignore-working-copy", "file", "show", "-r", commit, "--", name)); got != strings.TrimSpace(body) {
			t.Errorf("commit %s holds %s as %q, want the edit %q that no jj command recorded", commit, name, got, strings.TrimSpace(body))
		}
		if got, err := os.ReadFile(filepath.Join(ws, name)); err == nil && string(got) == body {
			t.Errorf("%s is still on disk as the role wrote it: want the edit only in %s", name, commit)
		}
	}
	// exec copies the shim's output into the buffer on a goroutine of its own, so the line the shim
	// logs before it answers can reach the buffer after the answer has.
	testwait.Until(t, "the shim's log to name "+commit+" in a line that says the edits are no longer on disk", func() (string, bool) {
		output := shim.output.String()
		return output, slices.ContainsFunc(strings.Split(output, "\n"), func(line string) bool {
			return strings.Contains(line, commit) && strings.Contains(line, "no longer on disk")
		})
	})
	if status, err := fixture.Try(ws, jj, "status"); err != nil || strings.Contains(strings.ToLower(status), "stale") {
		t.Errorf("jj status after the adoption ended %v and printed:\n%s\nwant exit 0 and no stale working copy", err, status)
	}
}

func bridge(t *testing.T, legion, addr string) {
	g := &gate{}
	first := listen(t, addr, g.resolve)
	// The address the shim is told, and the one the restarted daemon binds again: under TCP it is
	// the port the kernel chose for the first listener.
	addr = first.listener.Addr()
	shim := startFakeOMPShim(t, legion, addr, nil)

	// hello → refused while the token resolves to nothing: the shim redials with its hello, and
	// never spawns OMP without an ack.
	testwait.Eventually(t, "two hellos refused", func() bool { _, hellos := g.state(); return hellos >= 2 })
	if shim.childStarted() {
		t.Fatal("the shim spawned OMP before any hello was acked")
	}

	// hello → hello_ack → spawn.
	g.opened()
	first.expect(t, stream.Hello{Claim: integrationClaim, Generation: integrationGeneration})
	testwait.Eventually(t, "the shim to spawn OMP after the ack", shim.childStarted)
	ctx := context.Background()
	await := testwait.Context(t)
	conn, err := first.listener.Await(await, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}

	// A prompt is acknowledged, and its turn is observed through Events().
	if _, err := conn.Prompt(ctx, "delivery-1", "the first task"); err != nil {
		t.Fatalf("Prompt(delivery-1): %v", err)
	}
	first.expect(t, stream.TurnStart{Claim: integrationClaim}, stream.TurnEnd{Claim: integrationClaim})

	// The same delivery again: the shim acknowledges it itself and replays the turn it already
	// saw, naming the delivery; OMP is not prompted a second time.
	if _, err := conn.Prompt(ctx, "delivery-1", "the first task"); err != nil {
		t.Fatalf("Prompt(delivery-1) repeated: %v", err)
	}
	first.expect(t, stream.TurnStart{Claim: integrationClaim, DeliveryID: "delivery-1"}, stream.TurnEnd{Claim: integrationClaim})
	if got, want := childFrames(t, shim.stdinRecord), []string{"negotiate_protocol", "prompt delivery-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the fake OMP read %q, want %q: a repeated delivery reached it", got, want)
	}

	// The daemon goes away. The connection's Closed is the last thing the listener reports.
	if rest := first.close(t); !reflect.DeepEqual(rest, []stream.Event{stream.Closed{Claim: integrationClaim}}) {
		t.Fatalf("after the listener closed, its last events were %#v, want only Closed", rest)
	}
	if lines := first.warnings(); len(lines) != 0 {
		t.Fatalf("the first listener logged %q", lines)
	}
	testwait.Eventually(t, "the shim to notice the stream closed", func() bool {
		return strings.Contains(shim.output.String(), "daemon stream "+strings.SplitN(addr, "://", 2)[1]+" closed")
	})

	// OMP reports turns while no daemon is listening: the shim holds them.
	childPID := shim.childPID(t)
	startsBefore := count(shim.output.lines(), shimwire.TypeAgentStart)
	endsBefore := count(shim.output.lines(), shimwire.TypeAgentEnd)
	if err := syscall.Kill(childPID, syscall.SIGUSR1); err != nil {
		t.Fatalf("signal the fake OMP: %v", err)
	}
	testwait.Eventually(t, "the shim to read every turn OMP reported during the gap", func() bool {
		lines := shim.output.lines()
		return count(lines, shimwire.TypeAgentStart) == startsBefore+gapTurns &&
			count(lines, shimwire.TypeAgentEnd) == endsBefore+gapTurns
	})
	_, hellosBefore := g.state()

	// The daemon is back on the same address: the shim redials, says hello again, and the turns
	// from the gap arrive in the order OMP reported them, ahead of anything newer.
	second := listen(t, addr, g.resolve)
	second.expect(t, stream.Hello{Claim: integrationClaim, Generation: integrationGeneration})
	if _, hellos := g.state(); hellos <= hellosBefore {
		t.Fatalf("the restarted listener resolved no new hello (%d before, %d after)", hellosBefore, hellos)
	}
	for n := range gapTurns {
		second.expect(t,
			stream.TurnStart{Claim: integrationClaim, DeliveryID: fmt.Sprintf("gap-%d", n)},
			stream.TurnEnd{Claim: integrationClaim})
	}

	// The new connection carries a new delivery to OMP.
	conn, err = second.listener.Await(await, integrationClaim)
	if err != nil {
		t.Fatalf("Await after the restart: %v", err)
	}
	if _, err := conn.Prompt(ctx, "delivery-2", "the second task"); err != nil {
		t.Fatalf("Prompt(delivery-2): %v", err)
	}
	second.expect(t, stream.TurnStart{Claim: integrationClaim}, stream.TurnEnd{Claim: integrationClaim})
	want := []string{"negotiate_protocol", "prompt delivery-1", "negotiate_protocol", "prompt delivery-2"}
	if got := childFrames(t, shim.stdinRecord); !reflect.DeepEqual(got, want) {
		t.Fatalf("the fake OMP read %q, want %q", got, want)
	}

	// Shutdown ends OMP through the shim, which exits with OMP's status: SIGTERM, 128+15.
	if err := conn.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	second.expectFinalTotals(t)
	second.expect(t, stream.Closed{Claim: integrationClaim})
	testwait.Receive(t, "the shim's exit after the daemon's shutdown", shim.exited)
	var exit *exec.ExitError
	if !errors.As(shim.waitErr, &exit) || exit.ExitCode() != 128+int(syscall.SIGTERM) {
		t.Fatalf("the shim exited with %v, want exit status 143 (its OMP ended by SIGTERM)", shim.waitErr)
	}
	if got := childFrames(t, shim.stdinRecord); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the shutdown the fake OMP had read %q, want %q: the shutdown frame reached it", got, want)
	}
	if rest := second.close(t); len(rest) != 0 {
		t.Fatalf("after the shim exited the listener reported %#v", rest)
	}
	if lines := second.warnings(); len(lines) != 0 {
		t.Fatalf("the restarted listener logged %q", lines)
	}
}

// A hello the daemon could not resolve — its store did not answer — is no refusal: the real shim,
// whose hello closed unacked, redials with its backoff, and the redial is acked and spawns OMP. The
// listener logs the failed read once and refuses nothing.
func TestTheRealShimRedialsAHelloTheDaemonCouldNotResolve(t *testing.T) {
	legion := buildLegion(t)
	var mu sync.Mutex
	hellos := 0
	d := listen(t, "tcp://127.0.0.1:0", func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		mu.Lock()
		defer mu.Unlock()
		if bootToken != integrationToken {
			return "", 0, false, false, nil
		}
		hellos++
		if hellos == 1 {
			return "", 0, false, false, errors.New("read claim: context deadline exceeded")
		}
		return integrationClaim, integrationGeneration, false, true, nil
	})

	shim := startFakeOMPShim(t, legion, d.listener.Addr(), nil)

	d.expect(t, stream.Hello{Claim: integrationClaim, Generation: integrationGeneration})
	testwait.Eventually(t, "the shim to spawn OMP after the redial's ack", shim.childStarted)
	mu.Lock()
	resolved := hellos
	mu.Unlock()
	if resolved != 2 {
		t.Fatalf("the listener resolved %d hellos, want the unresolved one and the redial", resolved)
	}
	if !strings.Contains(shim.output.String(), "stream closed before hello_ack") {
		t.Fatalf("the shim never reported the unacked hello it redialled:\n%s", shim.output.String())
	}

	await := testwait.Context(t)
	conn, err := d.listener.Await(await, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}
	if err := conn.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown: %v", err)
	}
	d.expectFinalTotals(t)
	d.expect(t, stream.Closed{Claim: integrationClaim})
	testwait.Receive(t, "the shim's exit after the daemon's shutdown", shim.exited)

	lines := d.log.lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "worker-stream: could not resolve a hello's boot token; the shim redials") ||
		!strings.Contains(lines[0], "read claim: context deadline exceeded") {
		t.Fatalf("the listener logged %q, want only the failed read", lines)
	}
}
