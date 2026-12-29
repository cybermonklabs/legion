package stream

import (
	"bufio"
	"context"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/launcher"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
)

func TestWorkerStreamOverTLS(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + "/stream"
	var hello2s atomic.Int32
	l, err := Listen(ctx, address, countBootTokens(&hello2s), Options{RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range l.Events() {
		}
	}()
	launcherHello := make(chan shimwire.LauncherHello, 1)
	launcherState := make(chan error, 1)
	l.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		launcherHello <- hello
		return readLauncherState{launcherState}, shimwire.LauncherHelloAck{}, ""
	})
	server.Config = api.NewServer("127.0.0.1", 0, api.Options{WorkerStream: l, Project: "test", DispatchProject: "TEST"})
	server.StartTLS()
	ca := writeWorkerTestCA(t, server.Certificate().Raw)
	privateDir := t.TempDir()
	launchDone := make(chan error, 1)
	go func() {
		launchDone <- launcher.Run(ctx, launcher.Config{Connect: address, StreamCAFile: ca, Token: "launcher-token", Sandbox: "test", Role: "builder", PodUID: "pod-uid", PrivateDir: privateDir, Stdout: io.Discard, Stderr: io.Discard})
	}()
	defer func() { cancel(); <-launchDone }()
	select {
	case hello := <-launcherHello:
		if hello.Token != "launcher-token" || hello.Role != "builder" {
			t.Fatalf("unexpected launcher hello: role %q", hello.Role)
		}
	case err := <-launchDone:
		launchDone <- err
		t.Fatalf("launcher exited: %v", err)
	case <-ctx.Done():
		t.Fatal("no launcher_hello")
	}
	select {
	case err := <-launcherState:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("launcher did not receive its acknowledgement")
	}
	resp, err := server.Client().Get(server.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("health on the same port: %s", resp.Status)
	}
	var health api.Health
	if err := json.NewDecoder(resp.Body).Decode(&health); err != nil || health.Project != "test" {
		t.Fatalf("daemon API health = %+v, %v", health, err)
	}
	if n := hello2s.Load(); n != 0 {
		t.Fatalf("the daemon resolved %d hello2 boot tokens; the launcher registers its role with launcher_hello", n)
	}
}

// Under INFRA-8609's launcher contract the launcher keeps one connection to the daemon for each
// role, and the role's launcher_hello on that connection, with the role's own launcher token, is
// what registers the role; no worker shim dials, so no hello2 reaches the daemon. A launcher of
// three roles dials wss:// with a test CA: the two roles whose tokens the test daemon holds are each
// acknowledged on a connection of their own, which the launcher answers with its launcher_state,
// and the third role sends the token its file still holds, which the test daemon no longer holds
// and refuses. The daemon's own refusal of such a token (sandbox's launcher resolver) is tested in
// sandbox_test.
func TestALauncherRegistersEachRoleOnItsOwnWSSConnection(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + "/stream"
	var hello2s atomic.Int32
	l, err := Listen(ctx, address, countBootTokens(&hello2s), Options{RPCTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for range l.Events() {
		}
	}()
	inFiles := map[string]string{"tester": "tester-token", "reviewer": "reviewer-token", "builder": "builder-token-before-rotation"}
	current := map[string]string{"tester": "tester-token", "reviewer": "reviewer-token", "builder": "builder-token-after-rotation"}
	rolesDir := t.TempDir()
	for role, token := range inFiles {
		dir := filepath.Join(rolesDir, role, launcher.RoleLauncherDir)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, launcher.LauncherTokenFile), []byte(token+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	registered := make(chan roleRegistration, 8)
	refused := make(chan shimwire.LauncherHello, 8)
	l.SetLauncherResolver(func(hello shimwire.LauncherHello) (LauncherHandler, shimwire.LauncherHelloAck, string) {
		if hello.Token != current[hello.Role] {
			refused <- hello
			return nil, shimwire.LauncherHelloAck{}, "launcher token is not current"
		}
		return roleConnection{hello: hello, registered: registered, hello2s: &hello2s}, shimwire.LauncherHelloAck{}, ""
	})
	server.Config = api.NewServer("127.0.0.1", 0, api.Options{WorkerStream: l, Project: "test", DispatchProject: "TEST"})
	server.StartTLS()
	launchDone := make(chan error, 1)
	go func() {
		launchDone <- launcher.Run(ctx, launcher.Config{
			Connect: address, StreamCAFile: writeWorkerTestCA(t, server.Certificate().Raw), Sandbox: "test", PodUID: "pod-uid",
			RolesDir: rolesDir, Roles: []string{"tester", "reviewer", "builder"}, Stdout: io.Discard, Stderr: io.Discard,
		})
	}()
	defer func() { cancel(); <-launchDone }()

	roles := map[string]roleRegistration{}
	for len(roles) < 2 {
		select {
		case got := <-registered:
			if got.err != nil {
				t.Fatalf("role %s's first frame after its acknowledgement: %v", got.hello.Role, got.err)
			}
			if _, again := roles[got.hello.Role]; again {
				t.Fatalf("role %s registered twice", got.hello.Role)
			}
			roles[got.hello.Role] = got
		case err := <-launchDone:
			launchDone <- err
			t.Fatalf("the launcher exited: %v", err)
		case <-ctx.Done():
			t.Fatalf("registered %v before the test's bound; want tester and reviewer", slices.Sorted(maps.Keys(roles)))
		}
	}
	for _, role := range []string{"tester", "reviewer"} {
		got, ok := roles[role]
		if !ok {
			t.Fatalf("role %s was not registered; registered %v", role, roles)
		}
		if got.hello.Token != inFiles[role] || got.hello.Sandbox != "test" || got.hello.PodUID != "pod-uid" {
			t.Fatalf("role %s's launcher_hello = %+v, want its own token from its file, the sandbox and the pod", role, got.hello)
		}
	}
	if roles["tester"].conn == roles["reviewer"].conn || roles["tester"].hello.LauncherID == roles["reviewer"].hello.LauncherID {
		t.Fatalf("tester and reviewer registered on %s and %s as launchers %q and %q; want a connection and a launcher id for each role",
			roles["tester"].conn, roles["reviewer"].conn, roles["tester"].hello.LauncherID, roles["reviewer"].hello.LauncherID)
	}
	select {
	case hello := <-refused:
		if hello.Role != "builder" || hello.Token != inFiles["builder"] {
			t.Fatalf("the daemon refused %s with token %q; want builder with the token its file still holds", hello.Role, hello.Token)
		}
	case <-ctx.Done():
		t.Fatal("builder's launcher_hello with a token the daemon no longer holds never reached the daemon")
	}
	if n := hello2s.Load(); n != 0 {
		t.Fatalf("the daemon saw %d hello2 frames; the launcher registers each role with launcher_hello and no shim dials", n)
	}
}

// countBootTokens is a boot-token resolver that registers no worker and counts each hello2 that
// reaches the listener, since a hello2 is the only frame that makes the listener resolve one.
func countBootTokens(n *atomic.Int32) HelloResolver {
	return func(string) (claim.Token, uint64, bool, bool, error) {
		n.Add(1)
		return "", 0, false, false, nil
	}
}

// roleRegistration is one launcher connection the test daemon acknowledged: the hello it took,
// the connection's remote address, and whether the launcher's next frame was its launcher_state.
type roleRegistration struct {
	hello shimwire.LauncherHello
	conn  string
	err   error
}

// roleConnection reads one acknowledged launcher connection: its first frame must be the
// launcher_state the launcher sends only after it reads its acknowledgement, and each later
// hello2 on it is counted.
type roleConnection struct {
	hello      shimwire.LauncherHello
	registered chan<- roleRegistration
	hello2s    *atomic.Int32
}

func (r roleConnection) ServeLauncher(conn net.Conn, reader *bufio.Reader, _ *shimwire.Writer) {
	frames := shimwire.NewReader(reader)
	line, err := frames.ReadLine()
	if err == nil {
		var frame shimwire.Frame
		if frame, err = shimwire.Decode(line); err == nil && frame.FrameType() != shimwire.TypeLauncherState {
			err = fmt.Errorf("got %s, want launcher_state", frame.FrameType())
		}
	}
	r.registered <- roleRegistration{hello: r.hello, conn: conn.RemoteAddr().String(), err: err}
	for err == nil {
		if line, err = frames.ReadLine(); err == nil {
			if frame, decodeErr := shimwire.Decode(line); decodeErr == nil && frame.FrameType() == shimwire.TypeHello2 {
				r.hello2s.Add(1)
			}
		}
	}
}

func TestWSSHelloTimeoutLogsRefusal(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), wait)
	defer cancel()
	server := httptest.NewUnstartedServer(nil)
	defer server.Close()
	address := "wss://" + server.Listener.Addr().String() + "/stream"
	logs := &logRecorder{}
	l, err := Listen(ctx, address, defaultResolver().resolve, Options{
		RPCTimeout: 50 * time.Millisecond,
		Log:        slog.New(logs),
	})
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = l
	server.StartTLS()
	dial, err := transport.NewDial("wss", writeWorkerTestCA(t, server.Certificate().Raw))
	if err != nil {
		t.Fatal(err)
	}
	peer, err := dial(ctx, address)
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	deadline, _ := ctx.Deadline()
	if err := peer.SetReadDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	var buf [1]byte
	if _, err := peer.Read(buf[:]); err == nil {
		t.Fatal("the silent peer was not refused")
	}
	want := []string{"worker-stream: rejected hello (hello timeout)"}
	if got := logs.Lines(); !slices.Equal(got, want) {
		t.Fatalf("logs = %q, want %q", got, want)
	}
}

func writeWorkerTestCA(t *testing.T, certificate []byte) string {
	t.Helper()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certificate}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ca
}

type readLauncherState struct{ done chan<- error }

func (r readLauncherState) ServeLauncher(_ net.Conn, reader *bufio.Reader, _ *shimwire.Writer) {
	line, err := reader.ReadBytes('\n')
	if err == nil {
		var frame shimwire.Frame
		frame, err = shimwire.Decode(line)
		if err == nil && frame.FrameType() != shimwire.TypeLauncherState {
			err = fmt.Errorf("expected launcher_state, got %s", frame.FrameType())
		}
	}
	r.done <- err
	if err == nil {
		_, _ = io.Copy(io.Discard, reader)
	}
}
