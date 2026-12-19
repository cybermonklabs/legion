package launcher

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testsessionproxy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestSessionStartupUsesDatabasePrincipalForConnectorRounds(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Cloud SQL's fixed port needs a test-owned Linux loopback address")
	}
	original, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		t.Fatalf("http.DefaultTransport = %T, want the concrete transport Google clients clone", http.DefaultTransport)
	}
	var dials sync.Mutex
	t.Cleanup(func() {
		dials.Lock()
		defer dials.Unlock()
		http.DefaultTransport = original
	})
	t.Setenv("GCE_METADATA_HOST", "metadata.invalid")
	t.Setenv("GOOGLE_API_USE_MTLS_ENDPOINT", "never")
	t.Setenv("GOOGLE_API_USE_CLIENT_CERTIFICATE", "false")
	t.Setenv("ALL_PROXY", "")
	t.Setenv("all_proxy", "")
	t.Setenv("GOOGLE_CLOUD_UNIVERSE_DOMAIN", "googleapis.com")

	var podMints atomic.Int64
	tokens := testsessionproxy.PodCredentialsServedBy(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/token" {
			t.Errorf("pod token endpoint received %s %s", r.Method, r.URL)
			http.NotFound(w, r)
			return
		}
		podMints.Add(1)
		testsessionproxy.WriteJSON(t, w, map[string]any{"access_token": testsessionproxy.PodToken, "token_type": "Bearer", "expires_in": 3600})
	})
	t.Cleanup(func() { testsessionproxy.StopServing(tokens) })
	admin := testsessionproxy.NewAdminAPI(t)
	admin.PrivateIP = testport.LoopbackIP().String()
	listener, err := net.Listen("tcp", net.JoinHostPort(admin.PrivateIP, "3307"))
	if err != nil {
		t.Fatal(err)
	}
	const user = "legion-sessions@example-project.iam"
	const database = "example_sessions"
	instance := testsessionproxy.NewInstance(t, admin, listener, user, database)
	iam := &testsessionproxy.IAMCredentials{T: t}

	const iamHost = "iamcredentials.googleapis.com"
	const adminHost = "sqladmin.googleapis.com"
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), DNSNames: []string{iamHost, adminHost},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	google := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Host {
		case iamHost:
			iam.ServeHTTP(w, r)
		case adminHost:
			admin.ServeHTTP(w, r)
		default:
			t.Errorf("fake Google endpoint received unexpected host %q", r.Host)
			http.NotFound(w, r)
		}
	}))
	google.TLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	google.StartTLS()
	t.Cleanup(func() { testsessionproxy.StopServing(google) })

	// Google clients clone a concrete default transport. Routing only its dial
	// preserves the fixed HTTPS endpoint names and their TLS verification.
	transport := original.Clone()
	transport.Proxy = nil
	transport.DialTLSContext = nil
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}
	transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
		dials.Lock()
		defer dials.Unlock()
		switch address {
		case iamHost + ":443", adminHost + ":443":
			return (&net.Dialer{}).DialContext(ctx, "tcp", google.Listener.Addr().String())
		case tokens.Listener.Addr().String():
			return (&net.Dialer{}).DialContext(ctx, network, address)
		default:
			t.Errorf("connector attempted unexpected HTTP dial %s %s", network, address)
			return nil, fmt.Errorf("unexpected HTTP destination %s", address)
		}
	}
	http.DefaultTransport = transport
	t.Cleanup(transport.CloseIdleConnections)

	var log lockedBuffer
	m := &manager{cfg: Config{StopGrace: 20 * time.Second, SessionDatabase: ompsessions.Database{
		Instance: "example-project:us-central1:example-instance", User: user, Name: database,
		ImpersonateServiceAccount: "legion-sessions@example-project.iam.gserviceaccount.com",
	}}, stderr: &log, guard: &pidGuard{}}
	proxy, _, err := m.startSession(testwait.Context(t), shimwire.LauncherStart{Generation: 1}, nil, shortTempDir(t))
	if err != nil {
		t.Fatalf("startSession: %v; launcher log: %s", err, log.String())
	}
	t.Cleanup(func() {
		if err := proxy.Close(); err != nil {
			t.Error(err)
		}
	})
	testwait.Eventually(t, "32 connector round sign-ins and their PostgreSQL Terminates", func() bool {
		_, terminated := instance.Snapshot()
		return terminated == 32 && strings.Contains(log.String(), "completed=32 failed=0")
	})
	startups, terminated := instance.Snapshot()
	if len(startups) != 32 || terminated != 32 {
		t.Fatalf("connector round received %d startups and %d Terminates, want 32 of each", len(startups), terminated)
	}
	for i, startup := range startups {
		if startup.User != "legion-sessions@example-project.iam" || startup.Database != "example_sessions" {
			t.Errorf("round startup %d principal = %q/%q, want legion-sessions@example-project.iam/example_sessions", i+1, startup.User, startup.Database)
		}
		if startup.Application != "" || startup.Token != testsessionproxy.ImpersonatedLoginToken {
			t.Errorf("round startup %d = %+v, want a round handshake with the impersonated login certificate", i+1, startup)
		}
	}
	if podMints.Load() == 0 {
		t.Error("connector acquired no pod credential")
	}
	requests := iam.Requests()
	if len(requests) == 0 {
		t.Fatal("connector minted no impersonated credential")
	}
	for _, request := range requests {
		if request.Account != "legion-sessions@example-project.iam.gserviceaccount.com" || request.Authorization != "Bearer "+testsessionproxy.PodToken {
			t.Errorf("connector impersonation request = %+v, want the configured account signed by the local pod credential", request)
		}
	}
	if err := proxy.Close(); err != nil {
		t.Fatalf("close session proxy: %v", err)
	}
	if n := strings.Count(log.String(), "sign-in round "); n != 1 || !strings.Contains(log.String(), "result=complete") {
		t.Errorf("launcher log = %s, want one completed connector round", log.String())
	}
}
