package stream

import (
	"bufio"
	"context"
	"errors"
	"log/slog"
	"net"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// One listener, both address families: a hello over either is acked, the connection is
// registered under the claim its boot token resolves to, and the arrival is a Hello event
// carrying the claim's generation.
func TestListenAcceptsAHelloOverUnixAndTCP(t *testing.T) {
	for _, addr := range []string{"unix://" + shortSocketPath(t), "tcp://127.0.0.1:0"} {
		t.Run(strings.SplitN(addr, ":", 2)[0], func(t *testing.T) {
			h := startListener(t, harnessOptions{addr: addr})
			got := h.listener.Addr()
			if strings.HasPrefix(addr, "tcp://") {
				// The kernel's port, not the :0 the listener was asked for: this is the address
				// a shim is told to dial.
				if !strings.HasPrefix(got, "tcp://127.0.0.1:") || strings.HasSuffix(got, ":0") {
					t.Fatalf("Addr() = %q, want tcp://127.0.0.1:<bound port>", got)
				}
			} else if got != addr {
				t.Fatalf("Addr() = %q, want %q", got, addr)
			}

			p := dial(t, got)
			p.hello(testToken)
			p.expect(shimwire.TypeHelloAck)
			if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
				t.Fatalf("event = %#v, want Hello{%s, %d}", event, testClaim, testGeneration)
			}
			if _, ok := h.listener.Conn(testClaim); !ok {
				t.Fatal("Conn: the accepted connection is not registered")
			}
			if lines := h.logs.Lines(); len(lines) != 0 {
				t.Fatalf("an accepted hello logged %q", lines)
			}
		})
	}
}

func TestListenRefusesAnAddressItDoesNotSpeak(t *testing.T) {
	for _, addr := range []string{
		"",
		"127.0.0.1:0",
		"http://127.0.0.1:0",
		"unix://relative/worker-stream.sock",
		"unix://",
		"tcp://127.0.0.1",
		"tcp://127.0.0.1:port",
	} {
		ctx, cancel := context.WithCancel(context.Background())
		_, err := Listen(ctx, addr, defaultResolver().resolve, Options{RPCTimeout: time.Second})
		cancel()
		if err == nil {
			t.Errorf("Listen(%q) accepted an address it does not speak", addr)
		}
	}
}

func TestListenRefusesANonPositiveRPCTimeout(t *testing.T) {
	_, err := Listen(context.Background(), "tcp://127.0.0.1:0", defaultResolver().resolve, Options{})
	if err == nil {
		t.Fatal("Listen accepted a zero RPCTimeout: every hello would time out at once")
	}
}

func TestHelloRejectionsCloseLogAndChangeNothing(t *testing.T) {
	for _, test := range []struct {
		name          string
		reason        string
		payload       string
		resolver      *resolver
		resolverCalls int32
	}{
		{"not json", "not json", "nope\n", nil, 0},
		{"a JSON value that is not an object", "malformed hello", "123\n", nil, 0},
		{"another frame type", "malformed hello", `{"type":"hi","bootToken":"boot-token-1"}` + "\n", nil, 0},
		{"no boot token", "malformed hello", `{"type":"hello2"}` + "\n", nil, 0},
		{"an empty boot token", "malformed hello", `{"type":"hello2","bootToken":""}` + "\n", nil, 0},
		{"a boot token that is not a string", "malformed hello", `{"type":"hello2","bootToken":7}` + "\n", nil, 0},
		{"an unknown boot token", "unknown boot token", `{"type":"hello2","bootToken":"boot-token-2"}` + "\n", nil, 1},
		{"no newline within MaxHelloBytes", "hello too long", strings.Repeat("a", shimwire.MaxHelloBytes+1), nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{resolver: test.resolver})
			p := dial(t, h.listener.Addr())
			p.writeRaw(test.payload)
			p.awaitClosed()

			want := []string{"worker-stream: rejected hello (" + test.reason + ")"}
			if got := h.logs.Lines(); !slices.Equal(got, want) {
				t.Fatalf("logs = %q, want %q", got, want)
			}
			if calls := h.resolver.calls.Load(); calls != test.resolverCalls {
				t.Fatalf("resolver called %d times, want %d", calls, test.resolverCalls)
			}
			if _, ok := h.listener.Conn(testClaim); ok {
				t.Fatal("a rejected hello registered a connection")
			}
			if events := h.stop(); len(events) != 0 {
				t.Fatalf("a rejected hello emitted %#v", events)
			}
		})
	}
}

// A token the daemon could not resolve — its store did not answer — is not refused: the hello says
// nothing about the token, so the connection closes unacked with nothing written, the failed read
// is logged once with its error, and nothing registers. The shim redials as it does after any hello
// it gets no ack for, and a redial the store answers is acked.
func TestAHelloTheDaemonCouldNotResolveClosesUnrefused(t *testing.T) {
	var failed atomic.Bool
	flaky := &resolver{fn: func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		if failed.CompareAndSwap(false, true) {
			return "", 0, false, false, errors.New("read claim: context deadline exceeded")
		}
		return testClaim, testGeneration, false, true, nil
	}}
	h := startListener(t, harnessOptions{resolver: flaky})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n")
	p.awaitClosed()

	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.HasPrefix(lines[0], "worker-stream: could not resolve a hello's boot token; the shim redials") ||
		!strings.Contains(lines[0], "read claim: context deadline exceeded") {
		t.Fatalf("logs = %q, want one line naming the failed read and no refusal", lines)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a hello the daemon could not resolve registered a connection")
	}

	redial := dial(t, h.listener.Addr())
	redial.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n")
	redial.expect(shimwire.TypeHelloAck)
	if events := h.stop(); !slices.Equal(events, []Event{Hello{Claim: testClaim, Generation: testGeneration}, Closed{Claim: testClaim, Generation: testGeneration}}) {
		t.Fatalf("events = %#v, want only the redial's hello and its close", events)
	}
	if lines := h.logs.Lines(); len(lines) != 1 {
		t.Fatalf("logs = %q, want only the failed read", lines)
	}
}

// Narrow, the start of the daemon's stop, closes every claim connection keep does not name, with
// its Closed event, and keeps the ones it names; from then on a claim's hello is closed unacked,
// unresolved and unlogged, so its shim keeps its frames for the next daemon, while a launcher's
// hello is still answered.
func TestNarrowKeepsTheNamedClaimsAndAnswersOnlyLaunchers(t *testing.T) {
	const otherClaim claim.Token = "legion-acme-LEGION-2-tester"
	two := &resolver{fn: func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		switch bootToken {
		case testToken:
			return testClaim, testGeneration, false, true, nil
		case "boot-token-2":
			return otherClaim, testGeneration, false, true, nil
		}
		return "", 0, false, false, nil
	}}
	h := startListener(t, harnessOptions{resolver: two})
	kept := h.connect(testToken)
	other := dial(t, h.listener.Addr())
	other.hello("boot-token-2")
	other.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: otherClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want the other claim's hello", event)
	}
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return &launcherServe{frames: make(chan shimwire.Frame, 4)}, shimwire.LauncherHelloAck{}, ""
	})

	h.listener.Narrow(func(token claim.Token) bool { return token == testClaim })

	other.awaitClosed()
	if event := h.next(); event != (Closed{Claim: otherClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want the other claim's close", event)
	}
	if _, ok := h.listener.Conn(testClaim); !ok {
		t.Fatal("Narrow closed the connection of a claim it was told to keep")
	}
	calls := two.calls.Load()
	redial := dial(t, h.listener.Addr())
	redial.hello("boot-token-2")
	redial.awaitClosed()
	if got := two.calls.Load(); got != calls {
		t.Fatalf("a hello after Narrow was resolved (%d calls, want %d)", got, calls)
	}
	launcher := dial(t, h.listener.Addr())
	launcher.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	launcher.expect(shimwire.TypeLauncherHelloAck)
	kept.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the kept connection's frames to go on arriving", event)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want nothing logged for a hello the stopping daemon does not answer", lines)
	}
	if events := h.stop(); !slices.Equal(events, []Event{Closed{Claim: testClaim, Generation: testGeneration}}) {
		t.Fatalf("events = %#v, want only the kept connection's close at the listener's end", events)
	}
}

// A hello of exactly MaxHelloBytes is still a hello; the bound is on the line, not the frame.
func TestAHelloAtTheByteBoundIsRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	line := `{"type":"hello2","bootToken":"boot-token-1"}`
	p.writeRaw(line + strings.Repeat(" ", shimwire.MaxHelloBytes-len(line)) + "\n")
	p.expect(shimwire.TypeHelloAck)
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

// Silence is refused on the clock, not the byte bound, which never fires on a connection that
// sends nothing — or a line that never ends (worker-stream-listener.ts:54-57).
func TestAHelloNotCompletedInTimeIsRejected(t *testing.T) {
	for name, payload := range map[string]string{"silence": "", "an unfinished line": `{"type":"hel`} {
		t.Run(name, func(t *testing.T) {
			h := startListener(t, harnessOptions{rpcTimeout: 50 * time.Millisecond})
			p := dial(t, h.listener.Addr())
			if payload != "" {
				p.writeRaw(payload)
			}
			p.awaitClosed()
			want := []string{"worker-stream: rejected hello (hello timeout)"}
			if got := h.logs.Lines(); !slices.Equal(got, want) {
				t.Fatalf("logs = %q, want %q", got, want)
			}
			if events := h.stop(); len(events) != 0 {
				t.Fatalf("a timed-out hello emitted %#v", events)
			}
		})
	}
}

// A peer that goes away before its hello is not a rejection: nothing was refused, and there is
// nothing for an operator to read.
func TestAConnectionThatClosesBeforeItsHelloLogsNothing(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hel`)
	p.conn.Close()
	if events := h.stop(); len(events) != 0 {
		t.Fatalf("events = %#v, want none", events)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

// A claim bound by a live connection keeps it: the second hello is refused and the first
// stream is untouched.
func TestAHelloForAClaimBoundByALiveConnectionIsRejected(t *testing.T) {
	h := startListener(t, harnessOptions{})
	first := h.connect(testToken)
	bound := h.conn()

	second := dial(t, h.listener.Addr())
	second.hello(testToken)
	second.awaitClosed()

	records := matchingRecords(h.logs, "worker-stream: rejected hello (already bound to a live stream)")
	if len(records) != 1 || records[0].Level != slog.LevelWarn {
		t.Fatalf("refusals = %#v, want one warning", records)
	}
	requireClaimAttrs(t, records[0], map[string]any{"claim": testClaim, "generation": uint64(3), "boundGeneration": uint64(3)})
	if h.conn() != bound {
		t.Fatal("the rejected hello replaced the live binding")
	}
	first.send(shimwire.AgentStart{})
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want the first stream's TurnStart", event)
	}
	if events := h.stop(); !slices.Equal(events, []Event{Closed{Claim: testClaim, Generation: testGeneration}}) {
		t.Fatalf("remaining events = %#v, want only the first stream's Closed", events)
	}
	first.awaitClosed()
}

// The reconnect case: once a claim's connection has closed, the shim's next hello with the same
// boot token binds a new connection in its place (worker-stream-listener.ts:106-115).
func TestAHelloReplacesABindingWhoseConnectionClosed(t *testing.T) {
	h := startListener(t, harnessOptions{})
	first := h.connect(testToken)
	old := h.conn()
	first.conn.Close()
	if event := h.next(); event != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Closed", event)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a closed connection is still registered")
	}

	h.connect(testToken)
	if h.conn() == old {
		t.Fatal("the reconnect did not replace the closed binding")
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("logs = %q, want none", lines)
	}
}

// Bytes that follow the hello in the same write are the stream's first frames, never lost to
// the hello's own read (worker-stream-listener.ts:86-103).
func TestFramesInTheHellosOwnWriteAreRead(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"boot-token-1"}` + "\n" + `{"type":"agent_start"}` + "\n")
	p.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Hello", event)
	}
	if event := h.next(); event != (TurnStart{Claim: testClaim}) {
		t.Fatalf("event = %#v, want TurnStart", event)
	}
}

func TestAwaitReturnsWhenTheRegistrationLands(t *testing.T) {
	h := startListener(t, harnessOptions{})
	awaited := make(chan error, 1)
	var got any
	go func() {
		conn, err := h.listener.Await(context.Background(), testClaim)
		got = conn
		awaited <- err
	}()
	select {
	case err := <-awaited:
		t.Fatalf("Await returned before any hello: %v", err)
	case <-time.After(20 * time.Millisecond):
	}
	h.connect(testToken)
	if err := awaitResult(t, awaited); err != nil {
		t.Fatalf("Await: %v", err)
	}
	if got != any(h.conn()) {
		t.Fatal("Await returned a connection other than the registered one")
	}
	// Already registered: at once.
	conn, err := h.listener.Await(context.Background(), testClaim)
	if err != nil || conn != any(h.conn()) {
		t.Fatalf("Await on a registered claim = %v, %v", conn, err)
	}
}

func TestAwaitHonoursItsContext(t *testing.T) {
	h := startListener(t, harnessOptions{})
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	conn, err := h.listener.Await(ctx, testClaim)
	if !errors.Is(err, context.DeadlineExceeded) || conn != nil {
		t.Fatalf("Await = %v, %v; want nil and context.DeadlineExceeded", conn, err)
	}
}

// The listener's context is its life: when it ends, every connection closes (each with its
// Closed event), Events() closes after them, a waiter is released, and the unix socket file is
// gone.
func TestTheListenerEndsWithItsContext(t *testing.T) {
	path := shortSocketPath(t)
	h := startListener(t, harnessOptions{addr: "unix://" + path})
	p := h.connect(testToken)
	pre := dial(t, h.listener.Addr())

	awaited := async(func() error {
		_, err := h.listener.Await(context.Background(), "legion-acme-LEGION-2-planner")
		return err
	})
	events := h.stop()
	if !slices.Equal(events, []Event{Closed{Claim: testClaim, Generation: testGeneration}}) {
		t.Fatalf("events after the context ended = %#v, want the one Closed", events)
	}
	if err := awaitResult(t, awaited); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Await after the listener ended = %v, want ErrListenerClosed", err)
	}
	if _, err := h.listener.Await(context.Background(), testClaim); !errors.Is(err, ErrListenerClosed) {
		t.Fatalf("Await on an ended listener = %v, want ErrListenerClosed", err)
	}
	p.awaitClosed()
	pre.awaitClosed()
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the socket file outlived the listener: %v", err)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("shutting down logged %q", lines)
	}
}

// A daemon that died without unlinking its socket leaves the file behind; the next daemon on the
// same state directory takes the path over. A path something still listens on is refused, and
// a path that is not a socket is never removed.
func TestAUnixSocketLeftByADeadListenerIsTakenOver(t *testing.T) {
	path := shortSocketPath(t)
	dead, err := net.Listen("unix", path)
	if err != nil {
		t.Fatalf("net.Listen: %v", err)
	}
	dead.(*net.UnixListener).SetUnlinkOnClose(false)
	dead.Close()

	h := startListener(t, harnessOptions{addr: "unix://" + path})
	h.connect(testToken)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if _, err := Listen(ctx, "unix://"+path, defaultResolver().resolve, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen took over a socket another listener is serving")
	}

	regular := shortSocketPath(t)
	if err := os.WriteFile(regular, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Listen(ctx, "unix://"+regular, defaultResolver().resolve, Options{RPCTimeout: time.Second}); err == nil {
		t.Fatal("Listen bound over a regular file")
	}
	if content, err := os.ReadFile(regular); err != nil || string(content) != "not a socket" {
		t.Fatalf("the regular file was touched: %q, %v", content, err)
	}
}

var testIdentity = shimwire.AgentSecretsHello{Thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.sig"}

func TestAHello2WithAnIdentityRegistersAndReportsIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	identity := testIdentity
	p.send(shimwire.Hello2{BootToken: testToken, AgentSecrets: &identity})
	p.expect(shimwire.TypeHelloAck)
	hello, ok := h.next().(Hello)
	if !ok || hello.Claim != testClaim || hello.Generation != testGeneration || hello.AgentSecrets == nil ||
		*hello.AgentSecrets != (AgentSecretsIdentity{Thumbprint: identity.Thumbprint, PodToken: identity.PodToken}) {
		t.Fatalf("event = %#v, want a Hello carrying the identity", hello)
	}
	if lines := h.logs.Lines(); len(lines) != 0 {
		t.Fatalf("an accepted hello2 logged %q", lines)
	}
}

func TestAHello2WithoutAnIdentityRegistersWithNone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.Hello2{BootToken: testToken})
	p.expect(shimwire.TypeHelloAck)
	if event := h.next(); event != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("event = %#v, want Hello{%s, %d} with no identity", event, testClaim, testGeneration)
	}
}

func TestAV1HelloIsRefusedByName(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.Hello{BootToken: testToken})
	p.awaitClosed()
	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "rejected hello (hello v1: the shim predates hello2") {
		t.Fatalf("log = %q, want one refusal naming the v1 hello", lines)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("the v1 hello registered")
	}
}

// launcherServe records the launcher connection a resolver accepted and the frames it read.
type launcherServe struct{ frames chan shimwire.Frame }

func (s *launcherServe) ServeLauncher(_ net.Conn, reader *bufio.Reader, _ *shimwire.Writer) {
	for {
		line, err := reader.ReadBytes('\n')
		if err != nil {
			close(s.frames)
			return
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			close(s.frames)
			return
		}
		s.frames <- frame
	}
}

// A role launcher's hello goes to the launcher acceptor, never to the claim resolver: an accepted
// one is acknowledged and handed its connection, and no claim connection or agent event comes of it.
func TestALauncherHelloReachesTheLauncherAcceptorAlone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	var got shimwire.LauncherHello
	h.listener.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		got = hello
		return served, shimwire.LauncherHelloAck{}, ""
	})
	p := dial(t, h.listener.Addr())
	hello := shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"}
	p.send(hello)
	p.expect(shimwire.TypeLauncherHelloAck)
	p.send(shimwire.LauncherState{})
	select {
	case frame := <-served.frames:
		if _, ok := frame.(shimwire.LauncherState); !ok {
			t.Fatalf("the launcher handler read %#v, want its state", frame)
		}
	case <-time.After(wait):
		t.Fatal("the accepted launcher's frames never reached its handler")
	}
	if got != hello {
		t.Fatalf("the acceptor saw %+v, want %+v", got, hello)
	}
	if _, ok := h.listener.Conn(testClaim); ok {
		t.Fatal("a launcher hello bound a claim connection")
	}
	if events := h.stop(); len(events) != 0 {
		t.Fatalf("a launcher connection emitted agent events %v", events)
	}
}

// The acknowledgement the listener writes is the one the resolver returned, member for member:
// the memory guard's settings are decided where the launcher is accepted (sandbox's
// LauncherResolver fills them for an issue pod alone), and a listener that wrote an ack of its
// own would hand every launcher none, which turns every pod's guard off.
func TestMemoryGuardTheListenerWritesTheResolversAcknowledgement(t *testing.T) {
	for _, tc := range []struct {
		name string
		ack  shimwire.LauncherHelloAck
	}{
		{"settings", shimwire.LauncherHelloAck{MemoryGuard: &shimwire.LauncherMemoryGuard{
			ActPercent: 70, FloorPercent: 20, WaitSeconds: 9, IntervalMilliseconds: 250,
		}}},
		{"none", shimwire.LauncherHelloAck{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
			h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
				return served, tc.ack, ""
			})
			p := dial(t, h.listener.Addr())
			p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
			got := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
			if !reflect.DeepEqual(got, tc.ack) {
				t.Fatalf("the launcher read %+v (memory guard %+v), want the resolver's %+v (memory guard %+v)",
					got, got.MemoryGuard, tc.ack, tc.ack.MemoryGuard)
			}
		})
	}
}

// What an accepted launcher's cache trimmer runs by travels on the ack the listener writes, and is
// read here from that line as a launcher reads it: an acceptor that hands settings has them reach
// the launcher whole, and one that hands none writes an ack with no member at all, the one absence
// that means "run no trimmer" (shimwire.LauncherHelloAck.VolumeTrim, INFRA-2009).
func TestTheLauncherHelloAckCarriesWhatItsAcceptorHanded(t *testing.T) {
	for name, handed := range map[string]*shimwire.LauncherVolumeTrim{
		"a daemon with trimmer settings": {HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60},
		"a daemon with none":             nil,
	} {
		t.Run(name, func(t *testing.T) {
			h := startListener(t, harnessOptions{})
			served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
			h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
				return served, shimwire.LauncherHelloAck{VolumeTrim: handed}, ""
			})
			p := dial(t, h.listener.Addr())
			p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
			ack := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
			switch {
			case handed == nil && ack.VolumeTrim != nil:
				t.Fatalf("the ack carries %+v, want no member at all", *ack.VolumeTrim)
			case handed != nil && ack.VolumeTrim == nil:
				t.Fatal("the ack carries no settings, want the ones its acceptor handed")
			case handed != nil && *ack.VolumeTrim != *handed:
				t.Fatalf("the ack carries %+v, want %+v", *ack.VolumeTrim, *handed)
			}
		})
	}
}

// A launcher the acceptor refuses is closed with nothing sent and its reason logged. The hello
// that arrives before any acceptor is installed is no longer one of these: it waits for the
// acceptor instead of being refused by name, which is what the two tests below measure.
func TestARefusedLauncherHelloIsClosedAndLogged(t *testing.T) {
	const reason = "launcher token is not current"
	h := startListener(t, harnessOptions{})
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return nil, shimwire.LauncherHelloAck{}, reason
	})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.LauncherHello{Token: "stale", Sandbox: "s", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	p.awaitClosed()
	if lines := h.logs.Lines(); len(lines) != 1 || !strings.Contains(lines[0], reason) {
		t.Fatalf("log = %q, want one refusal naming %q", lines, reason)
	}
}

// The boot window: the worker stream accepts from the moment it is bound, while the pod runtime
// installs its launcher acceptor only once that runtime is built and its informer caches have
// synced. A launcher that dials in between used to be refused by name and to dial again a second
// later, 904 times in one incident; it now waits, and the acceptor serves its hello on the
// connection it was already sent on — no reconnect, and the window is one log line instead of one
// per refusal. The ack it is served with carries the settings that acceptor handed, as an ack
// written without a wait does.
func TestALauncherHelloBeforeTheAcceptorIsServedAfterIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	// While no acceptor exists the hello is neither answered nor refused: it is parked.
	select {
	case frame := <-p.frames:
		t.Fatalf("a hello sent before the acceptor was answered with %s", frame.FrameType())
	case <-p.closed:
		t.Fatal("a hello sent before the acceptor was refused instead of waiting for it")
	case <-time.After(50 * time.Millisecond):
	}

	served := &launcherServe{frames: make(chan shimwire.Frame, 4)}
	handed := shimwire.LauncherVolumeTrim{HighPercent: 85, LowPercent: 70, MinAgeMinutes: 120, IntervalSeconds: 60}
	h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		return served, shimwire.LauncherHelloAck{VolumeTrim: &handed}, ""
	})

	ack := p.expect(shimwire.TypeLauncherHelloAck).(shimwire.LauncherHelloAck)
	if ack.VolumeTrim == nil || *ack.VolumeTrim != handed {
		t.Fatalf("the ack served after the wait carries %v, want %+v", ack.VolumeTrim, handed)
	}
	// The same connection, and now the handler's: what the launcher sends next reaches it.
	p.send(shimwire.LauncherState{})
	select {
	case frame := <-served.frames:
		if _, ok := frame.(shimwire.LauncherState); !ok {
			t.Fatalf("the launcher handler read %#v, want the state the waiting launcher sent", frame)
		}
	case <-time.After(wait):
		t.Fatal("the served launcher's frames never reached its handler")
	}
	lines := h.logs.Lines()
	if len(lines) != 1 || !strings.Contains(lines[0], "the launcher acceptor is installed") || !strings.Contains(lines[0], "hellos=1") {
		t.Fatalf("logs = %q, want one line reporting the window the one hello waited in", lines)
	}
}

// The wait is bounded, because an acceptor that never arrives must not hold a launcher silent:
// past the bound the hello gets the refusal it always got, named, logged once, with nothing
// written to the connection, and the launcher dials again.
func TestALauncherHelloIsRefusedOnceTheWaitRunsOut(t *testing.T) {
	const launcherWait = 50 * time.Millisecond
	h := startListener(t, harnessOptions{launcherWait: launcherWait})
	p := dial(t, h.listener.Addr())
	sent := time.Now()
	p.send(shimwire.LauncherHello{Token: "launcher-token", Sandbox: "legion-legion-legion-208", Role: "tester", PodUID: "pod-1", LauncherID: "l-1"})
	p.awaitClosed()
	if waited := time.Since(sent); waited < launcherWait {
		t.Fatalf("the hello was refused after %s, want the whole %s wait first", waited, launcherWait)
	}
	want := []string{"worker-stream: rejected hello (launcher acceptor unavailable)"}
	if got := h.logs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
}

func TestAHello2WithAMalformedIdentityIsRefused(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.writeRaw(`{"type":"hello2","bootToken":"` + testToken + `","agentSecrets":{"thumbprint":"short","podToken":"a.b.c"}}` + "\n")
	p.awaitClosed()
	if lines := h.logs.Lines(); len(lines) != 1 || !strings.Contains(lines[0], "rejected hello (malformed hello)") {
		t.Fatalf("log = %q", lines)
	}
}

// A mark a consumer asks for (Drain) comes behind every event the listener had queued when it was
// asked for, and before every event queued after: the hello of a connection registered before the
// call, then the mark, then the answer of a frame sent after it. What the consumer closes is what
// the asker waits on. An ended listener queues no mark, and its answer is closed at once.
func TestADrainMarkFollowsEveryEventQueuedBeforeIt(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	done := h.listener.Drain(testClaim)
	if got := h.next(); got != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first event = %#v, want the hello queued before the mark", got)
	}
	mark, ok := h.next().(Drained)
	if !ok || mark.Claim != testClaim {
		t.Fatalf("second event = %#v, want the mark of %s", mark, testClaim)
	}
	select {
	case <-done:
		t.Fatal("the mark's answer is closed before its consumer handled it")
	default:
	}
	close(mark.Done)
	<-done
	p.send(shimwire.Raw{Type: "message_end", JSON: []byte(`{"type":"message_end","message":{"role":"assistant","provider":"second","model":"second-model"}}`)})
	if got := h.next(); got != (Answered{Claim: testClaim, Provider: "second", Model: "second-model", Generation: testGeneration}) {
		t.Fatalf("third event = %#v, want the answer read after the mark", got)
	}
	h.stop()
	select {
	case <-h.listener.Drain(testClaim):
	default:
		t.Fatal("an ended listener's mark is not answered at once")
	}
}

type writeFailureListener struct {
	net.Listener
	failAt   int
	accepted int
}

func (l *writeFailureListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil {
		l.accepted++
		if l.accepted == 1 {
			conn = &writeFailureConn{Conn: conn, failAt: l.failAt}
		}
	}
	return conn, err
}

type writeFailureConn struct {
	net.Conn
	writes int
	failAt int
}

func (c *writeFailureConn) Write(p []byte) (int, error) {
	c.writes++
	if c.writes == c.failAt {
		return 0, errors.New("accepted connection's injected write failure")
	}
	return c.Conn.Write(p)
}

func failAcceptedWrite(at int) func(string, string) (net.Listener, error) {
	return func(network, address string) (net.Listener, error) {
		listener, err := net.Listen(network, address)
		if err != nil {
			return nil, err
		}
		return &writeFailureListener{Listener: listener, failAt: at}, nil
	}
}

type countedLauncher struct{ starts atomic.Int32 }

func (l *countedLauncher) ServeLauncher(net.Conn, *bufio.Reader, *shimwire.Writer) {
	l.starts.Add(1)
}

func matchingRecords(log *logRecorder, message string) []slog.Record {
	var records []slog.Record
	for _, record := range log.Records() {
		if record.Message == message {
			records = append(records, record)
		}
	}
	return records
}

func requireClaimAttrs(t *testing.T, record slog.Record, want map[string]any) {
	t.Helper()
	got := map[string]any{}
	record.Attrs(func(attr slog.Attr) bool {
		switch attr.Key {
		case "claim", "generation", "boundGeneration":
			got[attr.Key] = attr.Value.Any()
		}
		return true
	})
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s attributes = %#v, want %#v", record.Message, got, want)
	}
}

func TestEachRefusedHelloLineNamesWhatTheDaemonKnowsOfItsClaim(t *testing.T) {
	const v1Reason = "hello v1: the shim predates hello2 (daemon API contract 8); rebuild the worker image or the pane's legion binary from this daemon's commit"
	for _, row := range []struct {
		name, reason, payload                                  string
		bound, stale, newer, failAck, launcher, accept, refuse bool
		known                                                  bool
	}{
		{name: "not json", reason: "not json", payload: "nope\n"},
		{name: "nonobject", reason: "malformed hello", payload: "123\n"},
		{name: "wrong type", reason: "malformed hello", payload: `{"type":"hi","bootToken":"boot-token-1"}` + "\n"},
		{name: "missing token", reason: "malformed hello", payload: `{"type":"hello2"}` + "\n"},
		{name: "empty token", reason: "malformed hello", payload: `{"type":"hello2","bootToken":""}` + "\n"},
		{name: "nonstring token", reason: "malformed hello", payload: `{"type":"hello2","bootToken":7}` + "\n"},
		{name: "bad identity", reason: "malformed hello", payload: `{"type":"hello2","bootToken":"boot-token-1","agentSecrets":{"thumbprint":"short","podToken":"a.b.c"}}` + "\n"},
		{name: "too long", reason: "hello too long", payload: strings.Repeat("a", shimwire.MaxHelloBytes+1)},
		{name: "timeout", reason: "hello timeout"},
		{name: "v1", reason: v1Reason, payload: `{"type":"hello","bootToken":"boot-token-1"}` + "\n"},
		{name: "bad launcher", reason: "malformed launcher hello", payload: `{"type":"launcher_hello"}` + "\n"},
		{name: "no acceptor", reason: "launcher acceptor unavailable", launcher: true},
		{name: "acceptor refusal", reason: "launcher token is not current", launcher: true, refuse: true},
		{name: "default acceptor refusal", reason: "launcher refused", launcher: true, refuse: true, accept: true},
		{name: "unknown token", reason: "unknown boot token"},
		{name: "stale", reason: "stale worker generation", stale: true, known: true},
		{name: "stale with binding", reason: "stale worker generation", stale: true, known: true, bound: true},
		{name: "same bound", reason: "already bound to a live stream", known: true, bound: true},
		{name: "older bound", reason: "already bound to a live stream of an older generation, which has been told to stop", known: true, bound: true, newer: true},
		{name: "worker ack failure", reason: "connection closed before hello_ack", known: true, failAck: true},
		{name: "launcher ack failure", reason: "connection closed before launcher_hello_ack", launcher: true, accept: true, failAck: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			resolve := &resolver{fn: func(token string) (claim.Token, uint64, bool, bool, error) {
				if token == "bound" {
					return testClaim, 3, false, true, nil
				}
				generation := uint64(3)
				if row.stale {
					generation = 2
				} else if row.newer {
					generation = 4
				}
				return testClaim, generation, row.stale, row.known, nil
			}}
			options := harnessOptions{resolver: resolve, rpcTimeout: 100 * time.Millisecond, launcherWait: 10 * time.Millisecond}
			if row.failAck {
				options.listen = failAcceptedWrite(1)
			}
			h := startListener(t, options)
			if row.bound {
				h.connect("bound")
			}
			handler := &countedLauncher{}
			if row.accept || row.refuse {
				h.listener.SetLauncherResolver(func(shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
					if row.refuse {
						reason := "launcher token is not current"
						if row.accept {
							reason = ""
						}
						return nil, shimwire.LauncherHelloAck{}, reason
					}
					return handler, shimwire.LauncherHelloAck{}, ""
				})
			}
			p := dial(t, h.listener.Addr())
			switch {
			case row.payload != "":
				p.writeRaw(row.payload)
			case row.launcher:
				p.send(shimwire.LauncherHello{Token: "token", Sandbox: "sandbox", Role: "tester", PodUID: "pod", LauncherID: "launcher"})
			case row.name != "timeout":
				p.hello(testToken)
			}
			p.awaitHangUp()
			message := "worker-stream: rejected hello (" + row.reason + ")"
			// A hello_ack write that fails closes the connection inside the write
			// (connWriter.closeOnError), before serve logs the refusal, so the hang-up can come
			// ahead of the line.
			awaitRecord(t, h.logs, message)
			records := matchingRecords(h.logs, message)
			if len(records) != 1 || records[0].Level != slog.LevelWarn {
				t.Fatalf("refusal records = %#v; log = %q", records, h.logs.Lines())
			}
			want := map[string]any{}
			if row.known {
				generation := uint64(3)
				if row.stale {
					generation = 2
				}
				if row.newer {
					generation = 4
				}
				want["claim"], want["generation"] = testClaim, generation
				if row.bound {
					want["boundGeneration"] = uint64(3)
				}
			}
			requireClaimAttrs(t, records[0], want)
			if !row.bound {
				if _, bound := h.listener.Conn(testClaim); bound {
					t.Fatal("refused hello registered a binding")
				}
			}
			if starts := handler.starts.Load(); starts != 0 {
				t.Fatalf("launcher handler started %d times after a refused hello", starts)
			}
			for _, event := range h.stop() {
				if _, ok := event.(Hello); ok {
					t.Fatalf("refused hello emitted %#v", event)
				}
			}
		})
	}
}

func awaitRecord(t *testing.T, log *logRecorder, message string) slog.Record {
	t.Helper()
	testwait.Eventually(t, message, func() bool { return len(matchingRecords(log, message)) != 0 })
	return matchingRecords(log, message)[0]
}

// A pass mark (Pass) comes behind every event the listener had queued when it was asked for. Asked
// once a connection is gone from Conn, it comes behind every frame that connection sent: here its
// final totals and its Closed. What the consumer closes is what the asker waits on. An ended
// listener queues no mark, and its answer is closed at once.
func TestAPassMarkFollowsEveryFrameOfAConnectionThatIsGone(t *testing.T) {
	h := startListener(t, harnessOptions{})
	p := dial(t, h.listener.Addr())
	p.hello(testToken)
	p.expect(shimwire.TypeHelloAck)
	final := shimwire.Totals{Read: 1, Counts: []shimwire.ModelCount{}}
	p.send(shimwire.ModelTotalsFinal{Totals: final})
	p.conn.Close()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
		if _, ok := h.listener.Conn(testClaim); !ok {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the closed connection is still answered by Conn after 10 s")
		}
	}
	done := h.listener.Pass()
	if got := h.next(); got != (Hello{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("first event = %#v, want the hello", got)
	}
	if got, ok := h.next().(FinalTotals); !ok || got.Claim != testClaim || got.Totals.Read != 1 {
		t.Fatalf("second event = %#v, want the final totals the connection sent", got)
	}
	if got := h.next(); got != (Closed{Claim: testClaim, Generation: testGeneration}) {
		t.Fatalf("third event = %#v, want the connection's Closed", got)
	}
	mark, ok := h.next().(Passed)
	if !ok {
		t.Fatalf("fourth event = %#v, want the pass mark", mark)
	}
	select {
	case <-done:
		t.Fatal("the mark's answer is closed before its consumer took it")
	default:
	}
	close(mark.Done)
	<-done
	h.stop()
	select {
	case <-h.listener.Pass():
	default:
		t.Fatal("an ended listener's mark is not answered at once")
	}
}
