//go:build s7a_probe

package api

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestS7ADisposableAgentwireProbe(t *testing.T) {
	const (
		owner   = "infra-1588-boundary-probe-test"
		ip      = "127.0.0.1"
		address = ip + ":8767"
		name    = owner + ".example.test"
		account = "dispatch-command-worker"
		aud     = "dispatch-command-worker-api"
		chatKey = "synthetic-s7a-chat-key"
	)
	probe := testcheckout.Runfile("packages/envoy/cmd/dispatch/testdata/agentwire-probe/s7a/agentwire-probe")
	if _, err := os.Stat(probe); err != nil {
		t.Fatal("missing disposable probe executable:", err)
	}

	dir := t.TempDir()
	tokenFile := filepath.Join(dir, "projected-token")
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "probe-fixture")
	writeValidToken := func(t *testing.T) {
		t.Helper()
		token := issuer.Mint(t, key, issuer.Claims("system:serviceaccount:"+owner+":"+account, aud))
		if err := os.WriteFile(tokenFile, []byte(token), 0600); err != nil {
			t.Fatal("write synthetic projected token", err)
		}
	}
	writeValidToken(t)
	cert, caFile := agentwireProbeCertificate(t, dir, name)
	// The executable's disposable Service port is fixed; the fixture listens only on loopback.
	raw, err := net.Listen("tcp4", address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	listener := &agentwireProbeListener{Listener: raw, tokenFile: tokenFile, t: t}
	var chatCalls atomic.Int32
	fixture := &server{lifetime: t.Context()}
	endpoint, err := fixture.listenWorkerTLS(listener, cert, WorkerTLSConfig{
		Issuer: issuer.URL(), Audience: aud, Namespace: owner, Account: account,
		ChatToken: func(context.Context) (string, error) {
			chatCalls.Add(1)
			return chatKey, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		endpoint.Stop()
		_ = raw.Close()
		<-endpoint.closed
	})

	for _, tc := range []struct {
		label, address, name string
		wantError            string
		connections, chats   int32
		rotate               bool
	}{
		{label: "outside owner", address: address, name: "other.example.test", wantError: "invalid disposable worker TLS name", connections: 0},
		{label: "outside service", address: "127.0.0.2:8767", name: name, wantError: "invalid disposable worker address", connections: 0},
		{label: "wrong port", address: ip + ":8768", name: name, wantError: "invalid disposable worker address", connections: 0},
		{label: "DNS endpoint", address: "localhost:8767", name: name, wantError: "invalid disposable worker address", connections: 0},
		{label: "wrong certificate name", address: address, name: owner + ".wrong.test", wantError: "private worker hello failed", connections: 1},
		{label: "rotated after hello read", address: address, name: name, wantError: "private worker chat authorization failed", connections: 2, rotate: true},
		{label: "authenticated pre-claim chat", address: address, name: name, connections: 2, chats: 1},
	} {
		t.Run(tc.label, func(t *testing.T) {
			writeValidToken(t)
			acceptedBefore, chatsBefore := listener.accepted.Load(), chatCalls.Load()
			if tc.rotate {
				listener.rotateAt.Store(acceptedBefore + 1)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 16*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, probe, tc.address, tc.name, tokenFile)
			cmd.Env = []string{"S7A_RUN=" + owner, "S7A_PRIVATE_IP=" + ip, "DISPATCH_AGENT_TLS_CA_FILE=" + caFile}
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			if tc.wantError == "" {
				if err != nil || string(stdout) != chatKey+"\n" || stderr.Len() != 0 {
					t.Fatal("expected exactly the synthetic chat key on stdout after hello")
				}
			} else if err == nil || len(stdout) != 0 || stderr.String() != "agentwire-probe: "+tc.wantError+"\n" {
				t.Fatalf("expected only the safe %q diagnostic and a nonzero exit", tc.wantError)
			}
			if got := listener.accepted.Load() - acceptedBefore; got != tc.connections {
				t.Errorf("accepted %d connections, want %d", got, tc.connections)
			}
			if got := chatCalls.Load() - chatsBefore; got != tc.chats {
				t.Errorf("issued %d chat keys, want %d", got, tc.chats)
			}
		})
	}
}

// Accept runs after the client reads its token for this connection and before the TLS handshake.
// Replacing the file here lets the existing listener authenticate hello, then refuse chat if the
// probe rereads the file instead of keeping the first projected token.
type agentwireProbeListener struct {
	net.Listener
	tokenFile string
	accepted  atomic.Int32
	rotateAt  atomic.Int32
	t         *testing.T
}

func (l *agentwireProbeListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err == nil && l.accepted.Add(1) == l.rotateAt.Load() {
		if writeErr := os.WriteFile(l.tokenFile+".next", []byte("synthetic-refused-token"), 0600); writeErr != nil {
			l.t.Error("write rotated fixture token:", writeErr)
		} else if renameErr := os.Rename(l.tokenFile+".next", l.tokenFile); renameErr != nil {
			l.t.Error("replace fixture token:", renameErr)
		}
	}
	return conn, err
}

func agentwireProbeCertificate(t *testing.T, dir, name string) (tls.Certificate, string) {
	t.Helper()
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{name}, NotBefore: now.Add(-time.Minute), NotAfter: now.Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, pub, key)
	if err != nil {
		t.Fatal(err)
	}
	caFile := filepath.Join(dir, "public-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0600); err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, caFile
}
