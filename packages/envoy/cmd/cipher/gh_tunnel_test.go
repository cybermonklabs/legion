// packages/envoy/cmd/cipher/gh_tunnel_test.go
//
// A CONNECT proxy with two replicas behind one front door, and gh's own Go transport under the
// environment agent-secrets gh gives it: a GET whose idle tunnel the first replica closed goes
// through the other replica.
package main

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

// tunnelReplica is one replica of a CONNECT proxy: each tunnel it opens goes to upstream whatever
// host the CONNECT names, and down closes its listener and every tunnel it holds, as an airlock
// replica that ends closes its open tunnels.
type tunnelReplica struct {
	listener net.Listener
	upstream string

	mu      sync.Mutex
	conns   []net.Conn
	tunnels int
}

func newTunnelReplica(t *testing.T, upstream string) *tunnelReplica {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := &tunnelReplica{listener: listener, upstream: upstream}
	go r.serve()
	t.Cleanup(r.down)
	return r
}

func (r *tunnelReplica) serve() {
	for {
		conn, err := r.listener.Accept()
		if err != nil {
			return
		}
		go r.tunnel(conn)
	}
}

// tunnel reads one CONNECT from conn and splices conn to upstream. The client sends nothing past
// its CONNECT until it reads the answer, so the request's reader holds no byte of the tunnel; the
// tunnel still reads through it, which hands on whatever it holds first.
func (r *tunnelReplica) tunnel(conn net.Conn) {
	reader := bufio.NewReader(conn)
	request, err := http.ReadRequest(reader)
	if err != nil || request.Method != http.MethodConnect {
		conn.Close()
		return
	}
	upstream, err := net.Dial("tcp", r.upstream)
	if err != nil {
		conn.Close()
		return
	}
	r.mu.Lock()
	r.conns = append(r.conns, conn, upstream)
	r.tunnels++
	r.mu.Unlock()
	_, _ = io.WriteString(conn, "HTTP/1.1 200 Connection established\r\n\r\n")
	go func() { _, _ = io.Copy(upstream, reader); upstream.Close() }()
	_, _ = io.Copy(conn, upstream)
	conn.Close()
}

func (r *tunnelReplica) down() {
	r.listener.Close()
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, conn := range r.conns {
		conn.Close()
	}
}

func (r *tunnelReplica) opened() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.tunnels
}

// frontDoor hands each connection it accepts to the first replica whose listener still takes one,
// as the Service in front of the broker's replicas does.
func frontDoor(t *testing.T, replicas ...*tunnelReplica) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				for _, replica := range replicas {
					backend, err := net.Dial("tcp", replica.listener.Addr().String())
					if err != nil {
						continue
					}
					go func() { _, _ = io.Copy(backend, conn); backend.Close() }()
					_, _ = io.Copy(conn, backend)
					conn.Close()
					return
				}
				conn.Close()
			}()
		}
	}()
	return listener.Addr().String()
}

// githubAuthority is a certificate for api.github.com that is its own authority, with its key: the
// release's ca_certificate and the upstream's certificate both.
func githubAuthority(t *testing.T) (tls.Certificate, string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "api.github.com test authority"},
		DNSNames: []string{"api.github.com"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// tunnelHelperVar names the directory TestTunnelGhHelper coordinates through; set, the test binary
// run as gh is that helper.
const tunnelHelperVar = "AGENT_SECRETS_GH_TUNNEL_HELPER"

// TestTunnelGhHelper is gh in TestIdempotentGetSurvivesAClosedIdleTunnel: one Go http.Transport, as
// gh's own, choosing its proxy from the environment the step gave it, sends GET
// https://api.github.com/ twice, the second after the test says the first replica is down, and
// prints each answer's status.
func TestTunnelGhHelper(t *testing.T) {
	dir := os.Getenv(tunnelHelperVar)
	if dir == "" {
		t.Skip("run as gh by TestIdempotentGetSurvivesAClosedIdleTunnel")
	}
	client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyFromEnvironment}}
	get := func() {
		response, err := client.Get("https://api.github.com/")
		if err != nil {
			fmt.Println("GET failed:", err)
			os.Exit(1)
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		fmt.Println("GET", response.StatusCode)
	}
	get()
	if err := os.WriteFile(filepath.Join(dir, "first"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := testwait.InHelper("TestTunnelGhHelper", "the test to take the first replica down", func() bool {
		_, err := os.Stat(filepath.Join(dir, "down"))
		return err == nil
	}); err != nil {
		t.Fatal(err)
	}
	get()
}

// TestIdempotentGetSurvivesAClosedIdleTunnel: gh's transport, under the environment the step gives
// it, sends a GET through one airlock replica, keeping the tunnel idle for its next request; that
// replica then ends, closing its tunnel; the second GET goes through the other replica and
// succeeds, and the step exits 0.
func TestIdempotentGetSurvivesAClosedIdleTunnel(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	certificate, authority := githubAuthority(t)
	upstream := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") }))
	upstream.TLS = &tls.Config{Certificates: []tls.Certificate{certificate}}
	upstream.StartTLS()
	t.Cleanup(upstream.Close)
	first, second := newTunnelReplica(t, upstream.Listener.Addr().String()), newTunnelReplica(t, upstream.Listener.Addr().String())
	door := frontDoor(t, first, second)
	broker.set(func(s *ghStandIn) { s.proxyURL, s.caPEM = "http://"+door, authority })

	dir := t.TempDir()
	gh := &fakeGh{path: filepath.Join(t.TempDir(), "gh"), dir: dir}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexec " + shellword.Word(self) + " -test.run='^TestTunnelGhHelper$' -test.count=1\n"
	if err := testexec.WriteFile(gh.path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, append(ghStepEnv(gh, ""), tunnelHelperVar+"="+dir),
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "/")...)
	testwait.Until(t, "the first GET to be answered (whether the step ended)", func() (bool, bool) {
		_, err := os.Stat(filepath.Join(dir, "first"))
		return c.ended(), err == nil || c.ended()
	})
	if c.ended() {
		t.Fatalf("the step ended before the first GET was answered: stdout %q, stderr %q", c.stdout.String(), c.stderr.String())
	}
	first.down()
	if err := os.WriteFile(filepath.Join(dir, "down"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if exit := c.end(t); exit != 0 || strings.Count(c.stdout.String(), "GET 200\n") != 2 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want two answered GETs and exit 0", exit, c.stdout.String(), c.stderr.String())
	}
	if first.opened() != 1 || second.opened() != 1 {
		t.Errorf("the replicas opened %d and %d tunnels, want one each: the first GET's through the first, the second GET's through the other", first.opened(), second.opened())
	}
}
