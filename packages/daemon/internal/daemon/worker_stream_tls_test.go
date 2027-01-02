package daemon

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A daemon started from its configuration with tls_cert_file and tls_key_file serves HTTPS
// /healthz and the WSS worker stream on its one API port: serve hands the worker stream to the API
// server and serves TLS with the configured pair. A client that trusts only the CA of that pair
// gets both. A daemon that served plain HTTP, loaded another pair, or left the worker stream out of
// its API server fails one of the two.
func TestTheDaemonServesTheWorkerStreamOnItsTLSAPIPort(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	certFile, keyFile := writeDaemonCertificate(t)
	cfg.TLSCertFile, cfg.TLSKeyFile = certFile, keyFile
	port := strconv.Itoa(cfg.Port)
	cfg.DaemonURL = "https://127.0.0.1:" + port
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, cfg, quietLogger(), bootEnviron(cfg, fakeRuntime(fake.NewRuntime(), &built{})))
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 30*time.Second)):
			t.Error("the daemon did not stop after the test ended it")
		}
	})
	caPEM, err := os.ReadFile(certFile)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(caPEM) {
		t.Fatal("the test's certificate is no PEM certificate")
	}
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots, MinVersion: tls.VersionTLS12}}}
	var last error
	if !testwait.Holds(testwait.Remaining(t), testwait.Poll, func() bool {
		select {
		case exited := <-done:
			done <- exited
			t.Fatalf("the daemon exited before it answered https /healthz: %v", exited)
		default:
		}
		response, err := client.Get("https://127.0.0.1:" + port + "/healthz")
		if err != nil {
			last = err
			return false
		}
		response.Body.Close()
		return response.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the daemon never answered https /healthz: %v", last)
	}
	dial, err := transport.NewDial("wss", certFile)
	if err != nil {
		t.Fatal(err)
	}
	dialing, stop := context.WithTimeout(ctx, testwait.Remaining(t))
	defer stop()
	conn, err := dial(dialing, "wss://127.0.0.1:"+port+"/stream")
	if err != nil {
		t.Fatalf("dial the worker stream at wss://127.0.0.1:%s/stream, the TLS API's port: %v", port, err)
	}
	_ = conn.Close()
}

// writeDaemonCertificate writes a self-signed certificate for 127.0.0.1 and its key, so the
// certificate is also the only CA a client of the test needs.
func writeDaemonCertificate(t *testing.T) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "127.0.0.1"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "server.pem"), filepath.Join(dir, "server.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	return certFile, keyFile
}
