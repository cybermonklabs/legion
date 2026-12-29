package main

import (
	"bufio"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

// The launcher's own connection over wss:// verifies the daemon with the bundle that
// LEGION_WORKER_STREAM_CA_FILE names, and with nothing else, before it sends any credential. Each
// case runs `legion launcher` with its own environment against a TLS stand-in for the daemon that
// counts its TCP connections, the HTTP requests on them (a WebSocket upgrade is one), and the
// frames after an upgrade: the launcher's first frame is a launcher_hello that carries the role's
// launcher token. The case with the stand-in's own CA is the control: the same stand-in sees the
// upgrade and the token there, so a zero in the other cases is a refusal and not a blind count.
func TestTheLauncherCommandTrustsOnlyTheCABundleItIsGiven(t *testing.T) {
	t.Parallel()
	other := pemFile(t, selfSignedCA(t))
	for _, tc := range []struct {
		name string
		// bundle and systemRoots are the files LEGION_WORKER_STREAM_CA_FILE and SSL_CERT_FILE
		// name; "daemon" is the stand-in's own certificate.
		bundle, systemRoots string
		trusted             bool
	}{
		{name: "control: the daemon's CA", bundle: "daemon", trusted: true},
		{name: "another CA's bundle", bundle: other},
		{name: "a certificate only the system roots trust", bundle: other, systemRoots: "daemon"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDaemonStandIn(t)
			pick := func(name string) string {
				if name == "daemon" {
					return d.caFile
				}
				return name
			}
			env := []string{caFileVariable + "=" + pick(tc.bundle)}
			if tc.systemRoots != "" {
				env = append(env, "SSL_CERT_FILE="+pick(tc.systemRoots), "SSL_CERT_DIR="+t.TempDir())
			}
			launcher := startWSSLauncher(t, d.address(), env)
			if tc.trusted {
				hello := testwait.Receive(t, "the launcher_hello on the upgraded connection", d.frames)
				if !isHelloOf(hello, "controller", "token-controller") {
					t.Fatalf("the first frame after the upgrade = %#v, want the controller's launcher_hello with its token", hello)
				}
				return
			}
			if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool { return d.closedBeforeARequest() > 0 }) {
				t.Fatalf("the stand-in saw no connection that closed before its first request, as a refused TLS handshake does; the launcher wrote: %s", launcher.logged())
			}
			if requests, frames := d.requestCount(), len(d.frames); requests != 0 || frames != 0 {
				t.Fatalf("the stand-in got %d requests and %d frames from a launcher that cannot verify it; want none. The launcher wrote: %s",
					requests, frames, launcher.logged())
			}
			if launcher.exited() {
				t.Fatalf("the launcher exited; want it to keep dialing a daemon it cannot verify. It wrote: %s", launcher.logged())
			}
		})
	}
}

// A launcher with no bundle it can use, or a ws:// address, stops before it dials: it exits
// non-zero and the stand-in accepts no connection. The control is the case above that trusts the
// stand-in, where the same count rises.
func TestTheLauncherCommandRefusesAWSSStreamItCannotVerifyBeforeItDials(t *testing.T) {
	t.Parallel()
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, []byte("no certificate here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, scheme string
		env          []string
		// names is a word the refusal must name, so it says what the operator must fix.
		names string
	}{
		{name: "no bundle named", scheme: "wss", names: caFileVariable},
		{name: "an unreadable bundle", scheme: "wss", env: []string{caFileVariable + "=" + t.TempDir()}, names: caFileVariable},
		{name: "an empty bundle", scheme: "wss", env: []string{caFileVariable + "=" + empty}, names: caFileVariable},
		{name: "a ws:// address", scheme: "ws", names: "ws://"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d := newDaemonStandIn(t)
			env := tc.env
			if tc.scheme == "ws" {
				env = []string{caFileVariable + "=" + d.caFile}
			}
			launcher := startWSSLauncher(t, tc.scheme+"://"+d.server.Listener.Addr().String()+"/stream", env)
			testwait.Receive(t, "the launcher's exit", launcher.ended)
			if launcher.code == 0 {
				t.Fatalf("the launcher exited 0; want a refusal. It wrote: %s", launcher.logged())
			}
			if !strings.Contains(launcher.logged(), tc.names) {
				t.Fatalf("the launcher's refusal does not name %s: %s", tc.names, launcher.logged())
			}
			if n := d.connectionCount(); n != 0 {
				t.Fatalf("the stand-in accepted %d connections; want the launcher to refuse before it dials", n)
			}
		})
	}
}

// caFileVariable is the launcher's contract with the runtime that starts it (plan task l5-wss), spelled
// out here so a change to its name in the code fails these tests.
const caFileVariable = "LEGION_WORKER_STREAM_CA_FILE"

// daemonStandIn is a TLS server on the worker stream's path that upgrades as the daemon does and
// reports every frame it reads after an upgrade.
type daemonStandIn struct {
	server *httptest.Server
	caFile string
	frames chan shimwire.Frame

	mu                    sync.Mutex
	connections, requests int
	closedEarly           int
	active                map[net.Conn]bool
}

func newDaemonStandIn(t *testing.T) *daemonStandIn {
	t.Helper()
	d := &daemonStandIn{frames: make(chan shimwire.Frame, 16), active: map[net.Conn]bool{}}
	d.server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		d.requests++
		d.mu.Unlock()
		conn, err := transport.Upgrade(w, r, clock.Real())
		if err != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				return
			}
			d.frames <- frame
		}
	}))
	d.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	d.server.Config.ConnState = func(c net.Conn, state http.ConnState) {
		d.mu.Lock()
		defer d.mu.Unlock()
		switch state {
		case http.StateNew:
			d.connections++
		case http.StateActive:
			d.active[c] = true
		case http.StateClosed:
			if !d.active[c] {
				d.closedEarly++
			}
		}
	}
	d.server.StartTLS()
	t.Cleanup(d.server.Close)
	d.caFile = pemFile(t, d.server.Certificate().Raw)
	return d
}

func (d *daemonStandIn) address() string {
	return "wss://" + d.server.Listener.Addr().String() + "/stream"
}

func (d *daemonStandIn) connectionCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.connections
}

func (d *daemonStandIn) requestCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.requests
}

func (d *daemonStandIn) closedBeforeARequest() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.closedEarly
}

type wssLauncher struct {
	log   string
	ended chan struct{}
	code  int
}

func (l *wssLauncher) logged() string {
	written, _ := os.ReadFile(l.log)
	return string(written)
}

func (l *wssLauncher) exited() bool {
	select {
	case <-l.ended:
		return true
	default:
		return false
	}
}

// startWSSLauncher runs a copy of legion as the controller pod's launcher dialing address, with
// env in place of the test's own worker-stream CA and system-root settings.
func startWSSLauncher(t *testing.T, address string, env []string) *wssLauncher {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token-controller\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	l := &wssLauncher{log: filepath.Join(dir, "launcher.log"), ended: make(chan struct{})}
	logFile, err := os.Create(l.log)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	cmd := exec.Command(legionCopy(t), "launcher", "--connect", address, "--sandbox", "s", "--pod-uid", "p",
		"--token-file", token, "--role", "controller", "--private-dir", private)
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		if name != caFileVariable && name != "SSL_CERT_FILE" && name != "SSL_CERT_DIR" {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(append(cmd.Env, testMainEnv+"=1"), env...)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		_ = cmd.Wait()
		l.code = cmd.ProcessState.ExitCode()
		close(l.ended)
	}()
	t.Cleanup(func() {
		if !l.exited() {
			_ = cmd.Process.Kill()
			<-l.ended
		}
	})
	return l
}

func selfSignedCA(t *testing.T) []byte {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func pemFile(t *testing.T, der []byte) string {
	t.Helper()
	name := filepath.Join(t.TempDir(), fmt.Sprintf("ca-%x.pem", der[len(der)-4:]))
	if err := os.WriteFile(name, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return name
}
