package sessionproxy

import (
	"context"
	"errors"
	"fmt"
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
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testsessionproxy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const roundUser = "legion-sessions@example-project.iam"
const roundDatabase = "example_sessions"

type roundRig struct {
	proxy    *Proxy
	instance *testsessionproxy.Instance
	admin    *testsessionproxy.AdminAPI
	log      testlog.Buffer
	token    atomic.Int64
}

func newRoundRig(t *testing.T, configure func(*Config, *roundRig)) *roundRig {
	t.Helper()
	r := &roundRig{admin: testsessionproxy.NewAdminAPI(t)}
	r.admin.PrivateIP = "127.0.0.1"
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	r.instance = testsessionproxy.NewInstance(t, r.admin, listener, roundUser, roundDatabase)
	iam := &testsessionproxy.IAMCredentials{T: t, LoginToken: func() string { return fmt.Sprintf("secret-login-token-%d", r.token.Load()) }}
	cfg := Config{Socket: socketPath(t), Instance: testInstance, User: roundUser, Database: roundDatabase,
		ImpersonateServiceAccount: roundUser + ".gserviceaccount.com", ProofTimeout: testProofTimeout, Drain: time.Second, Log: &r.log,
		google:      googleEndpoints{iam: handlerTransport{iam}, adminURL: r.admin.URL, dial: r.instance.Dial},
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
	if strings.Contains(line, "secret-login-token") || strings.Contains(line, testsessionproxy.ImpersonatedAPIToken) || strings.Contains(line, federatedToken) {
		t.Errorf("round line contains a token: %s", line)
	}
}

func TestSignInRoundCompletes32SequentialConnectorStartups(t *testing.T) {
	r := newRoundRig(t, nil)
	lines := r.waitRounds(t, 1)
	assertCompleteRound(t, lines[0], 0)
	testwait.Eventually(t, "all successful startups to receive Terminate", func() bool { _, n := r.instance.Snapshot(); return n == 32 })
	startups, _ := r.instance.Snapshot()
	if len(startups) != 32 {
		t.Fatalf("startups = %d, want 32 (the proof dial must not count)", len(startups))
	}
	for _, startup := range startups {
		if startup.Token != "secret-login-token-0" {
			t.Errorf("startup certificate token = %q", startup.Token)
		}
	}
	if n := answeredQueries(startups); n != 32 {
		t.Errorf("answered SELECT 1 = %d, want 32: a sign-in counts only once its query is answered", n)
	}
	if n := r.instance.Maximum.Load(); n != 1 {
		t.Errorf("maximum held connector connections = %d, want 1", n)
	}
}

func TestSignInRoundRetriesFailedDialCertificateStartupAndQueryResponses(t *testing.T) {
	for _, mode := range []string{"dial", "certificate", "tls-only", "error", "missing-auth", "reversed", "missing-ready", "silent",
		"query-failing", "query-silent", "query-no-row", "query-busy"} {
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
					r.admin.BeforeIssue = func(_ context.Context, token string) error {
						if issue.Add(1) == 2 {
							return fmt.Errorf("certificate refused: %s", token)
						}
						return nil
					}
				default:
					r.instance.SetScript(mode)
				}
			})
			line := r.waitRounds(t, 1)[0]
			assertCompleteRound(t, line, 1)
			if !strings.Contains(line, "first_error=\"") || strings.Contains(line, "first_error=\"\"") {
				t.Errorf("missing first failure: %s", line)
			}
			startups, _ := r.instance.Snapshot()
			want := 33
			if mode == "dial" || mode == "certificate" {
				want = 32
			}
			if len(startups) != want {
				t.Errorf("startups = %d, want %d: failed attempts must not count", len(startups), want)
			}
			for _, startup := range startups {
				if startup.Token != "secret-login-token-0" {
					t.Errorf("wrong certificate token %q", startup.Token)
				}
			}
			if n := answeredQueries(startups); n != 32 {
				t.Errorf("answered SELECT 1 = %d, want 32: only a sign-in whose query was answered counts", n)
			}
			if n := r.instance.Maximum.Load(); n > 1 {
				t.Errorf("round held %d connections", n)
			}
		})
	}
}

// The round's line counts the failures that were a pooler's cached failed-login error and names
// the SQLSTATE of the round's first ErrorResponse when that is well formed. It never holds an
// ErrorResponse's message, which can echo a credential.
func TestSignInRoundLineCountsCachedLoginFailuresAndHoldsNoServerMessage(t *testing.T) {
	for _, tc := range []struct {
		script   []string
		failing  int
		sqlstate string
	}{
		{script: []string{"query-failing", "error", "query-failing"}, failing: 2, sqlstate: "08P01"},
		{script: []string{"error", "error-mid-message", "query-failing"}, failing: 1, sqlstate: "28000"},
		{script: []string{"error-malformed-code", "query-failing"}, failing: 1, sqlstate: "none"},
	} {
		t.Run(strings.Join(tc.script, "+"), func(t *testing.T) {
			r := newRoundRig(t, func(_ *Config, r *roundRig) { r.instance.SetScript(tc.script...) })
			line := r.waitRounds(t, 1)[0]
			assertCompleteRound(t, line, len(tc.script))
			fields := roundFields(line)
			if got := fields["server_login_failing"]; got != fmt.Sprint(tc.failing) {
				t.Errorf("server_login_failing = %q, want %d: only an ErrorResponse whose message begins %q counts: %s", got, tc.failing, "server login has been failing", line)
			}
			if got := fields["first_sqlstate"]; got != tc.sqlstate {
				t.Errorf("first_sqlstate = %q, want %q, the well-formed code of the round's first ErrorResponse or none: %s", got, tc.sqlstate, line)
			}
			for _, text := range []string{"server login has been failing", "cached error", "08p01"} {
				if strings.Contains(line, text) {
					t.Errorf("round line holds %q from an ErrorResponse: %s", text, line)
				}
			}
			startups, _ := r.instance.Snapshot()
			if n := answeredQueries(startups); n != 32 {
				t.Errorf("answered SELECT 1 = %d, want 32", n)
			}
		})
	}
}

// answeredQueries counts the startups whose SELECT 1 the fake instance answered with its row,
// CommandComplete and an idle ReadyForQuery.
func answeredQueries(startups []testsessionproxy.Startup) int {
	n := 0
	for _, startup := range startups {
		if startup.Answered {
			n++
		}
	}
	return n
}

// roundFields reads a round line's key=value fields.
func roundFields(line string) map[string]string {
	fields := make(map[string]string)
	for _, field := range strings.Fields(line) {
		if key, value, ok := strings.Cut(field, "="); ok {
			fields[key] = value
		}
	}
	return fields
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

// clientSelectOne sends SELECT 1 on a client's connection and reads its answer through the
// idle ReadyForQuery that ends it.
func clientSelectOne(t *testing.T, frontend *pgproto3.Frontend) {
	t.Helper()
	frontend.Send(&pgproto3.Query{String: "SELECT 1"})
	if err := frontend.Flush(); err != nil {
		t.Fatal(err)
	}
	completed := false
	for {
		message, err := frontend.Receive()
		if err != nil {
			t.Fatal(err)
		}
		switch message := message.(type) {
		case *pgproto3.RowDescription, *pgproto3.DataRow:
		case *pgproto3.CommandComplete:
			completed = true
		case *pgproto3.ReadyForQuery:
			if !completed || message.TxStatus != 'I' {
				t.Fatalf("client's SELECT 1 ended with ReadyForQuery %q, CommandComplete read: %t", message.TxStatus, completed)
			}
			return
		default:
			t.Fatalf("client reply = %T", message)
		}
	}
}

func TestNewTokenRoundUsesItsOwnCertificateDespiteDelayedIssue(t *testing.T) {
	release := make(chan struct{})
	releaseAll := sync.OnceFunc(func() { close(release) })
	defer releaseAll()
	entered := make(chan struct{}, 10)
	r := newRoundRig(t, func(_ *Config, r *roundRig) {
		r.admin.BeforeIssue = func(ctx context.Context, token string) error {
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
	r.instance.FailNext.Store(true)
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
	startups, _ := r.instance.Snapshot()
	for _, startup := range startups {
		if startup.Token != "secret-login-token-0" {
			t.Errorf("new startup before certificate issue: %+v", startup)
		}
	}
	clientSelectOne(t, frontend)
	releaseAll()
	lines := r.waitRounds(t, 2)
	assertCompleteRound(t, lines[1], 0)
	frontend.Send(&pgproto3.Terminate{})
	_ = frontend.Flush()
	_ = client.Close()
	testwait.Eventually(t, "32 new-token startups and the connector's preserved probe", func() bool {
		startups, _ := r.instance.Snapshot()
		n := 0
		for _, startup := range startups {
			if startup.Token == "secret-login-token-1" {
				n++
			}
		}
		return n == 33
	})
	startups, _ = r.instance.Snapshot()
	for _, startup := range startups {
		if startup.Token != "secret-login-token-0" && startup.Token != "secret-login-token-1" {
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
	r := newRoundRig(t, func(_ *Config, r *roundRig) { r.instance.SetScript("hold"); r.instance.Hold = release })
	testwait.Receive(t, "round startup to be held", r.instance.Entered)
	client, frontend := roundClient(t, r.proxy)
	clientSelectOne(t, frontend)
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
	if n := r.instance.Maximum.Load(); n > 2 {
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
					r.admin.BeforeIssue = func(ctx context.Context, _ string) error {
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
		script := make([]string, 1000)
		for i := range script {
			script[i] = "error"
		}
		r.instance.SetScript(script...)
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
			iam := &testsessionproxy.IAMCredentials{T: t}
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
			for _, request := range iam.Requests() {
				if slices.Equal(request.Scopes, loginScopes) {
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
	testsessionproxy.UsePodCredentials(t)
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) { cfg.ImpersonateServiceAccount = "" })
	assertCompleteRound(t, r.waitRounds(t, 1)[0], 0)
	startups, _ := r.instance.Snapshot()
	if len(startups) != 32 {
		t.Fatalf("pod identity startups = %d", len(startups))
	}
	for _, startup := range startups {
		if startup.Token != testsessionproxy.PodToken {
			t.Errorf("pod certificate token = %q", startup.Token)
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
	before := r.instance.DialCount.Load()
	r.proxy.rounds.round(testwait.Context(t), testInstance, roundToken{token: oauth2.Token{AccessToken: testsessionproxy.ImpersonatedLoginToken, Expiry: time.Now().Add(49 * time.Minute)}})
	if r.instance.DialCount.Load() != before {
		t.Fatal("stale queued token made a round dial")
	}
	r.proxy.rounds.round(testwait.Context(t), testInstance, roundToken{token: oauth2.Token{AccessToken: testsessionproxy.ImpersonatedLoginToken, Expiry: time.Now().Add(time.Hour)}, replaces: time.Now().Add(500 * time.Millisecond)})
	if r.instance.DialCount.Load() != before {
		t.Fatal("round whose predecessor was expiring made a dial")
	}
	lines := r.waitRounds(t, 3)
	for _, line := range lines[1:] {
		if !strings.Contains(line, "result=incomplete") {
			t.Error(line)
		}
	}

	r.instance.SetScript("silent", "silent")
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
	if r.instance.DialCount.Load() == before {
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
	checkAdminCalls(t, r.admin, testsessionproxy.ImpersonatedAPIToken, "secret-login-token-0", "")
	if len(sts.exchanged()) != 1 {
		t.Errorf("writer exchanges = %d, want one shared by main and round connectors", len(sts.exchanged()))
	}
}

func TestShortLivedRoundTokenDoesNotRefuseAClient(t *testing.T) {
	r := newRoundRig(t, func(cfg *Config, _ *roundRig) {
		cfg.google.iam = handlerTransport{&testsessionproxy.IAMCredentials{T: t, Lifetime: 49 * time.Minute}}
	})
	line := r.waitRounds(t, 1)[0]
	if !strings.Contains(line, "result=incomplete") || !strings.Contains(line, "completed=0") {
		t.Errorf("short-lived token round = %s", line)
	}
	conn, frontend := roundClient(t, r.proxy)
	clientSelectOne(t, frontend)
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
