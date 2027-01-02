package transport

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
)

func TestWorkerStreamRefusesAnotherAuthority(t *testing.T) {
	t.Parallel()
	var upgrades atomic.Int32
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upgrades.Add(1)
		if c, err := Upgrade(w, r, clock.Real()); err == nil {
			c.Close()
		}
	}))
	defer server.Close()
	address := "wss" + strings.TrimPrefix(server.URL, "https") + "/stream"
	wrong := writeCA(t, otherCertificate(t))
	if c, err := wrong.DialContext(t.Context(), address); err == nil {
		c.Close()
		t.Fatal("another authority's certificate passed the TLS handshake")
	} else if !errors.As(err, new(x509.UnknownAuthorityError)) {
		t.Fatalf("expected unknown certificate authority, got %v", err)
	}
	if got := upgrades.Load(); got != 0 {
		t.Fatalf("untrusted peer got %d upgrade requests", got)
	}
	good := writeCA(t, server.Certificate().Raw)
	c, err := good.DialContext(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	c.Close()
	if got := upgrades.Load(); got != 1 {
		t.Fatalf("trusted peer got %d upgrade requests, want one", got)
	}
}

func TestWorkerStreamPreservesDeadlineErrors(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r, clock.Real())
		if err != nil {
			return
		}
		defer c.Close()
		<-release
	}))
	defer server.Close()
	defer close(release)
	address := "wss" + strings.TrimPrefix(server.URL, "https") + "/stream"
	d := writeCA(t, server.Certificate().Raw)
	for _, tc := range []struct {
		name string
		op   func(net.Conn, []byte) (int, error)
		set  func(net.Conn, time.Time) error
	}{
		{"read", net.Conn.Read, net.Conn.SetReadDeadline},
		{"write", net.Conn.Write, net.Conn.SetWriteDeadline},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := d.DialContext(t.Context(), address)
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := tc.set(c, time.Now().Add(-time.Second)); err != nil {
				t.Fatal(err)
			}
			if _, err := tc.op(c, []byte{0}); !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("expired worker-stream %s: got %v, want os.ErrDeadlineExceeded", tc.name, err)
			}
		})
	}
}

func TestBothEndsOfAWorkerStreamDeriveTheSameKeyingMaterial(t *testing.T) {
	t.Parallel()
	const label, claim = "EXPORTER-legion-harness-enrollment", "legion-acme-acme-945-implementer"
	type exported struct {
		state tls.ConnectionState
		ok    bool
	}
	served := make(chan exported, 1)
	release := make(chan struct{})
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c, err := Upgrade(w, r, clock.Real())
		if err != nil {
			served <- exported{}
			return
		}
		defer c.Close()
		state, ok := ConnectionState(c)
		served <- exported{state, ok}
		<-release
	}))
	defer server.Close()
	defer close(release)
	address := "wss" + strings.TrimPrefix(server.URL, "https") + "/stream"
	c, err := writeCA(t, server.Certificate().Raw).DialContext(t.Context(), address)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	dialed, ok := ConnectionState(c)
	if !ok || !dialed.HandshakeComplete || dialed.Version != tls.VersionTLS13 {
		t.Fatalf("the dialing end has no TLS 1.3 state: ok %t, version %x", ok, dialed.Version)
	}
	upgraded := <-served
	if !upgraded.ok || !upgraded.state.HandshakeComplete || upgraded.state.Version != tls.VersionTLS13 {
		t.Fatalf("the upgrading end has no TLS 1.3 state: ok %t, version %x", upgraded.ok, upgraded.state.Version)
	}
	mine, err := dialed.ExportKeyingMaterial(label, []byte(claim), 32)
	if err != nil {
		t.Fatal(err)
	}
	theirs, err := upgraded.state.ExportKeyingMaterial(label, []byte(claim), 32)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(mine, theirs) {
		t.Fatal("the two ends of one worker stream derived different keying material")
	}
	other, err := dialed.ExportKeyingMaterial(label, []byte("legion-acme-acme-946-implementer"), 32)
	if err != nil || bytes.Equal(mine, other) {
		t.Fatalf("another claim derived the same keying material: %v", err)
	}
}

func TestAConnectionThatIsNoWorkerStreamHasNoTLSState(t *testing.T) {
	t.Parallel()
	plain, peer := net.Pipe()
	defer plain.Close()
	defer peer.Close()
	if _, ok := ConnectionState(plain); ok {
		t.Fatal("a plain connection reported a TLS state")
	}
}

func TestWorkerStreamPingsSurviveAnIdleProxy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		client, server bool
	}{
		{name: "pings disabled control"},
		{name: "client pings", client: true},
		{name: "server pings", server: true},
		{name: "both ends ping", client: true, server: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Unix(0, 0)
			clk := clocktest.New(start)
			stopped := clocktest.New(start)
			clientClock, serverClock := stopped, stopped
			armedTimers := 1
			if tc.server {
				serverClock = clk
				armedTimers++
			}
			if tc.client {
				clientClock = clk
				armedTimers++
			}
			server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				c, err := Upgrade(w, r, serverClock)
				if err != nil {
					return
				}
				defer c.Close()
				var buf [32]byte
				for {
					n, err := c.Read(buf[:])
					if err != nil {
						return
					}
					if _, err := c.Write(buf[:n]); err != nil {
						return
					}
				}
			}))
			defer server.Close()
			proxy := newIdleProxy(t, clk, server.Listener.Addr().String())
			d := writeCA(t, server.Certificate().Raw)
			d.clock = clientClock
			c, err := d.DialContext(t.Context(), "wss://"+proxy.listener.Addr().String()+"/stream")
			if err != nil {
				t.Fatal(err)
			}
			defer c.Close()
			if err := echo(c); err != nil {
				t.Fatalf("control starts on a live stream: %v", err)
			}
			if armedTimers > 1 {
				armed := clk.AwaitArmed(t, "each ping and the proxy idle cutoff", armedTimers)
				for _, due := range armed[:armedTimers-1] {
					if want := start.Add(4 * time.Minute); !due.Equal(want) {
						t.Fatalf("first ping due at %v, want %v", due, want)
					}
				}
				// Ten quiet minutes, the staging check's length. One ping at minute four keeps the
				// proxy open only until minute nine, so the stream lives past it only if each end's
				// timer arms again and pings at minute eight.
				for _, ping := range []time.Time{start.Add(4 * time.Minute), start.Add(8 * time.Minute)} {
					clk.AwaitArmedCountAt(t, "each pinging end's timer", ping, armedTimers-1)
					clk.Advance(ping.Sub(clk.Now()))
					proxy.awaitTraffic(t, ping)
				}
				clk.Advance(2 * time.Minute)
				select {
				case <-proxy.expired:
					t.Fatal("proxy expired the stream with pings enabled")
				default:
				}
				if err := echo(c); err != nil {
					t.Fatalf("stream after ten quiet minutes: %v", err)
				}
				return
			}
			clk.Advance(5 * time.Minute)
			select {
			case <-proxy.expired:
			default:
				t.Fatal("control: the idle proxy did not cut the connection at five minutes")
			}
			clk.Advance(time.Minute)
			if err := echo(c); err == nil {
				t.Fatal("control: the same echo passed through the proxy with pings disabled")
			}
		})
	}
}

func echo(c net.Conn) error {
	if err := c.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	defer c.SetDeadline(time.Time{})
	const want = "worker stream"
	if _, err := io.WriteString(c, want); err != nil {
		return err
	}
	var got [len(want)]byte
	if _, err := io.ReadFull(c, got[:]); err != nil {
		return err
	}
	if string(got[:]) != want {
		return fmt.Errorf("echo got %q, want %q", got, want)
	}
	return nil
}

type idleProxy struct {
	listener net.Listener
	traffic  chan struct{}
	expired  chan struct{}
	last     atomic.Int64
}

func newIdleProxy(t *testing.T, clk *clocktest.Fake, backend string) *idleProxy {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &idleProxy{listener: ln, traffic: make(chan struct{}, 1), expired: make(chan struct{})}
	t.Cleanup(func() { ln.Close() })
	go func() {
		client, err := ln.Accept()
		if err != nil {
			return
		}
		defer client.Close()
		server, err := net.Dial("tcp", backend)
		if err != nil {
			return
		}
		defer server.Close()
		const idleLimit = 5 * time.Minute
		var timer func()
		timer = func() {
			remaining := idleLimit - clk.Now().Sub(time.Unix(0, p.last.Load()))
			if remaining <= 0 {
				client.Close()
				server.Close()
				close(p.expired)
			} else {
				clk.AfterFunc(remaining, timer)
			}
		}
		clk.AfterFunc(idleLimit, timer)
		forward := func(dst net.Conn, src net.Conn) {
			_, _ = io.Copy(recordTraffic{dst, func() {
				p.last.Store(clk.Now().UnixNano())
				select {
				case p.traffic <- struct{}{}:
				default:
				}
			}}, src)
			dst.Close()
		}
		done := make(chan struct{})
		go func() { defer close(done); forward(client, server) }()
		forward(server, client)
		<-done
	}()
	return p
}

type recordTraffic struct {
	io.Writer
	activity func()
}

func (r recordTraffic) Write(b []byte) (int, error) {
	if len(b) != 0 {
		r.activity()
	}
	return r.Writer.Write(b)
}

func (p *idleProxy) awaitTraffic(t *testing.T, at time.Time) {
	t.Helper()
	timeout := time.NewTimer(5 * time.Second)
	defer timeout.Stop()
	for p.last.Load() < at.UnixNano() {
		select {
		case <-p.traffic:
		case <-timeout.C:
			t.Fatalf("no encrypted keepalive traffic passed the idle proxy at %v", at)
		}
	}
}

func writeCA(t *testing.T, der []byte) *wssDialer {
	t.Helper()
	name := filepath.Join(t.TempDir(), "root.pem")
	if err := os.WriteFile(name, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	d, err := newWSSDialer(name)
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func otherCertificate(t *testing.T) []byte {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(1), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}
