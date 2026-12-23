package stream_test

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
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testcheckout"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const fakeOMPEnv = "LEGION_STREAM_FAKE_OMP"

const (
	integrationClaim      claim.Token = "legion-integration-legion-1-implementer"
	integrationToken                  = "integration-boot-token"
	integrationGeneration uint64      = 4
	gapTurns                          = 25
	integrationRPCTimeout             = 200 * time.Second
)

var (
	legionOnce sync.Once
	legionDir  string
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
	if err := fixtureenv.Guard(); err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		os.Exit(1)
	}
	os.Exit(runRemovingTheBuiltLegion(m))
}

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
	cmd := exec.CommandContext(testwait.Context(t), fakeOMPCopy(t), "-h")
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

func runRemovingTheBuiltLegion(m *testing.M) int {
	defer func() {
		if legionDir != "" {
			os.RemoveAll(legionDir)
		}
	}()
	return testwait.Run(m)
}

func fakeOMP() int {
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

const builtLegionEnv = "LEGION_TEST_BUILT_LEGION"

func buildLegion(t *testing.T) string {
	t.Helper()
	if err := fakeOMPCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	if os.Getenv("TEST_SRCDIR") != "" {
		runfile := os.Getenv(builtLegionEnv)
		if runfile == "" {
			t.Fatalf("%s must name the Bazel-built legion runfile", builtLegionEnv)
		}
		return builtLegion(t, runfile)
	}
	legionOnce.Do(func() {
		if legionDir, legionErr = os.MkdirTemp("", "legion-it-bin"); legionErr != nil {
			return
		}
		build := exec.CommandContext(testwait.Context(t, testwait.Span(15*time.Minute)), "go", "build", "-o", filepath.Join(legionDir, "legion"),
			"github.com/sjawhar/legion/daemon/cmd/legion")
		if build.Dir, legionErr = testcheckout.Find(); legionErr != nil {
			return
		}
		out, err := build.CombinedOutput()
		if err != nil {
			legionErr = fmt.Errorf("go build cmd/legion: %v\n%s", err, out)
		}
	})
	if legionErr != nil {
		t.Fatal(legionErr)
	}
	return filepath.Join(legionDir, "legion")
}

func builtLegion(t *testing.T, runfile string) string {
	t.Helper()
	binary := filepath.Join(os.Getenv("TEST_SRCDIR"), filepath.FromSlash(runfile))
	info, err := os.Stat(binary)
	if err != nil {
		t.Fatalf("%s names %s: %v", builtLegionEnv, binary, err)
	}
	if !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
		t.Fatalf("%s names %s, which is no executable file (mode %s)", builtLegionEnv, binary, info.Mode())
	}
	return binary
}

type lockedBuffer struct {
	testlog.Buffer
}

func (b *lockedBuffer) lines() []string {
	text := b.String()
	if i := strings.LastIndexByte(text, '\n'); i >= 0 {
		return strings.Split(text[:i], "\n")
	}
	return nil
}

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

func (d *daemonEnd) expectFinalTotals(t *testing.T) {
	t.Helper()
	want := stream.FinalTotals{Claim: integrationClaim, Generation: integrationGeneration, Totals: shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{}}}
	if got := d.next(t); !reflect.DeepEqual(got, want) {
		t.Fatalf("the shim's event as its harness exited = %#v, want its final totals %#v", got, want)
	}
}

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

type fakeOMPShim struct {
	output      *lockedBuffer
	pidPath     string
	stdinRecord string
	exited      chan struct{}
	waitErr     error
	process     *exec.Cmd
}

func startFakeOMPShim(t *testing.T, legion, addr string, flags ...string) *fakeOMPShim {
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
	shim.process.Env = append(os.Environ(), fakeOMPEnv+"=1",
		"FAKE_OMP_STDIN="+shim.stdinRecord, "FAKE_OMP_PID="+shim.pidPath)
	shim.process.Stdout = shim.output
	shim.process.Stderr = shim.output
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
	shim := startFakeOMPShim(t, legion, d.listener.Addr(),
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

func bridge(t *testing.T, legion, addr string) {
	g := &gate{}
	first := listen(t, addr, g.resolve)
	addr = first.listener.Addr()
	shim := startFakeOMPShim(t, legion, addr)

	testwait.Eventually(t, "two hellos refused", func() bool { _, hellos := g.state(); return hellos >= 2 })
	if shim.childStarted() {
		t.Fatal("the shim spawned OMP before any hello was acked")
	}

	g.opened()
	first.expect(t, stream.Hello{Claim: integrationClaim, Generation: integrationGeneration})
	testwait.Eventually(t, "the shim to spawn OMP after the ack", shim.childStarted)
	ctx := context.Background()
	await := testwait.Context(t)
	conn, err := first.listener.Await(await, integrationClaim)
	if err != nil {
		t.Fatalf("Await: %v", err)
	}

	if _, err := conn.Prompt(ctx, "delivery-1", "the first task"); err != nil {
		t.Fatalf("Prompt(delivery-1): %v", err)
	}
	first.expect(t, stream.TurnStart{Claim: integrationClaim}, stream.TurnEnd{Claim: integrationClaim})

	if _, err := conn.Prompt(ctx, "delivery-1", "the first task"); err != nil {
		t.Fatalf("Prompt(delivery-1) repeated: %v", err)
	}
	first.expect(t, stream.TurnStart{Claim: integrationClaim, DeliveryID: "delivery-1"}, stream.TurnEnd{Claim: integrationClaim})
	if got, want := childFrames(t, shim.stdinRecord), []string{"negotiate_protocol", "prompt delivery-1"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the fake OMP read %q, want %q: a repeated delivery reached it", got, want)
	}

	if rest := first.close(t); !reflect.DeepEqual(rest, []stream.Event{stream.Closed{Claim: integrationClaim}}) {
		t.Fatalf("after the listener closed, its last events were %#v, want only Closed", rest)
	}
	if lines := first.warnings(); len(lines) != 0 {
		t.Fatalf("the first listener logged %q", lines)
	}
	testwait.Eventually(t, "the shim to notice the stream closed", func() bool {
		return strings.Contains(shim.output.String(), "daemon stream "+strings.SplitN(addr, "://", 2)[1]+" closed")
	})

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

	shim := startFakeOMPShim(t, legion, d.listener.Addr())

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
