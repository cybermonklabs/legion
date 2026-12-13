package sessionproxy

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
	"golang.org/x/oauth2"
	"google.golang.org/api/googleapi"

	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const roundUser = "legion-sessions@example-project.iam"
const roundDatabase = "example_sessions"

type roundStartup struct {
	token, application string
}

// roundInstance extends the Admin API fake with the real connector's TLS and
// PostgreSQL peer. The certificate-to-token association comes from the actual
// generateEphemeralCert request, not from a token supplied by the test's dialer.
type roundInstance struct {
	t          *testing.T
	admin      *adminAPIFake
	listener   net.Listener
	tls        *tls.Config
	mu         sync.Mutex
	conns      map[net.Conn]struct{}
	startups   []roundStartup
	terminated int
	script     []string
	hold       <-chan struct{}
	entered    chan struct{}
	workers    sync.WaitGroup
	failNext   atomic.Bool
	dialCount  atomic.Int64
	open       atomic.Int64
	maximum    atomic.Int64
}

func newRoundInstance(t *testing.T, admin *adminAPIFake) *roundInstance {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificate(rand.Reader, &x509.Certificate{
		SerialNumber: big.NewInt(3), Subject: pkix.Name{CommonName: "example-project:example-instance"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}, admin.ca, key.Public(), admin.caKey)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(admin.ca)
	listener, err := testnats.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	f := &roundInstance{t: t, admin: admin, listener: listener, conns: make(map[net.Conn]struct{}), entered: make(chan struct{}, 128),
		tls: &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: roots,
			Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}},
	}
	f.workers.Add(1)
	go func() {
		defer f.workers.Done()
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			f.mu.Lock()
			f.conns[conn] = struct{}{}
			f.mu.Unlock()
			f.workers.Add(1)
			go func() {
				defer f.workers.Done()
				defer conn.Close()
				defer func() { f.mu.Lock(); delete(f.conns, conn); f.mu.Unlock() }()
				f.serve(conn)
			}()
		}
	}()
	t.Cleanup(func() {
		_ = listener.Close()
		f.mu.Lock()
		for conn := range f.conns {
			_ = conn.Close()
		}
		f.mu.Unlock()
		f.workers.Wait()
	})
	return f
}

type countedRoundConn struct {
	net.Conn
	once sync.Once
	open *atomic.Int64
}

func (c *countedRoundConn) Close() error {
	c.once.Do(func() { c.open.Add(-1) })
	return c.Conn.Close()
}

func (f *roundInstance) dial(ctx context.Context, network, address string) (net.Conn, error) {
	if network != "tcp" || address != "127.0.0.1:3307" {
		f.t.Errorf("connector dial = %s %s, want the fake private IP on port 3307", network, address)
	}
	f.dialCount.Add(1)
	if f.failNext.Swap(false) {
		return nil, errors.New("refused dial with secret remote text")
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "tcp", f.listener.Addr().String())
	if err != nil {
		return nil, err
	}
	n := f.open.Add(1)
	for old := f.maximum.Load(); n > old && !f.maximum.CompareAndSwap(old, n); old = f.maximum.Load() {
	}
	return &countedRoundConn{Conn: conn, open: &f.open}, nil
}

func (f *roundInstance) serve(raw net.Conn) {
	conn := tls.Server(raw, f.tls)
	if err := conn.Handshake(); err != nil {
		return
	}
	backend := pgproto3.NewBackend(conn, conn)
	message, err := backend.ReceiveStartupMessage()
	if err != nil {
		return
	} // The preserved proof dial closes after TLS, without startup.
	startup, ok := message.(*pgproto3.StartupMessage)
	if !ok {
		f.t.Errorf("startup = %T", message)
		return
	}
	if startup.Parameters["user"] != roundUser || startup.Parameters["database"] != roundDatabase {
		f.t.Errorf("startup principal = %q/%q", startup.Parameters["user"], startup.Parameters["database"])
	}
	token := f.admin.certificateToken(conn.ConnectionState().PeerCertificates[0])
	if token == "" {
		f.t.Error("startup certificate was not issued by the fake Admin API")
	}
	application := startup.Parameters["application_name"]
	f.mu.Lock()
	f.startups = append(f.startups, roundStartup{token: token, application: application})
	mode := "ok"
	if application == "" && len(f.script) > 0 {
		mode, f.script = f.script[0], f.script[1:]
	}
	f.mu.Unlock()
	if application == "" {
		select {
		case f.entered <- struct{}{}:
		default:
		}
	}
	switch mode {
	case "tls-only":
		return
	case "silent":
		_, _ = io.Copy(io.Discard, conn)
		return
	case "hold":
		select {
		case <-f.hold:
		case <-time.After(time.Minute):
			f.t.Error("test never released held startup")
			return
		}
	case "error":
		backend.Send(&pgproto3.ErrorResponse{Severity: "FATAL", Code: "28000", Message: "secret-login-token"})
		_ = backend.Flush()
		return
	case "missing-auth":
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		_ = backend.Flush()
		return
	case "reversed":
		backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
		backend.Send(&pgproto3.AuthenticationOk{})
		_ = backend.Flush()
		return
	case "missing-ready":
		backend.Send(&pgproto3.AuthenticationOk{})
		_ = backend.Flush()
		_, _ = io.Copy(io.Discard, conn)
		return
	}
	backend.Send(&pgproto3.AuthenticationOk{})
	backend.Send(&pgproto3.ParameterStatus{Name: "server_version", Value: "16.0"})
	backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
	if backend.Flush() != nil {
		return
	}
	for {
		message, err := backend.Receive()
		if err != nil {
			return
		}
		switch message.(type) {
		case *pgproto3.Terminate:
			f.mu.Lock()
			f.terminated++
			f.mu.Unlock()
			return
		case *pgproto3.Query:
			backend.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			backend.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if backend.Flush() != nil {
				return
			}
		default:
			f.t.Errorf("client sent unexpected %T", message)
			return
		}
	}
}

func (f *roundInstance) snapshot() ([]roundStartup, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.startups), f.terminated
}

type roundRig struct {
	proxy    *Proxy
	instance *roundInstance
	admin    *adminAPIFake
	log      testlog.Buffer
	token    atomic.Int64
}

func newRoundRig(t *testing.T, configure func(*Config, *roundRig)) *roundRig {
	t.Helper()
	r := &roundRig{admin: newAdminAPIFake(t)}
	r.admin.privateIP = true
	r.instance = newRoundInstance(t, r.admin)
	iam := &iamCredentialsFake{t: t, loginToken: func() string { return fmt.Sprintf("secret-login-token-%d", r.token.Load()) }}
	cfg := Config{Socket: socketPath(t), Instance: testInstance, User: roundUser, Database: roundDatabase,
		ImpersonateServiceAccount: roundUser + ".gserviceaccount.com", ProofTimeout: testProofTimeout, Drain: time.Second, Log: &r.log,
		google:      googleEndpoints{iam: handlerTransport{iam}, adminURL: r.admin.url, dial: r.instance.dial},
		roundTiming: &roundTiming{round: 20 * time.Second, attempt: time.Second, retry: time.Millisecond},
	}
	if configure != nil {
		configure(&cfg, r)
	}
	proxy, err := Start(testwait.Context(t), cfg)
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	r.proxy = proxy
	t.Cleanup(func() {
		if err := proxy.Close(); err != nil {
			t.Error(err)
		}
	})
	return r
}

func (r *roundRig) waitRounds(t *testing.T, count int) []string {
	t.Helper()
	return testwait.Until(t, "each expected round to log its result", func() ([]string, bool) {
		lines := signInRoundLines(r.log.String())
		return lines, len(lines) >= count
	})
}

func assertCompleteRound(t *testing.T, line string, failed int) {
	t.Helper()
	for _, want := range []string{"instance=" + testInstance, "completed=32", fmt.Sprintf("failed=%d ", failed), "result=complete", "token_expiry=", "duration=", "first_error="} {
		if !strings.Contains(line, want) {
			t.Errorf("round line lacks %q: %s", want, line)
		}
	}
	fields := make(map[string]string)
	for _, field := range strings.Fields(line) {
		if k, v, ok := strings.Cut(field, "="); ok {
			fields[k] = v
		}
	}
	started, err := time.Parse(time.RFC3339Nano, fields["started"])
	if err != nil {
		t.Fatal(err)
	}
	expires, err := time.Parse(time.RFC3339Nano, fields["token_expiry"])
	if err != nil {
		t.Fatal(err)
	}
	if expires.Sub(started) < 50*time.Minute {
		t.Errorf("round token life = %s", expires.Sub(started))
	}
	if strings.Contains(line, "secret-login-token") || strings.Contains(line, impersonatedAPIToken) || strings.Contains(line, federatedToken) {
		t.Errorf("round line contains a token: %s", line)
	}
}

func TestSignInRoundCompletes32SequentialConnectorStartups(t *testing.T) {
	r := newRoundRig(t, nil)
	lines := r.waitRounds(t, 1)
	assertCompleteRound(t, lines[0], 0)
	testwait.Eventually(t, "all successful startups to receive Terminate", func() bool { _, n := r.instance.snapshot(); return n == 32 })
	startups, _ := r.instance.snapshot()
	if len(startups) != 32 {
		t.Fatalf("startups = %d, want 32 (the proof dial must not count)", len(startups))
	}
	for _, startup := range startups {
		if startup.token != "secret-login-token-0" {
			t.Errorf("startup certificate token = %q", startup.token)
		}
	}
	if n := r.instance.maximum.Load(); n != 1 {
		t.Errorf("maximum held connector connections = %d, want 1", n)
	}
}

func TestSignInRoundRetriesFailedDialCertificateAndStartupResponses(t *testing.T) {
	for _, mode := range []string{"dial", "certificate", "tls-only", "error", "missing-auth", "reversed", "missing-ready", "silent"} {
		t.Run(mode, func(t *testing.T) {
			var issue atomic.Int64
			r := newRoundRig(t, func(cfg *Config, r *roundRig) {
				cfg.roundTiming.attempt = 2 * time.Second
				switch mode {
				case "dial":
					original := cfg.google.dial
					var calls atomic.Int64
					cfg.google.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						if calls.Add(1) == 2 {
							return nil, errors.New("secret-login-token-0")
						}
						return original(ctx, network, addr)
					}
				case "certificate":
					r.admin.beforeIssue = func(_ context.Context, token string) error {
						if issue.Add(1) == 2 {
							return fmt.Errorf("certificate refused: %s", token)
						}
						return nil
					}
				default:
					r.instance.script = []string{mode}
				}
			})
			line := r.waitRounds(t, 1)[0]
			assertCompleteRound(t, line, 1)
			if !strings.Contains(line, "first_error=\"") || strings.Contains(line, "first_error=\"\"") {
				t.Errorf("missing first failure: %s", line)
			}
			startups, _ := r.instance.snapshot()
			want := 33
			if mode == "dial" || mode == "certificate" {
				want = 32
			}
			if len(startups) != want {
				t.Errorf("startups = %d, want %d: failed attempts must not count", len(startups), want)
			}
			for _, startup := range startups {
				if startup.token != "secret-login-token-0" {
					t.Errorf("wrong certificate token %q", startup.token)
				}
			}
			if n := r.instance.maximum.Load(); n > 1 {
				t.Errorf("round held %d connections", n)
			}
		})
	}
}

func roundClient(t *testing.T, p *Proxy) (net.Conn, *pgproto3.Frontend) {
	t.Helper()
	conn, err := (&net.Dialer{}).DialContext(testwait.Context(t), "unix", p.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	if deadline, ok := testwait.Context(t).Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	frontend := pgproto3.NewFrontend(conn, conn)
	frontend.Send(&pgproto3.StartupMessage{ProtocolVersion: pgproto3.ProtocolVersion30, Parameters: map[string]string{
		"user": roundUser, "database": roundDatabase, "application_name": "client",
	}})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	for {
		message, err := frontend.Receive()
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := message.(*pgproto3.ReadyForQuery); ok {
			break
		}
	}
	return conn, frontend
}

func TestNewTokenRoundUsesItsOwnCertificateDespiteDelayedIssue(t *testing.T) {
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	defer releaseAll()
	entered := make(chan struct{}, 10)
	r := newRoundRig(t, func(_ *Config, r *roundRig) {
		r.admin.beforeIssue = func(ctx context.Context, token string) error {
			if token == "secret-login-token-1" {
				entered <- struct{}{}
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		}
	})
	assertCompleteRound(t, r.waitRounds(t, 1)[0], 0)
	client, frontend := roundClient(t, r.proxy) // Registers the main connector's own probe principal.
	// The source's own cached token was configured for early refresh before its
	// first mint. Move that token into its early-expiry window, without sleeping.
	cached, err := r.proxy.rounds.settings.login.Token()
	if err != nil {
		t.Fatal(err)
	}
	cached.Expiry = time.Now().Add(4 * time.Minute)
	r.token.Store(1)
	r.instance.failNext.Store(true)
	if conn, err := r.proxy.dialer.Dial(testwait.Context(t), testInstance); err == nil {
		_ = conn.Close()
		t.Fatal("forced failed dial succeeded")
	}
	testwait.Receive(t, "new token certificate request", entered)
	// Both the main refresh and the dedicated round are held at certificate issue.
	// A round using the main connector's old cached certificate would finish here.
	if lines := strings.Count(r.log.String(), "sign-in round "); lines != 1 {
		t.Fatalf("completed %d rounds while the new certificate was held", lines)
	}
	startups, _ := r.instance.snapshot()
	for _, startup := range startups {
		if startup.token != "secret-login-token-0" {
			t.Errorf("new startup before certificate issue: %+v", startup)
		}
	}
	frontend.Send(&pgproto3.Query{String: "SELECT 1"})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	if message, err := frontend.Receive(); err != nil {
		t.Fatal(err)
	} else if _, ok := message.(*pgproto3.CommandComplete); !ok {
		t.Fatalf("client reply = %T", message)
	}
	if _, err := frontend.Receive(); err != nil {
		t.Fatal(err)
	}
	releaseAll()
	lines := r.waitRounds(t, 2)
	assertCompleteRound(t, lines[1], 0)
	frontend.Send(&pgproto3.Terminate{})
	_ = frontend.Flush()
	_ = client.Close()
	testwait.Eventually(t, "32 new-token startups and the connector's preserved probe", func() bool {
		startups, _ := r.instance.snapshot()
		n := 0
		for _, startup := range startups {
			if startup.token == "secret-login-token-1" {
				n++
			}
		}
		return n == 33
	})
	startups, _ = r.instance.snapshot()
	for _, startup := range startups {
		if startup.token != "secret-login-token-0" && startup.token != "secret-login-token-1" {
			t.Errorf("wrong token %+v", startup)
		}
	}
	if n := len(r.waitRounds(t, 2)); n != 2 {
		t.Errorf("rounds = %d, want one per distinct token", n)
	}
}

func TestClientIsServedWhileSignInRoundWaitsAndCloseCancelsIt(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	r := newRoundRig(t, func(_ *Config, r *roundRig) { r.instance.script = []string{"hold"}; r.instance.hold = release })
	testwait.Receive(t, "round startup to be held", r.instance.entered)
	client, frontend := roundClient(t, r.proxy)
	frontend.Send(&pgproto3.Query{String: "SELECT 1"})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	if message, err := frontend.Receive(); err != nil {
		t.Fatal(err)
	} else if _, ok := message.(*pgproto3.CommandComplete); !ok {
		t.Fatalf("client reply = %T", message)
	}
	_ = client.Close()
	closed := make(chan error, 1)
	go func() { closed <- r.proxy.Close() }()
	if err := testwait.ReceiveWithin(t, time.Second, "Close to cancel the held startup", "the configured one-second Drain must bound the round", closed); err != nil {
		t.Fatal(err)
	}
	line := r.waitRounds(t, 1)[0]
	if !strings.Contains(line, "completed=0 failed=1") || !strings.Contains(line, "result=incomplete") {
		t.Errorf("canceled round = %s", line)
	}
	if n := r.instance.maximum.Load(); n > 2 {
		t.Errorf("round plus client held %d connections", n)
	}
}

func TestCloseCancelsPendingRoundDialAndCertificateIssue(t *testing.T) {
	for _, stage := range []string{"dial", "certificate"} {
		t.Run(stage, func(t *testing.T) {
			entered := make(chan struct{}, 1)
			var calls atomic.Int64
			r := newRoundRig(t, func(cfg *Config, r *roundRig) {
				if stage == "dial" {
					original := cfg.google.dial
					cfg.google.dial = func(ctx context.Context, network, addr string) (net.Conn, error) {
						if calls.Add(1) == 2 {
							entered <- struct{}{}
							<-ctx.Done()
							return nil, ctx.Err()
						}
						return original(ctx, network, addr)
					}
				} else {
					r.admin.beforeIssue = func(ctx context.Context, _ string) error {
						if calls.Add(1) == 2 {
							entered <- struct{}{}
							<-ctx.Done()
							return ctx.Err()
						}
						return nil
					}
				}
			})
			testwait.Receive(t, "round pending "+stage, entered)
			closed := make(chan error, 1)
			go func() { closed <- r.proxy.Close() }()
			if err := testwait.ReceiveWithin(t, time.Second, "Close to cancel pending "+stage, "the configured Drain bounds the round", closed); err != nil {
				t.Fatal(err)
			}
			if line := r.waitRounds(t, 1)[0]; !strings.Contains(line, "result=incomplete") {
				t.Error(line)
			}
		})
	}
}

func TestIncompleteRoundDoesNotStopProxyAndLogsNoRemoteSecret(t *testing.T) {
	r := newRoundRig(t, func(cfg *Config, r *roundRig) {
		cfg.roundTiming.round = 100 * time.Millisecond
		cfg.roundTiming.attempt = 20 * time.Millisecond
		r.instance.script = make([]string, 1000)
		for i := range r.instance.script {
			r.instance.script[i] = "error"
		}
	})
	line := r.waitRounds(t, 1)[0]
	if !strings.Contains(line, "completed=0") || !strings.Contains(line, "result=incomplete") || strings.Contains(line, "secret-login-token") {
		t.Error(line)
	}
	conn, frontend := roundClient(t, r.proxy)
	frontend.Send(&pgproto3.Terminate{})
	_ = frontend.Flush()
	_ = conn.Close()
}

func TestLoginEarlyRefreshReplacesCachedNearExpiryToken(t *testing.T) {
	for _, writer := range []bool{false, true} {
		t.Run(fmt.Sprintf("writer=%t", writer), func(t *testing.T) {
			iam := &iamCredentialsFake{t: t}
			signer := Signer{Account: roundUser + ".gserviceaccount.com"}
			endpoints := googleEndpoints{iam: handlerTransport{iam}}
			if writer {
				neverAskThePodsCredentials(t)
				sts := newSTSFake(t, 3600)
				signer.WriterAudience = testWriterAudience
				signer.WriterTokenFile = filepath.Join(t.TempDir(), "writer")
				writeWriterToken(t, signer.WriterTokenFile, "writer-token")
				endpoints.stsURL = sts.url
			}
			settings, err := connectorOptions(testwait.Context(t), signer, endpoints, nil)
			if err != nil {
				t.Fatal(err)
			}
			old, err := settings.login.Token()
			if err != nil {
				t.Fatal(err)
			}
			old.Expiry = time.Now().Add(4 * time.Minute)
			fresh, err := settings.login.Token()
			if err != nil {
				t.Fatal(err)
			}
			if fresh == old || time.Until(fresh.Expiry) < 50*time.Minute {
				t.Fatalf("near-expiry cached token was not replaced: expiry=%s", fresh.Expiry)
			}
			mints := 0
			for _, request := range iam.requests() {
				if slices.Equal(request.scopes, loginScopes) {
					mints++
				}
			}
			if mints != 2 {
				t.Errorf("login mints = %d, want 2", mints)
			}
		})
	}
}

func TestPodIdentityAlsoRunsConnectorBackedSignInRound(t *testing.T) {
	usePodCredentials(t)
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) { cfg.ImpersonateServiceAccount = "" })
	assertCompleteRound(t, r.waitRounds(t, 1)[0], 0)
	startups, _ := r.instance.snapshot()
	if len(startups) != 32 {
		t.Fatalf("pod identity startups = %d", len(startups))
	}
	for _, startup := range startups {
		if startup.token != podToken {
			t.Errorf("pod certificate token = %q", startup.token)
		}
	}
}

func TestRoundCredentialErrorsNeverFormatNestedAPIBodies(t *testing.T) {
	for _, cause := range []error{
		fmt.Errorf("outer secret-login-token: %w", &googleapi.Error{Code: 400, Body: "secret-login-token", Message: "secret-login-token"}),
		fmt.Errorf("outer secret-login-token: %w", context.DeadlineExceeded),
		errors.New("secret-login-token"),
	} {
		err := credentialError{operation: "round dial", cause: cause}
		if strings.Contains(err.Error(), "secret-login-token") {
			t.Fatal(err)
		}
		if !errors.Is(err, cause) {
			t.Fatal("safe error lost its cause")
		}
	}
}

// The margin is also enforced at the round's actual start, not just token arrival.
func TestQueuedRoundRejectsStaleTokenAndEndsBeforeReplacedTokenExpiry(t *testing.T) {
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) {
		cfg.roundTiming.round = 4 * time.Second
		cfg.roundTiming.attempt = 3 * time.Second
	})
	r.waitRounds(t, 1)
	before := r.instance.dialCount.Load()
	r.proxy.rounds.round(testwait.Context(t), testInstance, roundToken{token: oauth2.Token{AccessToken: impersonatedLoginToken, Expiry: time.Now().Add(49 * time.Minute)}})
	if r.instance.dialCount.Load() != before {
		t.Fatal("stale queued token made a round dial")
	}
	r.proxy.rounds.round(testwait.Context(t), testInstance, roundToken{token: oauth2.Token{AccessToken: impersonatedLoginToken, Expiry: time.Now().Add(time.Hour)}, replaces: time.Now().Add(500 * time.Millisecond)})
	if r.instance.dialCount.Load() != before {
		t.Fatal("round whose predecessor was expiring made a dial")
	}
	lines := r.waitRounds(t, 3)
	for _, line := range lines[1:] {
		if !strings.Contains(line, "result=incomplete") {
			t.Error(line)
		}
	}

	r.instance.mu.Lock()
	r.instance.script = []string{"silent", "silent"}
	r.instance.mu.Unlock()
	replaces := time.Now().Add(2500 * time.Millisecond)
	r.proxy.rounds.mu.Lock()
	r.proxy.rounds.last.Expiry = replaces
	r.proxy.rounds.mu.Unlock()
	cached, err := r.proxy.rounds.settings.login.Token()
	if err != nil {
		t.Fatal(err)
	}
	cached.Expiry = time.Now().Add(time.Minute)
	r.token.Store(1)
	source := &roundLoginSource{source: r.proxy.rounds.settings.login, rounds: r.proxy.rounds}
	if _, err := source.Token(); err != nil {
		t.Fatal(err)
	}
	line := r.waitRounds(t, 4)[3]
	if r.instance.dialCount.Load() == before {
		t.Fatal("replacement round made no dial")
	}
	fields := make(map[string]string)
	for _, field := range strings.Fields(line) {
		if key, value, ok := strings.Cut(field, "="); ok {
			fields[key] = value
		}
	}
	started, err := time.Parse(time.RFC3339Nano, fields["started"])
	if err != nil {
		t.Fatal(err)
	}
	elapsed, err := time.ParseDuration(fields["duration"])
	if err != nil {
		t.Fatal(err)
	}
	if !started.Add(elapsed).Before(replaces) {
		t.Fatalf("replacement round ended after the token it replaced expired: %s", line)
	}
	if fields["completed"] != "0" || fields["result"] != "incomplete" {
		t.Fatalf("silent replacement round was not cut off: %s", line)
	}
}

func TestWriterTokenSignsBothMainAndRoundConnectors(t *testing.T) {
	neverAskThePodsCredentials(t)
	sts := newSTSFake(t, 3600)
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) {
		cfg.WriterAudience = testWriterAudience
		cfg.WriterTokenFile = filepath.Join(t.TempDir(), "writer")
		writeWriterToken(t, cfg.WriterTokenFile, "projected-writer-token")
		cfg.google.stsURL = sts.url
	})
	assertCompleteRound(t, r.waitRounds(t, 1)[0], 0)
	checkAdminCalls(t, r.admin, impersonatedAPIToken, "secret-login-token-0", "")
	if len(sts.exchanged()) != 1 {
		t.Errorf("writer exchanges = %d, want one shared by main and round connectors", len(sts.exchanged()))
	}
}

func TestShortLivedRoundTokenDoesNotRefuseAClient(t *testing.T) {
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) {
		cfg.google.iam = handlerTransport{&iamCredentialsFake{t: t, lifetime: 49 * time.Minute}}
	})
	line := r.waitRounds(t, 1)[0]
	if !strings.Contains(line, "result=incomplete") || !strings.Contains(line, "completed=0") {
		t.Errorf("short-lived token round = %s", line)
	}
	conn, frontend := roundClient(t, r.proxy)
	frontend.Send(&pgproto3.Query{String: "SELECT 1"})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	if message, err := frontend.Receive(); err != nil {
		t.Fatal(err)
	} else if _, ok := message.(*pgproto3.CommandComplete); !ok {
		t.Fatalf("client reply = %T", message)
	}
	frontend.Send(&pgproto3.Terminate{})
	_ = frontend.Flush()
	_ = conn.Close()
}

func TestRepeatedLoginTokenDoesNotQueueAnotherRound(t *testing.T) {
	r := newRoundRig(t, nil)
	r.waitRounds(t, 1)
	source := &roundLoginSource{source: r.proxy.rounds.settings.login, rounds: r.proxy.rounds}
	if _, err := source.Token(); err != nil {
		t.Fatal(err)
	}
	r.proxy.rounds.mu.Lock()
	pending := len(r.proxy.rounds.pending)
	r.proxy.rounds.mu.Unlock()
	if pending != 0 {
		t.Errorf("the same token queued %d more rounds", pending)
	}
}
