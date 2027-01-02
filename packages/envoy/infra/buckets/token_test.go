package buckets

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	loginBound  = 20 * time.Second
	createBound = 3 * refusalRetry
)

func noCredential(string) (string, bool) { return "", false }

func bucketsGrant() testnats.Grant {
	publish, subscribe := Grant()
	return testnats.Grant{Publish: testnats.GrantRules{Allow: publish}, Subscribe: testnats.GrantRules{Allow: subscribe}}
}

func bucketsService(token string) testnats.GrantedUser {
	return testnats.GrantedUser{User: natscred.ServiceUser, Password: token, Grant: bucketsGrant()}
}

func writeToken(t *testing.T, path, token string) {
	t.Helper()
	next := path + ".next"
	if err := os.WriteFile(next, []byte(token+"\n"), 0o600); err != nil {
		t.Fatalf("write the token: %v", err)
	}
	if err := os.Rename(next, path); err != nil {
		t.Fatalf("rename the token into place: %v", err)
	}
}

func runCreateWithin(t *testing.T, env func(string) (string, bool), args ...string) (int, string, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), createBound)
	defer cancel()
	run, client := noProof(t)
	var stdout, stderr strings.Builder
	code := command(ctx, clock.Real(), env, args, &stdout, &stderr, run, client)
	return code, stdout.String(), stderr.String()
}

func platformToken(expiry time.Time) string {
	part := func(claims string) string { return base64.RawURLEncoding.EncodeToString([]byte(claims)) }
	return part(`{"alg":"none"}`) + "." + part(fmt.Sprintf(`{"sub":"buckets-%s","exp":%d}`, rand.Text(), expiry.Unix())) + "." + part("unsigned")
}

type hubLogin struct {
	name, token string
	admitted    bool
}

type calloutHub struct {
	url    string
	logins chan hubLogin

	mu     sync.Mutex
	admits map[string]bool
}

func startCalloutHub(t *testing.T, tokens ...string) *calloutHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	_, url := testnats.StartWithCalloutServer(t, keys)
	h := &calloutHub{url: url, logins: make(chan hubLogin, 64)}
	h.admitOnly(tokens...)
	issuer, err := nkeys.FromSeed([]byte(keys.IssuerSeed))
	if err != nil {
		t.Fatalf("read the callout issuer's seed: %v", err)
	}
	curve, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	if err != nil {
		t.Fatalf("read the callout's curve seed: %v", err)
	}
	service, err := natsgo.Connect(url, testnats.SeedOption(t, keys.ServiceSeed), natsgo.NoReconnect())
	if err != nil {
		t.Fatalf("connect as the callout service: %v", err)
	}
	t.Cleanup(service.Close)
	publish, subscribe := Grant()
	if _, err := service.Subscribe("$SYS.REQ.USER.AUTH", func(msg *natsgo.Msg) {
		serverKey := msg.Header.Get("Nats-Server-Xkey")
		opened, err := curve.Open(msg.Data, serverKey)
		if err != nil {
			t.Errorf("open a login request: %v", err)
			return
		}
		request, err := jwt.DecodeAuthorizationRequestClaims(string(opened))
		if err != nil {
			t.Errorf("read a login request: %v", err)
			return
		}
		login := hubLogin{name: request.ConnectOptions.Name, token: request.ConnectOptions.Password}
		h.mu.Lock()
		login.admitted = request.ConnectOptions.Username == natscred.ServiceUser && h.admits[login.token]
		h.mu.Unlock()
		response := jwt.NewAuthorizationResponseClaims(request.UserNkey)
		response.Audience = request.Server.ID
		if login.admitted {
			user := jwt.NewUserClaims(request.UserNkey)
			user.Audience = "$G"
			user.Pub.Allow.Add(publish...)
			user.Sub.Allow.Add(subscribe...)
			if response.Jwt, err = user.Encode(issuer); err != nil {
				t.Errorf("sign a login's user: %v", err)
				return
			}
		} else {
			response.Error = "the test admits no such login"
		}
		answer, err := response.Encode(issuer)
		if err != nil {
			t.Errorf("sign a login's answer: %v", err)
			return
		}
		sealed, err := curve.Seal([]byte(answer), serverKey)
		if err != nil {
			t.Errorf("seal a login's answer: %v", err)
			return
		}
		_ = msg.Respond(sealed)
		select {
		case h.logins <- login:
		default:
		}
	}); err != nil {
		t.Fatalf("answer logins: %v", err)
	}
	if err := service.Flush(); err != nil {
		t.Fatalf("flush the callout's subscription: %v", err)
	}
	return h
}

func (h *calloutHub) admitOnly(tokens ...string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.admits = map[string]bool{}
	for _, token := range tokens {
		h.admits[token] = true
	}
}

func (h *calloutHub) awaitAdmitted(t *testing.T, what, token string) {
	t.Helper()
	end := time.Now().Add(loginBound)
	var seen []string
	for {
		login, ok := testwait.Within(h.logins, time.Until(end))
		if !ok {
			t.Fatalf("no login of the command's own connection with %s came within %s; logins seen: %v", what, loginBound, seen)
		}
		if login.token == token && login.admitted && !strings.HasSuffix(login.name, " probe") {
			return
		}
		seen = append(seen, fmt.Sprintf("%q admitted=%t with the token %s", login.name, login.admitted, tokenName(login.token, token)))
	}
}

func tokenName(token, awaited string) string {
	if token == awaited {
		return "awaited"
	}
	return "another"
}

func connectAsBuckets(t *testing.T, url, file string) *bus.Client {
	t.Helper()
	return connectAsBucketsWith(t, url, natscred.ServiceFile(file, "--token-file"))
}

func connectAsBucketsWith(t *testing.T, url string, reader natscred.TokenReader) *bus.Client {
	t.Helper()
	inbox, _ := inboxOption(InboxPrefix)
	var stderr strings.Builder
	nc := connect(t.Context(), &stderr, url, reader,
		append(inbox, bus.WithEnvironment(operatorEnvironment(noCredential)), bus.WithName(t.Name()))...)
	if nc == nil {
		t.Fatalf("connect as the buckets service: %s", stderr.String())
	}
	t.Cleanup(nc.Close)
	if stderr.Len() != 0 {
		t.Fatalf("connect wrote to standard error: %s", stderr.String())
	}
	return nc
}

func metadataServer(t *testing.T, audience, token string) *atomic.Int64 {
	t.Helper()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		if r.URL.Path != "/computeMetadata/v1/instance/service-accounts/default/identity" || r.Header.Get("Metadata-Flavor") != "Google" ||
			r.URL.Query().Get("audience") != audience {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, token)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	return &asked
}

type countingProxy struct {
	url                          string
	dials, connects, endedSilent atomic.Int64
	mu                           sync.Mutex
	open                         []net.Conn
	closed                       bool
	running                      sync.WaitGroup
}

func startCountingProxy(t *testing.T, target string) *countingProxy {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen for the counting proxy: %v", err)
	}
	p := &countingProxy{url: "nats://" + listener.Addr().String()}
	t.Cleanup(func() {
		_ = listener.Close()
		p.mu.Lock()
		p.closed = true
		for _, conn := range p.open {
			_ = conn.Close()
		}
		p.mu.Unlock()
		p.running.Wait()
	})
	address := strings.TrimPrefix(target, "nats://")
	p.running.Go(func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			p.dials.Add(1)
			p.running.Go(func() { p.relay(t, client, address) })
		}
	})
	return p
}

func (p *countingProxy) hold(conn net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		_ = conn.Close()
		return false
	}
	p.open = append(p.open, conn)
	return true
}

func (p *countingProxy) relay(t *testing.T, client net.Conn, address string) {
	defer client.Close()
	if !p.hold(client) {
		return
	}
	server, err := net.DialTimeout("tcp", address, 5*time.Second)
	if err != nil {
		t.Errorf("the counting proxy could not reach %s: %v", address, err)
		return
	}
	defer server.Close()
	if !p.hold(server) {
		return
	}
	p.running.Go(func() {
		_, _ = io.Copy(client, server)
		_ = client.Close()
	})
	var seen []byte
	buf := make([]byte, 32<<10)
	counted := false
	defer func() {
		if !counted {
			p.endedSilent.Add(1)
		}
	}()
	for {
		n, err := client.Read(buf)
		if n > 0 {
			if !counted {
				seen = append(seen, buf[:n]...)
				if bytes.Contains(seen, []byte("CONNECT ")) {
					p.connects.Add(1)
					counted, seen = true, nil
				}
			}
			if _, werr := server.Write(buf[:n]); werr != nil {
				return
			}
		}
		if err != nil {
			return
		}
	}
}

func requireNoCredential(t *testing.T, what, output string, credentials ...string) {
	t.Helper()
	for _, credential := range credentials {
		if strings.Contains(output, credential) {
			t.Fatalf("%s printed a credential that the test made (the output is not shown)", what)
		}
	}
}

type createResult struct {
	code           int
	stdout, stderr string
}

func TestAConnectErrorNamesTheHubWithoutTheURLsPathOrQuery(t *testing.T) {
	t.Parallel()
	host := testport.Refused(t)
	secret := "query-secret-" + rand.Text()
	token := "buckets-token-" + rand.Text()
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, token)
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	run, client := noProof(t)
	ended := make(chan createResult, 1)
	go func() {
		var stdout, stderr strings.Builder
		code := command(ctx, clock.Real(), noCredential, []string{"create", "--nats", "ws://" + host + "/hub/" + secret + "?auth=" + secret, "--token-file", file, "--bucket", bus.KnownSessionBucket}, &stdout, &stderr, run, client)
		ended <- createResult{code, stdout.String(), stderr.String()}
	}()
	const bound = 20 * time.Second
	got, ok := testwait.Within(ended, bound)
	if !ok {
		t.Fatalf("create against a port that refuses every dial ran on past %s", bound)
	}
	if strings.Contains(got.stderr+got.stdout, secret) || strings.Contains(got.stderr+got.stdout, token) {
		t.Fatal("the connect error holds the --nats URL's path or query, or the service's token (output not shown)")
	}
	if got.code != 1 || !strings.Contains(got.stderr, "envoy-infra buckets: connect to ws://"+host+": ") {
		t.Fatalf("create against a port that refuses every dial = %d, want 1 and an error that names ws://%s alone\nstdout: %s\nstderr: %s", got.code, host, got.stdout, got.stderr)
	}
}

func TestACreateAgainstAHubThatAdmitsTheLoginAndThenNeverAnswersEndsWithItsContext(t *testing.T) {
	t.Parallel()
	url, logins := silentHub(t)
	file := filepath.Join(t.TempDir(), "token")
	token := "buckets-token-" + rand.Text()
	writeToken(t, file, token)
	const bound = 2 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	run, client := noProof(t)
	ended := make(chan createResult, 1)
	started := time.Now()
	go func() {
		var stdout, stderr strings.Builder
		code := command(ctx, clock.Real(), noCredential, []string{"create", "--nats", url, "--token-file", file, "--bucket", bus.KnownSessionBucket}, &stdout, &stderr, run, client)
		ended <- createResult{code, stdout.String(), stderr.String()}
	}()
	const slack = 3 * time.Second
	got, ok := testwait.Within(ended, bound+slack)
	if !ok {
		t.Fatalf("create against a hub that admits the login and then never answers ran on %s past its %s context", slack, bound)
	}
	requireNoCredential(t, "create against a hub that admits the login and then never answers", got.stdout+got.stderr, token)
	if n := logins.Load(); n == 0 {
		t.Fatalf("the hub got no CONNECT, so the run ended before any login (%d after %s)\nstderr: %s", got.code, time.Since(started).Round(time.Millisecond), got.stderr)
	}
	if got.code != 1 || got.stdout != "" || !strings.HasPrefix(got.stderr, "envoy-infra buckets: connect to "+url+": ") || !strings.Contains(got.stderr, context.DeadlineExceeded.Error()) {
		t.Fatalf("create against a hub that admits the login and then never answers = %d after %s, want 1 and the connect's end with its context\nstdout: %s\nstderr: %s", got.code, time.Since(started).Round(time.Millisecond), got.stdout, got.stderr)
	}
}

func silentHub(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	var logins atomic.Int64
	url, _ := acceptHeld(t, func(conn net.Conn) {
		if _, err := io.WriteString(conn, `INFO {"server_id":"silent","server_name":"silent","version":"2.10.0","proto":1,"headers":true,"max_payload":1048576}`+"\r\n"); err != nil {
			return
		}
		lines := bufio.NewReader(conn)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			switch {
			case strings.HasPrefix(line, "CONNECT "):
				logins.Add(1)
			case strings.HasPrefix(line, "PING"):
				if _, err := io.WriteString(conn, "PONG\r\n"); err != nil {
					return
				}
			}
		}
	})
	return url, &logins
}

func heldListener(t *testing.T) (string, *atomic.Int64) {
	t.Helper()
	return acceptHeld(t, nil)
}

func acceptHeld(t *testing.T, serve func(net.Conn)) (string, *atomic.Int64) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	var (
		held     sync.Mutex
		closed   bool
		conns    []net.Conn
		running  sync.WaitGroup
		accepted atomic.Int64
	)
	t.Cleanup(func() {
		_ = listener.Close()
		held.Lock()
		closed = true
		for _, conn := range conns {
			_ = conn.Close()
		}
		held.Unlock()
		running.Wait()
	})
	running.Go(func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted.Add(1)
			held.Lock()
			if closed {
				held.Unlock()
				_ = conn.Close()
				return
			}
			conns = append(conns, conn)
			held.Unlock()
			if serve != nil {
				running.Go(func() { serve(conn) })
			}
		}
	})
	return "nats://" + listener.Addr().String(), &accepted
}

func TestTheBucketsServiceRunsCreateAndCheckWithItsTokenFile(t *testing.T) {
	t.Parallel()
	token := "buckets-token-" + rand.Text()
	hub := testnats.StartGranted(t, bucketsService(token))
	_, js := jetStream(t, hub.AdminURL)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, token)
	create := []string{"create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket}

	code, stdout, stderr := runCreateWithin(t, noCredential, create...)
	requireNoCredential(t, "control: create with no credential", stdout+stderr, token)
	if code != 1 || stdout != "" || !strings.Contains(strings.ToLower(stderr), "authorization violation") {
		t.Fatalf("control: create with no credential = %d, want 1 and the server's refusal\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
	code, stdout, stderr = runCreateWithin(t, noCredential, append(create, "--token-file", file)...)
	requireNoCredential(t, "create as the buckets service", stdout+stderr, token)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create as the buckets service = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	streamOf(t, js, bus.KnownSessionBucket)

	w := &world{hostAnswers: map[string][]string{"box-1": {clean(150)}}}
	code, stdout, stderr = runCommandOn(t, clock.Real(), noCredential, w, nil, "check", "--nats", hub.URL(), "--token-file", file, "--bucket", bus.KnownSessionBucket, "--host", "box-1")
	requireNoCredential(t, "check as the buckets service", stdout+stderr, token)
	if code != 0 || !strings.Contains(stdout, "proven: no writer of the buckets runs") {
		t.Fatalf("check as the buckets service = %d, want 0 and the proof\nstdout: %s\nstderr: %s", code, stdout, stderr)
	}
}

//nolint:paralleltest // metadataServer sets GCE_METADATA_HOST with t.Setenv.
func TestTheBucketsServiceRunsCreateWithItsGoogleIdentityToken(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := "google-token-" + rand.Text()
	asked := metadataServer(t, audience, token)
	hub := testnats.StartGranted(t, bucketsService(token))
	_, js := jetStream(t, hub.AdminURL)

	code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket, "--google-audience", audience)
	requireNoCredential(t, "create as the buckets service with its Google identity token", stdout+stderr, token)
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want || stderr != "" {
		t.Fatalf("create as the buckets service with its Google identity token = %d, want 0, %q and nothing on standard error\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	streamOf(t, js, bus.KnownSessionBucket)
	if asked.Load() == 0 {
		t.Fatal("the create asked the metadata server nothing")
	}
}

func TestALoginAfterTheFirstPresentsTheGoogleTokenItHoldsWhileTheMetadataServerIsSlow(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := platformToken(time.Now().Add(time.Hour))
	var asked, delay atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		select {
		case <-time.After(time.Duration(delay.Load())):
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, token)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	hub := testnats.StartGranted(t, bucketsService(token))
	nc := connectAsBucketsWith(t, hub.URL(), &googleToken{ctx: t.Context(), audience: audience})
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	const slow = 6 * time.Second
	delay.Store(int64(slow))
	before := asked.Load()
	if err := nc.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	const bound = 4 * time.Second
	if _, ok := testwait.Within(relogged, bound); !ok {
		t.Fatalf("the connection did not log in again within %s of a reconnect while the metadata server takes %s, past the NATS handshake's 5 s", bound, slow)
	}
	if n := asked.Load() - before; n != 0 {
		t.Fatalf("the login after the first asked the metadata server %d times while the token it holds has an hour left, want none", n)
	}
}

func TestALoginNearTheGoogleTokensEndPresentsItWhileASlowReadFetchesTheNextOne(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	const slow = 6 * time.Second
	ending, renewed := platformToken(time.Now().Add(9*time.Minute)), platformToken(time.Now().Add(time.Hour))
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) == 1 {
			_, _ = fmt.Fprint(w, ending)
			return
		}
		select {
		case <-time.After(slow):
		case <-r.Context().Done():
			return
		}
		_, _ = fmt.Fprint(w, renewed)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	_, url := testnats.Start(t)
	reader := &googleToken{ctx: t.Context(), audience: audience}
	nc := connectAsBucketsWith(t, url, reader)
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	if err := nc.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	const bound = 4 * time.Second
	if _, ok := testwait.Within(relogged, bound); !ok {
		t.Fatalf("the connection did not log in again within %s of a reconnect while its token has 9 minutes left and the metadata server takes %s, past the NATS handshake's 5 s", bound, slow)
	}
	testwait.WithinPolling(t, slow+loginBound, testwait.Poll, "the token read beside the login to hold the renewed token", func() bool {
		token, err := reader.Read()
		return err == nil && token == renewed
	})
	if n := asked.Load(); n != 2 {
		t.Fatalf("the metadata server was asked %d times, want twice: the first read, and one read of the next token however many logins and reads asked meanwhile", n)
	}
}

func TestTheBucketsServiceReadsItsTokenAgainAtEachLogin(t *testing.T) {
	t.Parallel()
	first, second := "buckets-token-"+rand.Text(), "buckets-token-"+rand.Text()
	hub := startCalloutHub(t, first)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, first)
	nc := connectAsBuckets(t, hub.url, file)
	hub.awaitAdmitted(t, "the first token", first)
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	writeToken(t, file, second)
	hub.admitOnly(second)
	if err := nc.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	hub.awaitAdmitted(t, "the token renamed into place", second)
	if _, ok := testwait.Within(relogged, loginBound); !ok {
		t.Fatalf("the connection did not read itself connected within %s of the login with the token renamed into place", loginBound)
	}
}

func TestTheBucketsKeeperLogsInAgainWithARenewedTokenBeforeTheLoginEnds(t *testing.T) {
	t.Parallel()
	now := time.Now()
	ending, renewed := platformToken(now.Add(natscred.ShortestDrawnToken+30*time.Second)), platformToken(now.Add(time.Hour))
	hub := startCalloutHub(t, ending, renewed)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, ending)
	nc := connectAsBuckets(t, hub.url, file)
	hub.awaitAdmitted(t, "the token that ends soon", ending)
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	writeToken(t, file, renewed)
	hub.awaitAdmitted(t, "the renewed token, with no disconnect by the hub and no reconnect by the test", renewed)
	if _, ok := testwait.Within(relogged, loginBound); !ok {
		t.Fatalf("the connection did not read itself connected within %s of the login with the renewed token", loginBound)
	}
}

//nolint:paralleltest // metadataServer sets GCE_METADATA_HOST with t.Setenv.
func TestAServiceTokenFlagRefusesANATSURLThatCarriesACredential(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := "buckets-token-" + rand.Text()
	asked := metadataServer(t, audience, token)
	password := "other-password-" + rand.Text()
	hub := testnats.StartGranted(t, testnats.GrantedUser{User: "other", Password: password, Grant: bucketsGrant()}, bucketsService(token))
	proxy := startCountingProxy(t, hub.URL())
	_, js := jetStream(t, hub.AdminURL)
	withCredential := "nats://other:" + password + "@" + strings.TrimPrefix(proxy.url, "nats://")
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, token)

	for _, flags := range [][]string{{"--token-file", file}, {"--google-audience", audience}} {
		t.Run(flags[0], func(t *testing.T) {
			code, stdout, stderr := runCreateWithin(t, noCredential, append([]string{"create", "--nats", withCredential, "--bucket", bus.KnownSessionBucket}, flags...)...)
			if strings.Contains(stdout+stderr, password) || strings.Contains(stdout+stderr, token) {
				t.Fatalf("create with %s and a URL that carries a credential printed the URL's password or the service's token (the output is not shown)", flags[0])
			}
			want := "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenUserinfoReason + "\n"
			if code != 2 || stdout != "" || stderr != want {
				t.Fatalf("create with %s and a URL that carries a credential = %d, want 2 and only %q\nstdout: %s\nstderr: %s", flags[0], code, want, stdout, stderr)
			}
		})
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the refused runs asked the metadata server %d times, want none", n)
	}
	if n := proxy.dials.Load(); n != 0 {
		t.Fatalf("the refused runs dialed the hub %d times, want none", n)
	}
	if _, err := js.StreamInfo("KV_" + bus.KnownSessionBucket); !errors.Is(err, natsgo.ErrStreamNotFound) {
		t.Fatalf("after the refused runs the info of KV_%s = %v, want %v", bus.KnownSessionBucket, err, natsgo.ErrStreamNotFound)
	}

	code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", withCredential, "--bucket", bus.KnownSessionBucket)
	if strings.Contains(stdout+stderr, password) || strings.Contains(stdout+stderr, token) {
		t.Fatal("control: create as the URL's user printed its password or the service's token (the output is not shown)")
	}
	if code != 0 || proxy.dials.Load() == 0 {
		t.Fatalf("control: create as the URL's user = %d after %d dials, want 0 after a dial: the URL's credential signs in through the proxy\nstdout: %s\nstderr: %s", code, proxy.dials.Load(), stdout, stderr)
	}
}

//nolint:paralleltest // metadataServer sets GCE_METADATA_HOST with t.Setenv.
func TestAServiceTokenIsReadOnlyAfterTheURLIsChecked(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := "google-token-" + rand.Text()
	asked := metadataServer(t, audience, token)
	absent := filepath.Join(t.TempDir(), "absent")
	for _, flags := range [][]string{{"--token-file", absent}, {"--google-audience", audience}} {
		for _, row := range []struct {
			name, url string
			code      int
			want      string
		}{
			{"a URL that does not parse", "nats://127.0.0.1:not-a-port", 1, unreadableURL},
			{"a URL with no host", "nats://:4222", 2, "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenHostReason},
			{"a URL with no scheme and no host", ":4222", 2, "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenHostReason},
			{"a WebSocket URL with no host", "ws://:8080/", 2, "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenHostReason},
			{"an https URL", "https://127.0.0.1:4222", 2, "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenSchemeReason},
			{"a URL of another scheme", "http://127.0.0.1:4222", 2, "envoy-infra buckets: " + flags[0] + " signs in as the buckets service, and the --nats URL cannot carry the service's token: " + natsurl.TokenSchemeReason},
		} {
			t.Run(flags[0]+" "+row.name, func(t *testing.T) {
				code, stdout, stderr := runCreateWithin(t, noCredential, append([]string{"create", "--nats", row.url, "--bucket", bus.KnownSessionBucket}, flags...)...)
				requireNoCredential(t, "create with "+flags[0]+" and "+row.name, stdout+stderr, token)
				if code != row.code || stdout != "" || stderr != row.want+"\n" {
					t.Fatalf("create with %s and %s = %d, want %d and only %q\nstdout: %s\nstderr: %s", flags[0], row.name, code, row.code, row.want, stdout, stderr)
				}
			})
		}
	}
	if n := asked.Load(); n != 0 {
		t.Fatalf("the runs with a URL that does not parse or that cannot carry a token asked the metadata server %d times, want none", n)
	}
}

func TestTheServiceTokenFlagsRefuseAnotherIdentity(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	writeToken(t, file, "unread-token")
	const url = "nats://127.0.0.1:4222"
	const notRegular = "--token-file names no regular file, and a read of anything else, such as a named pipe, can wait without end: name the file that holds the token"
	for _, row := range []struct {
		name string
		env  func(string) (string, bool)
		args []string
		want string
	}{
		{"both flags", noCredential, []string{"--token-file", file, "--google-audience", "https://buckets"},
			"--token-file and --google-audience are both set; a run connects to NATS as one identity, so give one"},
		{"an empty --token-file", noCredential, []string{"--token-file="}, "--token-file is set but names no file"},
		{"a directory", noCredential, []string{"--token-file", dir}, notRegular},
		{"a character device", noCredential, []string{"--token-file", os.DevNull}, notRegular},
		{"an empty --google-audience", noCredential, []string{"--google-audience", "  "}, "--google-audience is set but empty"},
		{"--break-glass", noCredential, []string{"--token-file", file, "--break-glass", "--operator", "oncall", "--bucket", bus.SessionBucket},
			"--token-file signs in as the buckets service, and --break-glass runs as a listener's user from the environment: leave one off"},
		{"a seed in the environment", testnats.SeedOnly(seed), []string{"--token-file", file},
			"--token-file signs in as the buckets service, and NATS_NKEY_SEED is set in the environment; a run connects to NATS as one identity, so unset it"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, stdout, stderr := runCreateWithin(t, row.env, append([]string{"create", "--nats", url}, row.args...)...)
			if strings.Contains(stdout+stderr, seed) {
				t.Fatal("the refusal echoes the environment's seed (the output is not shown)")
			}
			requireNoCredential(t, "create with "+row.name, stdout+stderr, "unread-token")
			if code != 2 || stdout != "" || stderr != "envoy-infra buckets: "+row.want+"\n" {
				t.Fatalf("create with %v = %d, want 2 and only %q\nstdout: %s\nstderr: %s", row.args, code, row.want, stdout, stderr)
			}
		})
	}
	for _, variable := range []string{"NATS_NKEY_SEED_FILE", "NATS_NKEY_SEED", "NATS_SERVICE_TOKEN_FILE", "NATS_SERVICE_GOOGLE_AUDIENCE"} {
		for _, flags := range [][]string{{"--token-file", file}, {"--google-audience", "https://buckets"}} {
			t.Run(variable+" with "+flags[0], func(t *testing.T) {
				t.Parallel()
				env := func(name string) (string, bool) {
					if name == variable {
						return "set", true
					}
					return "", false
				}
				code, _, stderr := runCreateWithin(t, env, append([]string{"create", "--nats", url}, flags...)...)
				requireNoCredential(t, "create with "+variable+" set", stderr, "unread-token")
				if want := flags[0] + " signs in as the buckets service, and " + variable + " is set in the environment"; code != 2 || !strings.Contains(stderr, want) {
					t.Fatalf("create with %s set = %d, want 2 and %q\n%s", variable, code, want, stderr)
				}
			})
		}
	}
}

func TestATokenFileItCannotUseConnectsToNothingAndIsNotEchoed(t *testing.T) {
	t.Parallel()
	refused := "refused-token-" + rand.Text()
	hub := testnats.StartGranted(t, bucketsService("buckets-token-"+rand.Text()))
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty")
	if err := os.WriteFile(empty, []byte(" \n"), 0o600); err != nil {
		t.Fatalf("write the empty token file: %v", err)
	}
	wrong := filepath.Join(dir, "wrong")
	writeToken(t, wrong, refused)
	for _, row := range []struct {
		name, file, want string
		dials            bool
	}{
		{"a missing file", filepath.Join(dir, "absent"), "envoy-infra buckets: connect: natscred: --token-file names a service token file that could not be read: ", false},
		{"an empty file", empty, "envoy-infra buckets: connect: natscred: the service token file " + empty + ", which --token-file names, is empty\n", false},
		{"a token the hub refuses", wrong, "envoy-infra buckets: connect to ", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			proxy := startCountingProxy(t, hub.URL())
			code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", proxy.url, "--token-file", row.file, "--bucket", bus.SessionBucket)
			if strings.Contains(stdout+stderr, refused) {
				t.Fatalf("create with %s printed the token (the output is not shown)", row.name)
			}
			if code != 1 || stdout != "" || !strings.HasPrefix(stderr, row.want) {
				t.Fatalf("create with %s = %d, want 1 and %q first\nstdout: %s\nstderr: %s", row.name, code, row.want, stdout, stderr)
			}
			if dialed := proxy.dials.Load() > 0; dialed != row.dials {
				t.Fatalf("create with %s dialed the hub %d times, want a dial: %t", row.name, proxy.dials.Load(), row.dials)
			}
			if row.dials && !strings.Contains(strings.ToLower(stderr), "authorization violation") {
				t.Fatalf("create with a token the hub refuses names no refusal: %s", stderr)
			}
		})
	}
}

func TestTheFirstLoginPresentsTheTokenTheCommandAlreadyRead(t *testing.T) {
	// Not parallel: it sets GCE_METADATA_HOST, an environment variable of the whole process (t.Setenv).
	const audience = "https://buckets.example"
	token := "google-token-" + rand.Text()
	var asked atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) > 1 {
			http.Error(w, "the test serves one token", http.StatusServiceUnavailable)
			return
		}
		_, _ = fmt.Fprint(w, token)
	}))
	t.Cleanup(server.Close)
	t.Setenv("GCE_METADATA_HOST", strings.TrimPrefix(server.URL, "http://"))
	hub := testnats.StartGranted(t, bucketsService(token))

	code, stdout, stderr := runCreateWithin(t, noCredential, "create", "--nats", hub.URL(), "--bucket", bus.KnownSessionBucket, "--google-audience", audience)
	if strings.Contains(stdout+stderr, token) {
		t.Fatal("create with a metadata server that serves one token printed the token (the output is not shown)")
	}
	if want := "created " + bus.KnownSessionBucket + " (1 copies)" + uncertainCreateSuffix; code != 0 || stdout != want {
		t.Fatalf("create with a metadata server that serves one token = %d, want 0 and %q: the first login reads the token again\nstdout: %s\nstderr: %s", code, want, stdout, stderr)
	}
	if n := asked.Load(); n != 1 {
		t.Fatalf("the create asked the metadata server %d times, want once", n)
	}
}

func TestATokenReadThatFailsSendsNoLoginToAHubThatTakesAnyPassword(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	proxy := startCountingProxy(t, url)
	file := filepath.Join(t.TempDir(), "token")
	writeToken(t, file, "buckets-token-"+rand.Text())
	nc := connectAsBuckets(t, proxy.url, file)
	if n := proxy.connects.Load(); n != 1 {
		t.Fatalf("the first login sent %d CONNECTs, want 1", n)
	}
	relogged := nc.Conn.StatusChanged(natsgo.CONNECTED)
	defer nc.Conn.RemoveStatusListener(relogged)

	if err := os.Remove(file); err != nil {
		t.Fatalf("remove the token file: %v", err)
	}
	silent := proxy.endedSilent.Load()
	if err := nc.Conn.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	testwait.WithinPolling(t, loginBound, testwait.Poll, "two attempts of the connection with no token to read that ended with no CONNECT", func() bool {
		return proxy.endedSilent.Load() >= silent+2
	})
	if n := proxy.connects.Load(); n != 1 {
		t.Fatalf("after the token file was removed the connection sent %d CONNECTs in all, want only the first: a failed read sends no login", n)
	}
	if nc.Conn.Status() == natsgo.CONNECTED {
		t.Fatal("the connection reads itself connected with no token to read")
	}

	writeToken(t, file, "buckets-token-"+rand.Text())
	if _, ok := testwait.Within(relogged, loginBound); !ok {
		t.Fatalf("control: the connection did not log in within %s of the token file's return", loginBound)
	}
	if n := proxy.connects.Load(); n < 2 {
		t.Fatalf("control: the login after the token file's return sent no CONNECT through the proxy (%d in all)", n)
	}
}

func TestACreateAgainstAHubThatNeverAnswersEndsWithItsContext(t *testing.T) {
	t.Parallel()
	url, accepted := heldListener(t)
	file := filepath.Join(t.TempDir(), "token")
	token := "buckets-token-" + rand.Text()
	writeToken(t, file, token)
	const bound = 2 * time.Second
	ctx, cancel := context.WithTimeout(t.Context(), bound)
	defer cancel()
	run, client := noProof(t)
	ended := make(chan createResult, 1)
	started := time.Now()
	go func() {
		var stdout, stderr strings.Builder
		code := command(ctx, clock.Real(), noCredential, []string{"create", "--nats", url, "--token-file", file, "--bucket", bus.KnownSessionBucket}, &stdout, &stderr, run, client)
		ended <- createResult{code, stdout.String(), stderr.String()}
	}()
	const slack = 5 * time.Second
	got, ok := testwait.Within(ended, bound+slack)
	if !ok {
		t.Fatalf("create against a hub that never answers ran on %s past its %s context", slack, bound)
	}
	requireNoCredential(t, "create against a hub that never answers", got.stdout+got.stderr, token)
	if n := accepted.Load(); n == 0 {
		t.Fatalf("the listener accepted no connection, so the run ended before any dial (%d after %s)\nstderr: %s", got.code, time.Since(started).Round(time.Millisecond), got.stderr)
	}
	if got.code != 1 || got.stdout != "" || !strings.Contains(got.stderr, context.DeadlineExceeded.Error()) {
		t.Fatalf("create against a hub that never answers = %d after %s, want 1 and its context's end\nstdout: %s\nstderr: %s", got.code, time.Since(started).Round(time.Millisecond), got.stdout, got.stderr)
	}
}
