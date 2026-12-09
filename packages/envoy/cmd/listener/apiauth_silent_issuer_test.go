package main

import (
	"bytes"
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

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A client that half-closes its connection ends its own request's context, and can still read the
// answer. A token signed by a key the issuer has withdrawn, sent that way to a listener whose key set
// is Lifetime + MinRefresh old, is refused 401 as on an open connection: the cached set answers no
// caller that has gone. The route behind apiAuth reads no context, as /v1/sessions does, so only
// apiAuth stands between the token and the data. The key set's age and the identity budget run on
// one fake clock the test moves (oidc.Keys.Now, listenerAPIAuth.clock), and the issuer holds the
// read that would replace the set until the test ends, so only the caller's own end can answer it.
func TestAHalfClosedRequestGetsNoAnswerFromAnOldKeySet(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "key-a")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL())
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Unix(0, 0))
	keys.FetchTimeout = untilGiveUp(t)
	keys.Now = fake.Now
	verifier := oidc.DiscoveredVerifier(oidc.NewWithKeys(issuer.URL(), listenerTestAudience, keys))
	token := issuer.Mint(t, signing, issuer.Claims(listenerTestSubject, listenerTestAudience))
	sessions := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "the session list") })
	server := httptest.NewServer(apiAuth(listenerAPIAuth{verifier: verifier, logger: logging.NewWithWriter("half-close", &bytes.Buffer{}), clock: fake}, sessions))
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

// rawSessionsStatus sends GET /v1/sessions with bearer over a raw connection to addr, half-closing
// it after the request when halfClose is set, and answers the status of the answer it reads. The
// read gives up where the test's waits do (testwait.GiveUpAt).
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

// An issuer that accepts the connection and never answers holds a discovery attempt to its own
// bound, deployed at 10 s, as long as the listener's deployed write timeout. The fixture holds
// those bounds separately from the driven identity budget. A token of that issuer must still be
// answered 503 with Retry-After: 1: by the request that starts the attempt, and by
// one that joins an attempt already under way, on both identity branches. The request waits for
// discovery only until identityBudget after its check began (identityCheck): the budget it arms on
// the auth's fake clock as it arrives is what ends the wait, where the test moves the fake, and no
// answer comes before it. A listener that takes only Google identity tokens sends every JWT-shaped
// bearer to that branch.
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
				verifier := oidc.NewLazyVerifier(issuer, listenerTestAudience, oidc.WithDiscoveryBounds(heldToTheGiveUp(t)))
				fake := clocktest.New(time.Unix(0, 0))
				auth := listenerAPIAuth{token: "example-shared-token", logger: logging.NewWithWriter("silent-issuer", &bytes.Buffer{}), clock: fake}
				if branch == "a projected token" {
					auth.verifier = verifier
				} else {
					auth.google = &googleIdentities{audience: listenerTestAudience, verifier: verifier, accounts: []string{listenerGoogleAccount}}
				}
				server := serveThroughTheServer(t, auth)
				if joins {
					// The background read dials the issuer, which accepts and then says nothing:
					// once it has accepted, an attempt is under way for the request to join.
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

// An issuer whose discovery document answers at once and names a key set that accepts the
// connection and never answers: discovery succeeds, so the request waits for no discovery, and the
// key-set read is what would hold it, deployed at oidc.DefaultKeysFetchTimeout, as long as the
// deployed write deadline. The listener waits for the key set only within identityBudget (oidc.WithKeysDeadline),
// so the token is answered 503 with Retry-After: 1 at that budget on the auth's fake clock, never
// with a closed connection.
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
	verifier := oidc.NewLazyVerifier(issuer, listenerTestAudience, oidc.WithDiscoveryBounds(heldToTheGiveUp(t)))
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("silent-key-set", &bytes.Buffer{}), clock: fake})

	arrival := fake.Now()
	answered := server.send(t, unsignedToken(issuer, "example-key"))
	testwait.Receive(t, "the request's key-set read to dial the silent key set once discovery answered", keyRead)
	requireABudget503(t, fake, arrival, answered, "a projected token whose key set never answers")
}

// Discovery and the key read each finish inside their own bounds, 3 s and 7 s, but one after the
// other they reach the 10 s the server gives a route to write its answer: the request must not wait
// for both. Its check ends at identityBudget, which is under that write deadline, with the 503, and
// the key read it started carries on in the background: every later request joins that one read
// rather than starting its own, and the set it reads is kept, so once a request is admitted the
// next one is answered with no read of its own and no time passing. The issuer holds each answer
// until the test lets it go at its latency on the auth's fake clock. Detached network bounds
// use a separate held clock, so advancing identity budgets cannot end the shared key read.
func TestAProjectedTokenOfASlowIssuerIsAnsweredWithinTheWriteDeadline(t *testing.T) {
	t.Parallel()
	const discoveryLatency, keysLatency = 3 * time.Second, 7 * time.Second
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "slow-issuer-key")
	releaseDiscovery := issuer.HoldDiscovery(t)
	releaseKeys := issuer.HoldKeys(t)
	verifier := oidc.NewLazyVerifier(issuer.URL(), listenerTestAudience, oidc.WithDiscoveryBounds(heldToTheGiveUp(t)))
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("slow-issuer", &bytes.Buffer{}), clock: fake})
	write := server.deployedWriteTimeout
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

	// The key read the first request started is still under way. A request until it lands joins it,
	// cut at its own budget, or admitted when the read lands inside that budget, and none starts a
	// read of its own.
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

// During a key rotation: key A is cached, the issuer publishes key B, and its key set has become
// slow: the issuer holds every read until the test lets it go, past two budgets on the auth's fake
// clock. The first token signed by B opens the miss window and starts the read that would find B,
// and is answered 503 at identityBudget. A second B token while that read is still under way joins
// it, and is answered 503 at its own budget too, never the 401 of a signature no published key
// makes: no read has said whether B is published. Once the read lands, a B token is admitted.
func TestANewKeyIDDuringASlowReadIsAnswered503(t *testing.T) {
	t.Parallel()
	issuer := oidctest.New(t)
	keyA := issuer.PublishKey(t, "rotation-key-a")
	keys, err := oidc.NewKeys(testwait.Context(t), issuer.URL())
	if err != nil {
		t.Fatalf("oidc.NewKeys: %v", err)
	}
	keys.FetchTimeout = untilGiveUp(t)
	verifier := oidc.DiscoveredVerifier(oidc.NewWithKeys(issuer.URL(), listenerTestAudience, keys))
	fake := clocktest.New(time.Unix(0, 0))
	server := serveThroughTheServer(t, listenerAPIAuth{token: "example-shared-token", verifier: verifier, logger: logging.NewWithWriter("rotation", &bytes.Buffer{}), clock: fake})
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
	// The token below may arrive before the released read lands, and joins it then (oidc's
	// settleMiss), or after, when the landed set answers it: either way, 204.
	releaseKeys()
	if got := testwait.Receive(t, "the answer to a token signed by B once the read is let go", server.send(t, tokenB)); got.err != nil || got.status != http.StatusNoContent {
		t.Fatalf("a token signed by B once the read that finds B is let go: %+v; want 204", got)
	}
}

// requireABudget503 holds one request, sent with fake standing at arrival, to identityBudget armed
// on fake, the auth's clock: the request arms its budget as it arrives; at arrival +
// identityBudget less a nanosecond it is not answered and its budget is all that is pending; and
// once the fake reaches arrival + identityBudget the budget has ended and the answer is a 503 with
// Retry-After: 1. A budget armed later than that, or never ended, fails it naming the missing 503;
// one armed sooner fails it naming the early end. what names the request in a failure.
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

// awaitReads waits until count, a stand-in issuer's count of the reads it was asked for, reaches
// n: the read what names is under way.
func awaitReads(t *testing.T, what string, count func() int, n int) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		reads := count()
		return fmt.Sprintf("%d reads, want %d", reads, n), reads >= n
	})
}

// serverAnswer is what a request sent through the listener's server got: its status and
// Retry-After, or the error of a request that got no answer.
type serverAnswer struct {
	status     int
	retryAfter string
	err        error
}

// throughTheServer is the listener's real server (newHTTPServer) over apiAuth, with a route behind
// it that answers 204, on a loopback port of its own.
type throughTheServer struct {
	url                  string
	deployedWriteTimeout time.Duration
}

// serveThroughTheServer serves apiAuth with auth on the listener's real server until the test
// ends.
func serveThroughTheServer(t *testing.T, auth listenerAPIAuth) *throughTheServer {
	t.Helper()
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	server := newHTTPServer(apiAuth(auth, next), 10*time.Second)
	writeTimeout := server.WriteTimeout
	// The structural budget checks use the deployed value above. Live transport deadlines
	// wait to the shared give-up so scheduling cannot cut off a fake-clock-driven answer.
	server.ReadHeaderTimeout = untilGiveUp(t)
	server.ReadTimeout = untilGiveUp(t)
	server.WriteTimeout = untilGiveUp(t)
	server.IdleTimeout = untilGiveUp(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	go func() { _ = server.Serve(ln) }()
	t.Cleanup(func() { _ = server.Close() })
	return &throughTheServer{url: "http://" + ln.Addr().String() + "/v1/sessions", deployedWriteTimeout: writeTimeout}
}

// send sends GET /v1/sessions with bearer on a goroutine of its own, on the test's context
// (testwait.Context), and answers the channel its answer comes on.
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

// silentIssuer is the URL of a server that accepts every connection and never answers, held open
// until the test ends, and a channel that is closed once it has accepted its first connection.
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

// unsignedToken is a JWT-shaped token naming issuer, the listener's test audience, a subject and
// an hour's expiry, with kid in its header when kid is not empty, signed by nothing: enough to
// reach an identity branch, and to be classified there as a token the issuer could not be read
// for (oidc.ErrIssuerUnavailable) rather than refused for its claims. Its expiry is read on the
// machine's clock, the one the verifier checks exp on.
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
