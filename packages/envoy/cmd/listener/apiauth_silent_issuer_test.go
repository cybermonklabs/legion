package main

import (
	"encoding/base64"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAHalfClosedRequestGetsNoAnswerFromAnOldKeySet(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "key-a")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	keys.Now = fake.Now
	verifier := oidc.DiscoveredVerifier(oidc.NewWithKeys(issuer.URL(), listenerTestAudience, keys))
	token := issuer.Mint(t, signing, issuer.Claims(listenerTestSubject, listenerTestAudience))
	sessions := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "the session list") })
	server := httptest.NewServer(apiAuth(listenerAPIAuth{verifier: verifier, logger: logging.NewWithWriter("half-close", &logtest.Buffer{}), clock: fake}, sessions))
	t.Cleanup(server.Close)
	addr := server.Listener.Addr().String()
	if status := rawSessionsStatus(t, addr, token, false); status != http.StatusOK {
		t.Fatalf("a token signed by the published key-a: status %d, want 200", status)
	}
	issuer.Withdraw("key-a")
	issuer.PublishKey(t, "key-b")
	issuer.HoldKeys(t)
	fake.Advance(keys.Lifetime + keys.MinRefresh)
	if status := rawSessionsStatus(t, addr, token, true); status != http.StatusUnauthorized {
		t.Fatalf("a half-closed request with a token signed by the withdrawn key-a, the key set Lifetime + MinRefresh old: status %d, want 401", status)
	}
}

func rawSessionsStatus(t *testing.T, addr, bearer string, halfClose bool) int {
	t.Helper()
	conn, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := fmt.Fprintf(conn, "GET /v1/sessions HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nConnection: close\r\n\r\n", addr, bearer); err != nil {
		t.Fatal(err)
	}
	if halfClose {
		if err := conn.(*net.TCPConn).CloseWrite(); err != nil {
			t.Fatal(err)
		}
	}
	if giveUp, bounded := testwait.GiveUpAt(t); bounded {
		if err := conn.SetReadDeadline(giveUp); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := io.ReadAll(conn)
	if err != nil {
		t.Fatalf("reading the answer: %v", err)
	}
	var status int
	if _, err := fmt.Sscanf(strings.SplitN(string(raw), "\r\n", 2)[0], "HTTP/1.1 %d", &status); err != nil {
		t.Fatalf("the answer's status line %q: %v", strings.SplitN(string(raw), "\r\n", 2)[0], err)
	}
	return status
}

func TestAnIdentityTokenOfASilentIssuerIsAnswered503(t *testing.T) {
	t.Parallel()
	for _, branch := range []string{"a projected token", "a Google identity token"} {
		for _, joins := range []bool{false, true} {
			name := branch + ", the request starts the attempt"
			if joins {
				name = branch + ", the request joins an attempt under way"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				issuer, accepted := silentIssuer(t)
				verifier := oidc.NewLazyVerifier(issuer, listenerTestAudience)
				fake := clocktest.New(time.Unix(0, 0))
				auth := listenerAPIAuth{token: "example-shared-token", logger: logging.NewWithWriter("silent-issuer", &logtest.Buffer{}), clock: fake}
				if branch == "a projected token" {
					auth.verifier = verifier
				} else {
					auth.google = &googleIdentities{audience: listenerTestAudience, verifier: verifier, accounts: []string{listenerGoogleAccount}}
				}
				server := serveThroughTheServer(t, auth)
				if joins {
					go verifier.Run(t.Context())
					testwait.Receive(t, "the background discovery to dial the silent issuer", accepted)
				}
				arrival := fake.Now()
				answered := server.send(t, unsignedToken(issuer, ""))
				if !joins {
					testwait.Receive(t, "the request's own discovery attempt to dial the silent issuer", accepted)
				}
				requireABudget503(t, fake, arrival, answered, branch+" of a silent issuer")
			})
		}
	}
}

func TestAProjectedTokenOfASilentKeySetIsAnswered503(t *testing.T) {
	t.Parallel()
	keySet, keyRead := silentIssuer(t)
	var issuer string
	discovery := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"issuer":%q,"jwks_uri":%q,"authorization_endpoint":%q,"id_token_signing_alg_values_supported":["RS256"]}`,
			issuer, keySet+"/keys", issuer+"/auth")
	}))
	t.Cleanup(discovery.Close)
	issuer = discovery.URL
	verifier := oidc.NewLazyVerifier(issuer, listenerTestAudience)
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("silent-key-set", &logtest.Buffer{}), clock: fake})

	arrival := fake.Now()
	answered := server.send(t, unsignedToken(issuer, "example-key"))
	testwait.Receive(t, "the request's key-set read to dial the silent key set once discovery answered", keyRead)
	requireABudget503(t, fake, arrival, answered, "a projected token whose key set never answers")
}

func TestAProjectedTokenOfASlowIssuerIsAnsweredWithinTheWriteDeadline(t *testing.T) {
	t.Parallel()
	const discoveryLatency, keysLatency = 3 * time.Second, 7 * time.Second
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "slow-issuer-key")
	releaseDiscovery := issuer.HoldDiscovery(t)
	releaseKeys := issuer.HoldKeys(t)
	verifier := oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience)
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("slow-issuer", &logtest.Buffer{}), clock: fake})
	write := server.server.WriteTimeout
	if identityBudget >= write {
		t.Fatalf("identityBudget (%s) is not under the write deadline newHTTPServer gives a route (%s): a slow issuer's 503 would be cut off with no answer", identityBudget, write)
	}
	if discoveryLatency >= identityBudget || keysLatency >= oidc.DefaultKeysFetchTimeout || discoveryLatency+keysLatency < write {
		t.Fatalf("the issuer's latencies, %s and %s, no longer make the case: discovery inside identityBudget (%s), the key read inside its own %s, the two together at the write deadline (%s)",
			discoveryLatency, keysLatency, identityBudget, oidc.DefaultKeysFetchTimeout, write)
	}
	token := issuer.Mint(t, key, issuer.Claims(listenerTestSubject, listenerTestAudience))

	start := fake.Now()
	first := server.send(t, token)
	awaitReads(t, "the first request's discovery read", issuer.DiscoveryRequests, 1)
	fake.Set(start.Add(discoveryLatency))
	releaseDiscovery()
	awaitReads(t, "the first request's key-set read, once discovery answered", issuer.JWKSFetches, 1)
	requireABudget503(t, fake, start, first, "a projected token of an issuer 3 s slow to discover and 7 s slow to give its keys")

	requireABudget503(t, fake, fake.Now(), server.send(t, token), "a projected token while the first request's key read is under way")
	admitted := server.send(t, token)
	fake.AwaitArmed(t, "the identity budget of the request the key read lands for", 1)
	fake.Set(start.Add(discoveryLatency + keysLatency))
	releaseKeys()
	if got := testwait.Receive(t, "the answer once the key read landed inside the request's budget", admitted); got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("a projected token once the slow key set was read, inside its budget: %+v; want 204", got)
	}
	if fetches := issuer.JWKSFetches(); fetches != 1 {
		t.Fatalf("the key set was read %d times by the time a request was admitted, want 1: every request joins the first one's read", fetches)
	}
	if got := testwait.Receive(t, "the answer to a projected token after the read landed", server.send(t, token)); got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("a projected token after the read landed: %+v; want 204 from the kept set, with no time passing", got)
	}
	if fetches := issuer.JWKSFetches(); fetches != 1 {
		t.Fatalf("the key set was read %d times, want 1: the read's set was kept", fetches)
	}
}

func TestANewKeyIDDuringASlowReadIsAnswered503(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	keyA := issuer.PublishKey(t, "rotation-key-a")
	verifier := oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience)
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("rotation", &logtest.Buffer{}), clock: fake})
	claims := issuer.Claims(listenerTestSubject, listenerTestAudience)
	if got := testwait.Receive(t, "the answer to a token signed by the cached key A", server.send(t, issuer.Mint(t, keyA, claims))); got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("a token signed by the cached key A: %+v; want 204", got)
	}
	keyB := issuer.PublishKey(t, "rotation-key-b")
	releaseKeys := issuer.HoldKeys(t)
	tokenB := issuer.Mint(t, keyB, claims)

	for _, which := range []string{"the first token signed by B", "a second token signed by B, the read still under way"} {
		arrival := fake.Now()
		answered := server.send(t, tokenB)
		awaitReads(t, which+": the read that would find B under way", issuer.JWKSFetches, 2)
		requireABudget503(t, fake, arrival, answered, which)
	}
	if fetches := issuer.JWKSFetches(); fetches != 2 {
		t.Fatalf("the key set was read %d times, want 2: the cached set's read and the one the first B token started, which the second joined", fetches)
	}
	releaseKeys()
	if got := testwait.Receive(t, "the answer to a token signed by B once the read is let go", server.send(t, tokenB)); got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("a token signed by B once the read that finds B is let go: %+v; want 204", got)
	}
}

func requireABudget503(t *testing.T, fake *clocktest.Fake, arrival time.Time, answered <-chan serverAnswer, what string) {
	t.Helper()
	end := arrival.Add(identityBudget)
	fake.AwaitArmed(t, what+": the identity budget its check arms as it arrives", 1)
	fake.Set(end.Add(-time.Nanosecond))
	select {
	case got := <-answered:
		t.Fatalf("%s: answered %+v before arrival + identityBudget (%s)", what, got, identityBudget)
	default:
	}
	if armed := fake.Armed(); len(armed) != 1 {
		t.Fatalf("%s: at arrival + identityBudget less 1 ns the fake holds %v pending, want the request's budget alone: its budget ended before identityBudget", what, armed)
	}
	fake.Set(end)
	if armed := fake.Armed(); len(armed) != 0 {
		t.Fatalf("%s: the fake reached arrival + identityBudget (%s) and the request still waits on %v: no 503 with Retry-After: 1 at identityBudget", what, identityBudget, armed)
	}
	got := testwait.Receive(t, what+": the answer once its identity budget ended", answered)
	if got.err != nil || got.status != http.StatusServiceUnavailable || got.retryAfter != "1" {
		t.Fatalf("%s: %+v at arrival + identityBudget; want 503 with Retry-After: 1, never a closed connection", what, got)
	}
}

func awaitReads(t *testing.T, what string, count func() int, n int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		reads := count()
		return fmt.Sprintf("%d reads, want %d", reads, n), reads >= n
	})
}

type serverAnswer struct {
	status     int
	retryAfter string
	err        error
}

type throughTheServer struct {
	server *http.Server
	url    string
}

func serveThroughTheServer(t *testing.T, auth listenerAPIAuth) *throughTheServer {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server := newHTTPServer(apiAuth(auth, next), 10*time.Second)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return &throughTheServer{server: server, url: "http://" + ln.Addr().String() + "/v1/sessions"}
}

func (s *throughTheServer) send(t *testing.T, bearer string) <-chan serverAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, s.url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	answered := make(chan serverAnswer, 1)
	go func() {
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			answered <- serverAnswer{err: err}
			return
		}
		_ = response.Body.Close()
		answered <- serverAnswer{status: response.StatusCode, retryAfter: response.Header.Get("Retry-After")}
	}()
	return answered
}

func silentIssuer(t *testing.T) (string, <-chan struct{}) {
	t.Helper()
	silent, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{})
	var once sync.Once
	var mu sync.Mutex
	var held []net.Conn
	go func() {
		for {
			conn, err := silent.Accept()
			if err != nil {
				return
			}
			mu.Lock()
			held = append(held, conn)
			mu.Unlock()
			once.Do(func() { close(accepted) })
		}
	}()
	t.Cleanup(func() {
		_ = silent.Close()
		mu.Lock()
		defer mu.Unlock()
		for _, conn := range held {
			_ = conn.Close()
		}
	})
	return "http://" + silent.Addr().String(), accepted
}

func unsignedToken(issuer, kid string) string {
	encode := base64.RawURLEncoding.EncodeToString
	header := `{"alg":"RS256","typ":"JWT"}`
	if kid != "" {
		header = fmt.Sprintf(`{"alg":"RS256","typ":"JWT","kid":%q}`, kid)
	}
	payload := fmt.Sprintf(`{"iss":%q,"aud":%q,"sub":"system:serviceaccount:example-ns:example-caller","email":%q,"email_verified":true,"exp":%d}`,
		issuer, listenerTestAudience, listenerGoogleAccount, time.Now().Add(time.Hour).Unix())
	return encode([]byte(header)) + "." + encode([]byte(payload)) + "." + encode([]byte("signature"))
}
