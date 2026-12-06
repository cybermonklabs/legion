package cipher

//ci:reads packages/envoy/internal/cipher/api/testdata/unreadable-key-set-answers.json keySetOutage reads the broker's answer through an unreadable key set from ../../../envoy/internal/cipher/api/testdata for the RetryAfter tests' stand-ins

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// jwkThumbprint is the RFC 7638 thumbprint of the ECDSA JWK a JWS header embeds.
func jwkThumbprint(t *testing.T, header map[string]any) string {
	t.Helper()
	raw, err := json.Marshal(header["jwk"])
	if err != nil {
		t.Fatal(err)
	}
	var jwk jose.JSONWebKey
	if err := jwk.UnmarshalJSON(raw); err != nil {
		t.Fatal(err)
	}
	pub, ok := jwk.Key.(*ecdsa.PublicKey)
	if !ok {
		t.Fatalf("embedded JWK is %T, want an ECDSA public key", jwk.Key)
	}
	sum, err := (&jose.JSONWebKey{Key: pub}).Thumbprint(crypto.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(sum)
}

// fakeBroker is the broker's token-login and enrollment routes (its HTTP API reference:
// https://cybermonklabs.github.io/legion/broker/reference/api/) as a fake: it records every token login's
// token and request object and every enrollment-route request's headers and body, and answers
// exactly what the test configures. It never honors an Authorization header — none is ever sent.
type fakeBroker struct {
	t *testing.T

	mu           sync.Mutex
	logins       []tokenLogin
	refuseLogins []enrollAnswer // answered, in order, to the next logins instead of accepting them
	dropLogins   int            // this many next logins get their connection closed with no answer
	lifetime     time.Duration  // each accepted login's credential lives this long; an hour by default
	holdLogins   chan struct{}  // when set, every login waits for it to close before answering

	// enrollment-route behavior: answered in order, the last entry repeating once exhausted.
	enrollAnswers []enrollAnswer
	enrollSeq     int
	enrollReqs    []enrollRequest
	// outages, when set, answer the next enrollment-route requests, in order, ahead of
	// enrollAnswers: the broker's answer through a key set it cannot read (keySetOutage).
	outages []keySetAnswer
}

type tokenLogin struct {
	token      string
	iss        string
	identifier string
	service    string
	at         time.Time
}

type enrollAnswer struct {
	status int
	body   string
}

type enrollRequest struct {
	method        string
	path          string
	proof         string
	authorization string
	body          map[string]any
}

func newFakeBroker(t *testing.T) (*fakeBroker, *httptest.Server) {
	b := &fakeBroker{t: t, lifetime: time.Hour}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/launcher-credentials/token", b.handleTokenLogin)
	mux.HandleFunc("POST /v1/enrollments", b.handleEnrollmentRoute)
	mux.HandleFunc("DELETE /v1/enrollments/{id}", b.handleEnrollmentRoute)
	mux.HandleFunc("POST /v1/enrollments/carried", b.handleEnrollmentRoute)
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return b, server
}

func (b *fakeBroker) handleTokenLogin(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "" || r.Header.Get("Proof") != "" {
		b.t.Errorf("token login carried a credential header, want none: %v", r.Header)
	}
	var body struct {
		Token   string `json:"token"`
		Request string `json:"request"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		b.t.Errorf("token login body: %v", err)
		return
	}
	_, payload, err := decodeCompactJWSRaw(body.Request)
	if err != nil {
		b.t.Errorf("token login request object: %v", err)
		return
	}
	detail := firstDetail(payload)
	b.mu.Lock()
	b.logins = append(b.logins, tokenLogin{
		token: body.Token, iss: fmt.Sprint(payload["iss"]),
		identifier: fmt.Sprint(detail["identifier"]), service: fmt.Sprint(detail["service"]),
		at: time.Now(),
	})
	seq := len(b.logins)
	held := b.holdLogins
	drop := b.dropLogins > 0
	var refused *enrollAnswer
	if drop {
		b.dropLogins--
	} else if len(b.refuseLogins) > 0 {
		refused = &b.refuseLogins[0]
		b.refuseLogins = b.refuseLogins[1:]
	}
	lifetime := b.lifetime
	b.mu.Unlock()
	if drop {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			b.t.Errorf("hijack the token login's connection: %v", err)
			return
		}
		_ = conn.Close()
		return
	}
	if held != nil {
		select {
		case <-held:
		case <-r.Context().Done():
			return
		}
	}
	w.Header().Set("Content-Type", "application/json")
	if refused != nil {
		w.WriteHeader(refused.status)
		_, _ = io.WriteString(w, refused.body)
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"credential_id": "cred-1", "expires_at": time.Now().Add(lifetime).UTC().Format(time.RFC3339Nano),
		"seq": seq,
	})
}

func firstDetail(payload map[string]any) map[string]any {
	details, _ := payload["authorization_details"].([]any)
	if len(details) != 1 {
		return map[string]any{}
	}
	detail, _ := details[0].(map[string]any)
	return detail
}

func (b *fakeBroker) handleEnrollmentRoute(w http.ResponseWriter, r *http.Request) {
	req := enrollRequest{
		method: r.Method, path: r.URL.Path,
		proof: r.Header.Get("Proof"), authorization: r.Header.Get("Authorization"),
	}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &req.body); err != nil {
				b.t.Errorf("enrollment request body is not JSON: %v", err)
			}
		}
	}
	b.mu.Lock()
	b.enrollReqs = append(b.enrollReqs, req)
	if len(b.outages) > 0 {
		outage := b.outages[0]
		b.outages = b.outages[1:]
		b.mu.Unlock()
		outage.write(w)
		return
	}
	answer := enrollAnswer{status: http.StatusCreated, body: `{"enrollment_id":"enr-1","lease_expires_at":"2026-09-26T12:15:00Z"}`}
	if len(b.enrollAnswers) > 0 {
		idx := min(b.enrollSeq, len(b.enrollAnswers)-1)
		answer = b.enrollAnswers[idx]
		b.enrollSeq++
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(answer.status)
	_, _ = io.WriteString(w, answer.body)
}

func (b *fakeBroker) loginCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.logins)
}

func (b *fakeBroker) login(i int) tokenLogin {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.logins[i]
}

func (b *fakeBroker) lastEnrollRequest() enrollRequest {
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.enrollReqs) == 0 {
		return enrollRequest{}
	}
	return b.enrollReqs[len(b.enrollReqs)-1]
}

// enrollCount is how many enrollment-route requests the broker has received.
func (b *fakeBroker) enrollCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return len(b.enrollReqs)
}

// withLoginRetry sets the wait after a failed login, and the most it doubles to, for one test.
func withLoginRetry(t *testing.T, initial, most time.Duration) {
	t.Helper()
	oldInitial, oldMax := loginRetryInitial, loginRetryMax
	loginRetryInitial, loginRetryMax = initial, most
	t.Cleanup(func() { loginRetryInitial, loginRetryMax = oldInitial, oldMax })
}

// withUnansweredRetry sets the wait after a login the broker was not there to decide (no HTTP
// answer, or an outage: a 5xx, a 408 or a 429), and the most it doubles to, for one test.
func withUnansweredRetry(t *testing.T, initial, most time.Duration) {
	t.Helper()
	oldInitial, oldMax := unavailableRetryInitial, unavailableRetryMax
	unavailableRetryInitial, unavailableRetryMax = initial, most
	t.Cleanup(func() { unavailableRetryInitial, unavailableRetryMax = oldInitial, oldMax })
}

// tokenFile writes token to a fresh file, as the kubelet projects the daemon's ServiceAccount
// token, and returns its path.
func tokenFile(t *testing.T, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// eventually polls fn until it returns true or the deadline passes, failing the test otherwise.
// The deadline is a hang guard: every caller waits for a retry schedule measured in tens of
// milliseconds, and a loaded machine stretches an HTTP round trip far past that without the
// schedule being wrong. Five seconds was too near the work's own duration (INFRA-985); the
// callers whose claim is "well before a refusal's minute" still read below that minute.
func eventually(t *testing.T, fn func() bool, msg string) {
	t.Helper()
	if !testwait.Holds(30*time.Second, time.Millisecond, fn) {
		t.Fatalf("timed out waiting: %s", msg)
	}
}

// withCredential gives c an already-won credential directly, bypassing the login, for tests whose
// subject is Enroll/Revoke's request shape and error handling.
func withCredential(t *testing.T, c *Client, id string) {
	t.Helper()
	c.state.Store(&loginState{cred: &credential{key: mustTestKey(t), id: id, expires: time.Now().Add(time.Hour)}})
}

func newIssuedClient(t *testing.T) (*fakeBroker, *Client) {
	broker, server := newFakeBroker(t)
	c := &Client{URL: server.URL, HTTP: server.Client()}
	withCredential(t, c, "cred-1")
	return broker, c
}

var podEnrollment = PodEnrollment{
	PodUID:     "5f2c2d5e-8f9a-4a52-9f2f-0b4e1e3c9a11",
	Thumbprint: "NzbLsXh8uDCcd-6MNwXF4W_7noWXFZAfHkxZsRGC9Xs", PodToken: "eyJhbGciOiJSUzI1NiJ9.e30.sig", Session: "ses_implementer",
}

// lockedLog is a log a test reads while the login loop writes it.
type lockedLog = testlog.Buffer

// keySetAnswersFile is the secrets broker's own answers to a token check that reached no verdict
// because the key set of the token's issuer could not be read, from this package's directory,
// where go test runs its tests: envoy's internal/cipher/api writes it from the broker's real HTTP
// server (TestTheUnreadableKeySetAnswersAreTheFixture), and fails in every other run where that
// server answers otherwise.
const keySetAnswersFile = "../../../envoy/internal/cipher/api/testdata/unreadable-key-set-answers.json"

// keySetAnswer is one answer of that file as a stand-in replays it: the request that drew it, its
// status, its Retry-After and Content-Type headers, and its body.
type keySetAnswer struct {
	Request     string          `json:"request"`
	Status      int             `json:"status"`
	RetryAfter  string          `json:"retry_after"`
	ContentType string          `json:"content_type"`
	Body        json.RawMessage `json:"body"`
}

// keySetOutage is a JSON route's answer through a key set that cannot be read, the shape every
// route this client calls answers in (the file's json_route): 503,
// {"code":"ISSUER_UNAVAILABLE","error":...} and Retry-After 5, the default spacing of a failing
// key set's reads, which a row about another wait replaces (asking). A stand-in replays it rather
// than a body written here, so the client reads what the broker sends. Its body is the file's
// with the white space between its JSON tokens taken out, as the broker writes it.
func keySetOutage(t *testing.T) keySetAnswer {
	t.Helper()
	raw, err := os.ReadFile(keySetAnswersFile)
	if err != nil {
		t.Fatalf("read the broker's answers through an unreadable key set: %v", err)
	}
	var answers struct {
		JSONRoute keySetAnswer `json:"json_route"`
	}
	if err := json.Unmarshal(raw, &answers); err != nil {
		t.Fatalf("decode %s: %v", keySetAnswersFile, err)
	}
	answer := answers.JSONRoute
	var body bytes.Buffer
	if err := json.Compact(&body, answer.Body); err != nil {
		t.Fatalf("%s's json_route holds no JSON body: %v", keySetAnswersFile, err)
	}
	answer.Body = body.Bytes()
	if answer.Status != http.StatusServiceUnavailable || answer.RetryAfter != "5" {
		t.Fatalf("the broker's JSON route answer through an unreadable key set is %d with Retry-After %q; these rows read it as 503 asking for 5 s", answer.Status, answer.RetryAfter)
	}
	return answer
}

// asking is a asking for a wait of seconds in place of its own; "" asks for none.
func (a keySetAnswer) asking(seconds string) keySetAnswer {
	a.RetryAfter = seconds
	return a
}

// write answers w with a as the broker sent it: its Content-Type, its Retry-After where it names
// one, its status and its body.
func (a keySetAnswer) write(w http.ResponseWriter) {
	w.Header().Set("Content-Type", a.ContentType)
	if a.RetryAfter != "" {
		w.Header().Set("Retry-After", a.RetryAfter)
	}
	w.WriteHeader(a.Status)
	_, _ = w.Write(a.Body)
}

// outageStart is when the client's fake clock starts in each test of a 503's Retry-After.
var outageStart = time.Date(2026, 11, 28, 4, 0, 0, 0, time.UTC)

// isKeySetOutage reports whether err is the broker's 503 ISSUER_UNAVAILABLE (keySetOutage) as the
// client answers it, and no refusal a retry cannot change.
func isKeySetOutage(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Status == http.StatusServiceUnavailable && api.Code == "ISSUER_UNAVAILABLE" && !IsPermanent(err)
}

// TestLoginPostsTheTokenAndAKeyItThenSignsWith pins the token login: Login reads the token file and
// posts its token beside a request object naming legion-daemon, signed by a fresh key, to
// /v1/launcher-credentials/token, and answers the expiry it won; once it succeeds Enroll
// authenticates with a launcher proof — never Authorization — and enrolling before any login fails
// closed with NO_MACHINE_CREDENTIAL.
func TestLoginPostsTheTokenAndAKeyItThenSignsWith(t *testing.T) {
	broker, server := newFakeBroker(t)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "the-daemon's-token")}
	if _, err := c.Enroll(context.Background(), podEnrollment); !isNoCredential(err, "no token login yet") {
		t.Fatalf("Enroll before any login = %v, want NO_MACHINE_CREDENTIAL naming no login yet", err)
	}
	if got := c.LoginStatus().State; got != "none" {
		t.Fatalf("LoginStatus before any login = %q, want none", got)
	}
	expires, err := c.Login(context.Background())
	if err != nil {
		t.Fatalf("Login: %v", err)
	}
	if until := time.Until(expires); until < 59*time.Minute || until > time.Hour {
		t.Fatalf("Login answered an expiry %v away, want the broker's hour", until)
	}
	if got := broker.login(0); got.token != "the-daemon's-token" || got.identifier != launcherService || got.service != launcherService || got.iss == "" {
		t.Fatalf("token login = %+v, want the file's token, identifier and service %s, and the key's thumbprint as iss", got, launcherService)
	}
	if got := c.LoginStatus().State; got != "issued" {
		t.Fatalf("LoginStatus after the login = %q, want issued", got)
	}
	if _, err := c.Enroll(context.Background(), podEnrollment); err != nil {
		t.Fatalf("Enroll after the login: %v", err)
	}
	req := broker.lastEnrollRequest()
	if req.authorization != "" || req.proof == "" {
		t.Fatalf("enrollment carried Authorization %q and Proof %q, want only a proof", req.authorization, req.proof)
	}
	header, payload, err := decodeCompactJWSRaw(req.proof)
	if err != nil {
		t.Fatal(err)
	}
	if payload["lid"] != "cred-1" || header["jwk"] == nil {
		t.Fatalf("proof header %v payload %v, want lid cred-1 and the key's JWK", header, payload)
	}
	if jwkThumbprint(t, header) != broker.login(0).iss {
		t.Fatal("the proof's key is not the key the login posted")
	}
}

// TestEachLoginReadsTheCurrentTokenAndProvesTheSameKey: a renewal presents the token the file now
// holds, as the kubelet rotates it, and proves the key the credential is already bound to, so the
// broker never moves it to another key; only once the broker has refused the credential does the
// next login bring a new key.
func TestEachLoginReadsTheCurrentTokenAndProvesTheSameKey(t *testing.T) {
	broker, server := newFakeBroker(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusUnauthorized, body: `{"code":"LAUNCHER_INVALID","error":"refused"}`}}
	path := tokenFile(t, "token-1")
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: path}
	if _, err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("token-2"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	first, second := broker.login(0), broker.login(1)
	if first.token != "token-1" || second.token != "token-2" || first.iss != second.iss {
		t.Fatalf("logins = %+v then %+v, want each token as the file held it, under one key", first, second)
	}
	if _, err := c.Enroll(context.Background(), podEnrollment); !isNoCredential(err, "refused") {
		t.Fatalf("Enroll the broker refuses = %v, want NO_MACHINE_CREDENTIAL", err)
	}
	if _, err := c.Login(context.Background()); err != nil {
		t.Fatal(err)
	}
	if third := broker.login(2); third.iss == first.iss {
		t.Fatal("the login after the broker refused the credential proved the refused key, want a new one")
	}
}

// TestALoginTheBrokerRefusesIsFailedAndAsksNoOne: a refused login (another ServiceAccount, an
// expired token) or one whose token file is missing records the login failed and keeps no
// credential; nothing in it names a code for anyone.
func TestALoginTheBrokerRefusesIsFailedAndAsksNoOne(t *testing.T) {
	broker, server := newFakeBroker(t)
	broker.refuseLogins = []enrollAnswer{
		{http.StatusForbidden, `{"code":"ACCOUNT_NOT_LISTED","error":"this ServiceAccount does not log in as this service"}`},
		{http.StatusUnauthorized, `{"code":"TOKEN_EXPIRED","error":"the ServiceAccount token has expired"}`},
	}
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token")}
	for i, code := range []string{"ACCOUNT_NOT_LISTED", "TOKEN_EXPIRED"} {
		_, err := c.Login(context.Background())
		var api *APIError
		if !errors.As(err, &api) || api.Code != code {
			t.Fatalf("login %d = %v, want the broker's %s", i, err, code)
		}
		if got := c.LoginStatus().State; got != "failed" || c.snapshot().cred != nil {
			t.Fatalf("after login %d: state %q, credential %v; want failed and none", i, got, c.snapshot().cred != nil)
		}
		if _, err := c.Enroll(context.Background(), podEnrollment); !isNoCredential(err, code) {
			t.Fatalf("Enroll after login %d = %v, want NO_MACHINE_CREDENTIAL naming %s", i, err, code)
		}
	}
	// The path a made-up token pasted where it goes would be: the refusal names why, never the path.
	const pasted = "madeUpServiceAccountToken0123456789"
	missing := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: filepath.Join(t.TempDir(), pasted)}
	if _, err := missing.Login(context.Background()); err == nil || !strings.Contains(err.Error(), "read the ServiceAccount token: its file cannot be read: it does not exist") ||
		strings.Contains(err.Error(), pasted[:10]) {
		t.Fatalf("a login with no token file = %v, want a failure naming why and not the path", err)
	}
	if got := broker.loginCount(); got != 2 {
		t.Fatalf("the broker saw %d logins, want the two refused ones and none from a missing token", got)
	}
}

// TestALoginRefusedForGoodTellsNobody: a token login the broker refuses for good stops nothing,
// since the login loop (keepLoggedIn) logs in again on its schedule for as long as the daemon
// runs, so the client's teller hears of no refusal however often a login meets one.
func TestALoginRefusedForGoodTellsNobody(t *testing.T) {
	broker, server := newFakeBroker(t)
	refused := enrollAnswer{http.StatusForbidden, `{"code":"ACCOUNT_NOT_LISTED","error":"this ServiceAccount does not log in as this service"}`}
	broker.refuseLogins = []enrollAnswer{refused, refused}
	var told []*fault.Error
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"),
		TellRefusal: func(_ context.Context, refusal *fault.Error) { told = append(told, refusal) }}
	for i := range 2 {
		_, err := c.Login(context.Background())
		var api *APIError
		if !errors.As(err, &api) || api.Code != "ACCOUNT_NOT_LISTED" || !api.Permanent() {
			t.Fatalf("login %d = %v, want the broker's permanent ACCOUNT_NOT_LISTED", i, err)
		}
	}
	if got := broker.loginCount(); got != 2 {
		t.Fatalf("the broker saw %d logins, want the two refused ones", got)
	}
	if len(told) != 0 {
		t.Fatalf("the refused logins were told %d times (%v), want none: the login loop logs in again", len(told), told)
	}
}

// TestALoginAnswerWithNoExpiryNamesNoCredential: a 200 whose body lacks expires_at is a failed
// login, and its error never repeats the body, which carries the credential's id.
func TestALoginAnswerWithNoExpiryNamesNoCredential(t *testing.T) {
	broker, server := newFakeBroker(t)
	broker.refuseLogins = []enrollAnswer{{http.StatusOK, `{"credential_id":"secret-credential-id"}`}}
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token")}
	_, err := c.Login(context.Background())
	if err == nil || strings.Contains(err.Error(), "secret-credential-id") {
		t.Fatalf("Login = %v, want a failure that does not name the credential", err)
	}
	if _, err := c.Enroll(context.Background(), podEnrollment); err == nil || strings.Contains(err.Error(), "secret-credential-id") {
		t.Fatalf("Enroll = %v, want NO_MACHINE_CREDENTIAL that does not name the credential", err)
	}
}

// TestARefusedRenewalLeavesTheHeldCredentialIssued: a renewal the broker refuses while the
// credential it would replace has not expired leaves that credential working: the state stays
// issued and pods still enroll under it until it expires, after which the state reads failed. The
// renewal is answered 429, an outage, so the test holds the short schedule at a minute too, and
// the next login comes after the expiry it reads.
func TestARefusedRenewalLeavesTheHeldCredentialIssued(t *testing.T) {
	withLoginRetry(t, time.Minute, time.Minute)
	withUnansweredRetry(t, time.Minute, time.Minute)
	broker, server := newFakeBroker(t)
	broker.lifetime = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	broker.mu.Lock()
	broker.refuseLogins = []enrollAnswer{{http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`}}
	broker.mu.Unlock()
	eventually(t, func() bool { return broker.loginCount() == 2 }, "the renewal to reach the broker")
	eventually(t, func() bool { return c.snapshot().failure != "" }, "the refused renewal to be recorded")
	if got := c.LoginStatus().State; got != "issued" {
		t.Fatalf("state after a refused renewal under a live credential = %q, want issued", got)
	}
	if _, err := c.Enroll(ctx, podEnrollment); err != nil {
		t.Fatalf("Enroll under the still-live credential: %v", err)
	}
	eventually(t, func() bool { return c.LoginStatus().State == "failed" }, "the credential to expire")
	if _, err := c.Enroll(ctx, podEnrollment); !isNoCredential(err, "RATE_LIMITED") {
		t.Fatalf("Enroll once the credential expired = %v, want NO_MACHINE_CREDENTIAL naming the refusal", err)
	}
}

// TestRefusedRenewalsKeepTheirWaitPastTheCredentialsExpiry: renewals the broker keeps refusing are
// retried after the wait their schedule names, before the held credential expires and after it,
// never in a loop that waits for nothing: two seconds of a broker that answers every renewal 429
// at once see a handful of logins, not thousands. A 429 is an outage, so it takes the short
// schedule, which this test sets.
func TestRefusedRenewalsKeepTheirWaitPastTheCredentialsExpiry(t *testing.T) {
	withUnansweredRetry(t, 200*time.Millisecond, 400*time.Millisecond)
	broker, server := newFakeBroker(t)
	broker.lifetime = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	refusals := make([]enrollAnswer, 10000)
	for i := range refusals {
		refusals[i] = enrollAnswer{http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`}
	}
	broker.mu.Lock()
	broker.refuseLogins = refusals
	broker.mu.Unlock()
	time.Sleep(2500 * time.Millisecond)
	if n := broker.loginCount(); n > 12 {
		t.Fatalf("%d logins in 2.5 s of refused renewals, want at most 12: a renewal waits 200 ms doubling to 400 ms after each refusal", n)
	}
	if got := c.LoginStatus().State; got != "failed" {
		t.Fatalf("state after the credential expired under refused renewals = %q, want failed", got)
	}
}

// TestARefusedProofLogsInAgain: when the broker refuses the held credential (401
// LAUNCHER_INVALID, as after its account left BROKER_SERVICE_LOGINS and returned), the call answers
// NO_MACHINE_CREDENTIAL and the login loop logs in again at once with the current token, after
// which the next enrollment succeeds — no person asked, no restart.
func TestARefusedProofLogsInAgain(t *testing.T) {
	broker, server := newFakeBroker(t)
	broker.enrollAnswers = []enrollAnswer{
		{status: http.StatusUnauthorized, body: `{"code":"LAUNCHER_INVALID","error":"refused"}`},
		{status: http.StatusCreated, body: `{"enrollment_id":"enr-2","lease_expires_at":"2026-09-26T12:15:00Z"}`},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Enroll(ctx, podEnrollment); !isNoCredential(err, "refused") {
		t.Fatalf("Enroll refused by the broker = %v, want NO_MACHINE_CREDENTIAL", err)
	}
	eventually(t, func() bool { return broker.loginCount() == 2 && c.snapshot().cred != nil }, "the login loop to log in again")
	if got, err := c.Enroll(ctx, podEnrollment); err != nil || got.ID != "enr-2" {
		t.Fatalf("Enroll after logging in again = %+v, %v; want enr-2", got, err)
	}
}

// TestTheLoginLoopRenewsHalfwayToExpiry: with credentials that live 200 ms, the loop logs in again
// before each expires, so a second later the daemon has logged in several times and still holds a
// live credential.
func TestTheLoginLoopRenewsHalfwayToExpiry(t *testing.T) {
	broker, server := newFakeBroker(t)
	broker.lifetime = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logged := &lockedLog{}
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(logged, nil))}
	if err := c.Start(ctx); err != nil {
		t.Fatal(err)
	}
	time.Sleep(time.Second)
	if n := broker.loginCount(); n < 5 {
		t.Fatalf("%d logins in a second of 200 ms credentials, want at least five", n)
	}
	if cred := c.snapshot().cred; cred == nil || !cred.expires.After(time.Now()) {
		t.Fatal("no live credential after renewals, want one")
	}
	if got := strings.Count(logged.String(), "logged in with the daemon's ServiceAccount token"); got != broker.loginCount() && got != broker.loginCount()-1 {
		t.Fatalf("log = %s, want each login logged once", logged.String())
	}
}

// TestAFailedLoginIsRetriedAfterItsWait: a login the broker refuses is logged and retried by the
// loop once the wait its schedule names has passed, and the first one that succeeds gives the
// client its credential. A 429 is an outage, so it takes the short schedule, which this test sets.
func TestAFailedLoginIsRetriedAfterItsWait(t *testing.T) {
	withUnansweredRetry(t, 50*time.Millisecond, 100*time.Millisecond)
	broker, server := newFakeBroker(t)
	broker.refuseLogins = []enrollAnswer{
		{http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`},
		{http.StatusTooManyRequests, `{"code":"RATE_LIMITED","error":"slow down"}`},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	logged := &lockedLog{}
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(logged, nil))}
	if err := c.Start(ctx); err == nil {
		t.Fatal("the first login succeeded, want the refusal")
	}
	eventually(t, func() bool { return c.LoginStatus().State == "issued" }, "a retried login to succeed")
	if n := broker.loginCount(); n != 3 {
		t.Fatalf("%d logins, want the two refused and the third that succeeded", n)
	}
	if got := strings.Count(logged.String(), "the token login failed"); got != 2 {
		t.Fatalf("log = %s, want each refused login logged once", logged.String())
	}
}

// TestTokenLoginRetriesQuicklyWhileTheBrokerDoesNotAnswer: logins the broker closes the connection
// on without an answer, as while it is down, are retried on the short schedule, not the long one
// a refusal waits: with a minute's wait after a refusal, the daemon still logs in within seconds
// once the broker answers again, after several unanswered attempts.
func TestTokenLoginRetriesQuicklyWhileTheBrokerDoesNotAnswer(t *testing.T) {
	withLoginRetry(t, time.Minute, time.Minute)
	withUnansweredRetry(t, 20*time.Millisecond, 100*time.Millisecond)
	broker, server := newFakeBroker(t)
	broker.dropLogins = 4
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := c.Start(ctx)
	var unavailable *brokerUnavailableError
	if !errors.As(err, &unavailable) {
		t.Fatalf("the first login = %v, want it unanswered", err)
	}
	eventually(t, func() bool { return c.LoginStatus().State == "issued" }, "a login to succeed once the broker answers, well before a refusal's minute")
	if n := broker.loginCount(); n < 5 {
		t.Fatalf("%d logins, want the four unanswered and the one that succeeded", n)
	}
}

// TestTokenLoginRetriesSlowlyWhenTheBrokerRefuses: a login the broker answers with a refusal waits
// the long schedule's first wait before the next attempt, not the short one an unanswered login
// waits, and is then retried.
func TestTokenLoginRetriesSlowlyWhenTheBrokerRefuses(t *testing.T) {
	withLoginRetry(t, 300*time.Millisecond, 300*time.Millisecond)
	withUnansweredRetry(t, 10*time.Millisecond, 10*time.Millisecond)
	broker, server := newFakeBroker(t)
	broker.refuseLogins = []enrollAnswer{{http.StatusUnauthorized, `{"code":"TOKEN_EXPIRED","error":"the token has expired"}`}}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := c.Start(ctx)
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusUnauthorized {
		t.Fatalf("the first login = %v, want the broker's 401", err)
	}
	eventually(t, func() bool { return c.LoginStatus().State == "issued" }, "the refused login to be retried")
	if gap := broker.login(1).at.Sub(broker.login(0).at); gap < 300*time.Millisecond {
		t.Fatalf("the retry came %v after the refusal, want the long schedule's 300 ms wait at least", gap)
	}
}

// TestTokenLoginRetriesQuicklyWhileTheFrontDoorAnswersForADownBroker: the daemon reaches the
// broker through an HTTPS front door, a reverse proxy (Tailscale serve, whose proxy is a plain
// httputil.ReverseProxy with no error handler), so while no broker serves, every login is
// answered 502 Bad Gateway by the front door, not left unanswered. The broker decided nothing, so
// those logins are retried on the short schedule too: with a minute's wait after a refusal, the
// daemon logs in within seconds once a broker serves behind the front door again.
func TestTokenLoginRetriesQuicklyWhileTheFrontDoorAnswersForADownBroker(t *testing.T) {
	withLoginRetry(t, time.Minute, time.Minute)
	withUnansweredRetry(t, 20*time.Millisecond, 100*time.Millisecond)
	broker, server := newFakeBroker(t)
	// The down broker is a listener this test owns that accepts each connection and closes it at
	// once: the proxy reads EOF and answers 502, exactly as the front door answers while no broker
	// serves. A port bound and released instead - which this row used - leaves the test depending
	// on the OS not giving that ephemeral port to anything else (INFRA-985).
	down, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = down.Close() })
	go func() {
		for {
			conn, err := down.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	downAddr := down.Addr().String()
	brokerURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	var serving atomic.Bool
	proxy := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) {
			if serving.Load() {
				r.SetURL(brokerURL)
			} else {
				r.SetURL(&url.URL{Scheme: "http", Host: downAddr})
			}
		},
		ErrorLog: log.New(io.Discard, "", 0),
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: front.URL, HTTP: front.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err = c.Start(ctx)
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusBadGateway {
		t.Fatalf("the first login = %v, want the front door's 502", err)
	}
	// A broker serves again, from the test and after the 502 it asserted. Keyed to a count of the
	// front door's requests instead, the flip lands wherever the retries and any future
	// non-login request happen to put it.
	serving.Store(true)
	eventually(t, func() bool { return c.LoginStatus().State == "issued" }, "a login to succeed once a broker serves behind the front door, well before a refusal's minute")
	if n := broker.loginCount(); n != 1 {
		t.Fatalf("the broker read %d logins, want the one that succeeded", n)
	}
}

// TestTokenLoginRetriesQuicklyWhileTheBrokerCannotReachItsDatabase: while the broker's database
// is away, the broker answers a token login 500 INTERNAL ("token login failed"), which is not a
// decision about the daemon's token, so those logins are retried on the short schedule too: with
// a minute's wait after a refusal, the daemon logs in within seconds once the database is back.
func TestTokenLoginRetriesQuicklyWhileTheBrokerCannotReachItsDatabase(t *testing.T) {
	withLoginRetry(t, time.Minute, time.Minute)
	withUnansweredRetry(t, 20*time.Millisecond, 100*time.Millisecond)
	broker, server := newFakeBroker(t)
	down := enrollAnswer{http.StatusInternalServerError, `{"code":"INTERNAL","error":"token login failed"}`}
	broker.refuseLogins = []enrollAnswer{down, down, down}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	err := c.Start(ctx)
	var api *APIError
	if !errors.As(err, &api) || api.Status != http.StatusInternalServerError {
		t.Fatalf("the first login = %v, want the broker's 500", err)
	}
	eventually(t, func() bool { return c.LoginStatus().State == "issued" }, "a login to succeed once the broker's database is back, well before a refusal's minute")
	if n := broker.loginCount(); n != 4 {
		t.Fatalf("%d logins, want the three the broker could not answer and the one that succeeded", n)
	}
}

// TestAProofDuringALoginPOSTReturnsWithinItsDeadline: an Enroll or a Revoke runs under its claim's
// machine lock with the RPC deadline, so it never waits for a login the broker is slow to answer:
// while a renewal's POST hangs, an enrollment under the held credential succeeds, and one the broker
// refuses 401 answers NO_MACHINE_CREDENTIAL, both well within their deadline.
func TestAProofDuringALoginPOSTReturnsWithinItsDeadline(t *testing.T) {
	broker, server := newFakeBroker(t)
	release := make(chan struct{})
	broker.holdLogins = release
	broker.enrollAnswers = []enrollAnswer{
		{status: http.StatusCreated, body: `{"enrollment_id":"enr-1","lease_expires_at":"2026-09-26T12:15:00Z"}`},
		{status: http.StatusUnauthorized, body: `{"code":"LAUNCHER_INVALID","error":"refused"}`},
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	c := &Client{URL: server.URL, HTTP: server.Client(), TokenFile: tokenFile(t, "token"), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	withCredential(t, c, "cred-0")
	started := make(chan error, 1)
	go func() { started <- c.Start(ctx) }()
	eventually(t, func() bool { return broker.loginCount() == 1 }, "the renewal to reach the broker")
	for i, want := range []string{"", "NO_MACHINE_CREDENTIAL"} {
		rpc, rpcCancel := context.WithTimeout(ctx, 500*time.Millisecond)
		_, err := c.Enroll(rpc, podEnrollment)
		rpcCancel()
		switch {
		case want == "" && err != nil:
			t.Fatalf("Enroll %d during the renewal's POST = %v, want it enrolled under the held credential", i, err)
		case want != "" && !isNoCredential(err, "refused"):
			t.Fatalf("Enroll %d during the renewal's POST = %v, want %s, not its deadline", i, err, want)
		}
	}
	close(release)
	if err := <-started; err != nil {
		t.Fatal(err)
	}
}

// isNoCredential reports whether err is the client's NO_MACHINE_CREDENTIAL, its message naming why.
func isNoCredential(err error, why string) bool {
	var api *APIError
	return errors.As(err, &api) && api.Status == 0 && api.Code == "NO_MACHINE_CREDENTIAL" && strings.Contains(api.Message, why) && !IsPermanent(err)
}

func TestEnrollSendsTheContractBodyAndReadsACreatedEnrollment(t *testing.T) {
	broker, c := newIssuedClient(t)
	got, err := c.Enroll(context.Background(), podEnrollment)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != "enr-1" || !got.LeaseExpires.Equal(time.Date(2026, 9, 26, 12, 15, 0, 0, time.UTC)) {
		t.Fatalf("enrollment = %+v", got)
	}
	req := broker.lastEnrollRequest()
	if req.method != http.MethodPost || req.path != "/v1/enrollments" {
		t.Fatalf("request %s %s", req.method, req.path)
	}
	if req.authorization != "" {
		t.Fatalf("request carried Authorization %q, want none", req.authorization)
	}
	if req.proof == "" {
		t.Fatalf("request carried no Proof header")
	}
	want := map[string]any{
		"kind": "pod", "runtime_id": podEnrollment.PodUID, "operator": nil,
		"thumbprint": podEnrollment.Thumbprint, "session_id": "ses_implementer", "pod_token": podEnrollment.PodToken,
	}
	if gotJSON, wantJSON := mustJSON(t, req.body), mustJSON(t, want); gotJSON != wantJSON {
		t.Fatalf("body\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

func TestEnrollWithoutASessionSendsNull(t *testing.T) {
	broker, c := newIssuedClient(t)
	e := podEnrollment
	e.Session = ""
	if _, err := c.Enroll(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	req := broker.lastEnrollRequest()
	if v, present := req.body["session_id"]; !present || v != nil {
		t.Fatalf("session_id = %v (present %t), want an explicit null", v, present)
	}
}

// plannerClaim is a role claim token as the daemon spells it (claim.NewToken).
const plannerClaim = "legion-acme-acme-12-planner"

// TestEnrollSendsTheClaim: the claim the process runs for goes to the broker as `claim`, beside
// every field the contract already carried, so the broker files the pod's requests under it.
func TestEnrollSendsTheClaim(t *testing.T) {
	broker, c := newIssuedClient(t)
	e := podEnrollment
	e.Claim = plannerClaim
	if _, err := c.Enroll(context.Background(), e); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"kind": "pod", "runtime_id": podEnrollment.PodUID, "operator": nil, "thumbprint": podEnrollment.Thumbprint,
		"session_id": "ses_implementer", "pod_token": podEnrollment.PodToken, "claim": plannerClaim,
	}
	if gotJSON, wantJSON := mustJSON(t, broker.lastEnrollRequest().body), mustJSON(t, want); gotJSON != wantJSON {
		t.Fatalf("body\n got %s\nwant %s", gotJSON, wantJSON)
	}
}

// olderEnrollmentBody is POST /v1/enrollments's body as a broker from before the claim declares
// it: the fields that broker reads, and no other.
type olderEnrollmentBody struct {
	Kind       string  `json:"kind"`
	RuntimeID  string  `json:"runtime_id"`
	Slot       string  `json:"slot"`
	Operator   *string `json:"operator"`
	Thumbprint string  `json:"thumbprint"`
	SessionID  *string `json:"session_id"`
	PodToken   *string `json:"pod_token"`
}

// newOlderBroker is POST /v1/enrollments as a broker from before the claim answers it: it reads
// the body as that broker's readJSON does, refusing a field it does not declare with
// 400 INVALID_ENROLLMENT and the decoder's own words, and records every body it was sent.
func newOlderBroker(t *testing.T) (*Client, func() []map[string]any) {
	t.Helper()
	var mu sync.Mutex
	var bodies []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var sent map[string]any
		if err := json.Unmarshal(raw, &sent); err != nil {
			t.Errorf("enrollment body is not JSON: %v", err)
		}
		mu.Lock()
		bodies = append(bodies, sent)
		mu.Unlock()
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		w.Header().Set("Content-Type", "application/json")
		if err := decoder.Decode(&olderEnrollmentBody{}); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{"code": "INVALID_ENROLLMENT", "error": "body must be one valid JSON object: " + err.Error()})
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"enrollment_id":"enr-older","lease_expires_at":"2026-09-26T12:15:00Z"}`)
	}))
	t.Cleanup(server.Close)
	c := &Client{URL: server.URL, HTTP: server.Client()}
	withCredential(t, c, "cred-1")
	return c, func() []map[string]any {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(bodies)
	}
}

// TestEnrollRetriesWithoutTheNewFieldsOnAnOlderBroker: a broker from before the claim refuses
// the field as unknown, and the daemon reads a 4xx as permanent and drops the pod's identity, so
// one refusal of that shape is retried once without the fields that broker cannot read, and the
// enrollment it answers is the pod's. Every other 400 is one call and the permanent refusal it was:
// another code, an INVALID_ENROLLMENT that names no unknown field, one met by a body that carried
// no new field to leave out, and the retry's own refusal.
func TestEnrollRetriesWithoutTheNewFieldsOnAnOlderBroker(t *testing.T) {
	claimed := podEnrollment
	claimed.Claim = plannerClaim
	t.Run("an older broker enrols the pod without its claim", func(t *testing.T) {
		c, sent := newOlderBroker(t)
		got, err := c.Enroll(context.Background(), claimed)
		if err != nil || got.ID != "enr-older" {
			t.Fatalf("Enroll against an older broker = %+v, %v; want its enrollment enr-older", got, err)
		}
		bodies := sent()
		if len(bodies) != 2 {
			t.Fatalf("the older broker was sent %d bodies, want two: the body, then the body without the claim", len(bodies))
		}
		if bodies[0]["claim"] != plannerClaim {
			t.Fatalf("the first body = %v, want it to state the claim", bodies[0])
		}
		withoutClaim := maps.Clone(bodies[0])
		delete(withoutClaim, "claim")
		if gotJSON, wantJSON := mustJSON(t, bodies[1]), mustJSON(t, withoutClaim); gotJSON != wantJSON {
			t.Fatalf("the retry's body\n got %s\nwant the first body without the claim %s", gotJSON, wantJSON)
		}
	})
	unknownField := `{"code":"INVALID_ENROLLMENT","error":"body must be one valid JSON object: json: unknown field \"claim\""}`
	for _, c := range []struct {
		name    string
		in      PodEnrollment
		answers []enrollAnswer
		calls   int
		code    string
	}{
		{"another code", claimed, []enrollAnswer{{http.StatusBadRequest, `{"code":"INVALID_CLAIM","error":"a claim is only for a pod a launcher enrols"}`}}, 1, "INVALID_CLAIM"},
		{"an INVALID_ENROLLMENT naming no unknown field", claimed, []enrollAnswer{{http.StatusBadRequest, `{"code":"INVALID_ENROLLMENT","error":"body must be one valid JSON object: unexpected EOF"}`}}, 1, "INVALID_ENROLLMENT"},
		{"a body that states no claim", podEnrollment, []enrollAnswer{{http.StatusBadRequest, unknownField}}, 1, "INVALID_ENROLLMENT"},
		{"the retry refused as well", claimed, []enrollAnswer{{http.StatusBadRequest, unknownField}, {http.StatusBadRequest, unknownField}}, 2, "INVALID_ENROLLMENT"},
	} {
		t.Run(c.name, func(t *testing.T) {
			broker, client := newIssuedClient(t)
			broker.enrollAnswers = c.answers
			_, err := client.Enroll(context.Background(), c.in)
			var api *APIError
			if !errors.As(err, &api) || api.Status != http.StatusBadRequest || api.Code != c.code || !IsPermanent(err) {
				t.Fatalf("Enroll = %v, want the permanent 400 %s", err, c.code)
			}
			broker.mu.Lock()
			calls := len(broker.enrollReqs)
			broker.mu.Unlock()
			if calls != c.calls {
				t.Fatalf("the broker was called %d times, want %d", calls, c.calls)
			}
		})
	}
}

func TestEnrollTreatsAnExistingEnrollmentAsTheSame(t *testing.T) {
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusOK, body: `{"enrollment_id":"enr-existing","lease_expires_at":"2026-09-26T12:15:00Z"}`}}
	got, err := c.Enroll(context.Background(), podEnrollment)
	if err != nil || got.ID != "enr-existing" {
		t.Fatalf("got %+v, %v; want the existing enrollment on 200", got, err)
	}
}

func TestEnrollWithAValidBodyMissingEnrollmentIDNamesItWithNoWrappedNil(t *testing.T) {
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusCreated, body: `{"lease_expires_at":"2026-09-26T12:15:00Z"}`}}
	_, err := c.Enroll(context.Background(), podEnrollment)
	if err == nil || !strings.Contains(err.Error(), "enrollment_id") {
		t.Fatalf("err %v, want a refusal naming enrollment_id", err)
	}
	if strings.Contains(err.Error(), "%!") {
		t.Fatalf("err %v, want no formatting artifact from a nil wrapped error", err)
	}
}

func TestEnrollRefusalsCarryTheCodeAndPermanence(t *testing.T) {
	claimed := podEnrollment
	claimed.Claim = plannerClaim
	for _, tc := range []struct {
		status       int
		code         string
		permanent    bool
		tokenExpired bool
	}{
		{http.StatusForbidden, "POD_IDENTITY_MISMATCH", true, false},
		// The same key enrolls with the pod's current token, so it is not permanent.
		{http.StatusForbidden, "POD_TOKEN_EXPIRED", false, true},
		{http.StatusConflict, "ALREADY_ENROLLED", true, false},
		{http.StatusTooManyRequests, "RATE_LIMITED", false, false},
		// The broker, or a proxy before it, did not take the request: an outage, as a 429 is.
		{http.StatusRequestTimeout, "REQUEST_TIMEOUT", false, false},
		{http.StatusServiceUnavailable, "DATABASE", false, false},
	} {
		broker, c := newIssuedClient(t)
		broker.enrollAnswers = []enrollAnswer{{status: tc.status, body: `{"code":"` + tc.code + `","error":"why"}`}}
		_, err := c.Enroll(context.Background(), claimed)
		var api *APIError
		if !errors.As(err, &api) {
			t.Fatalf("%d: err %v is not an *APIError", tc.status, err)
		}
		if api.Status != tc.status || api.Code != tc.code || api.Message != "why" || api.Permanent() != tc.permanent || IsPermanent(err) != tc.permanent ||
			api.TokenExpired() != tc.tokenExpired {
			t.Fatalf("%d %s: %+v permanent=%t tokenExpired=%t", tc.status, tc.code, api, api.Permanent(), api.TokenExpired())
		}
		broker.mu.Lock()
		calls := len(broker.enrollReqs)
		broker.mu.Unlock()
		if calls != 1 {
			t.Errorf("%d %s: the broker was called %d times, want one call with no compatibility retry", tc.status, tc.code, calls)
		}
	}
}

func TestRevokeIsIdempotent(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusNotFound} {
		broker, c := newIssuedClient(t)
		broker.enrollAnswers = []enrollAnswer{{status: status, body: ""}}
		if err := c.Revoke(context.Background(), "enr-1"); err != nil {
			t.Fatalf("%d: %v", status, err)
		}
		req := broker.lastEnrollRequest()
		if req.method != http.MethodDelete || req.path != "/v1/enrollments/enr-1" {
			t.Fatalf("%d: request %s %s", status, req.method, req.path)
		}
		if req.authorization != "" || req.proof == "" {
			t.Fatalf("%d: authorization %q, proof %q; want a proof and no authorization", status, req.authorization, req.proof)
		}
	}
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusServiceUnavailable, body: `{"code":"DATABASE","error":"down"}`}}
	if err := c.Revoke(context.Background(), "enr-1"); err == nil || IsPermanent(err) {
		t.Fatalf("503 revoke: err %v, want a transient failure", err)
	}
}

// TestARefusedRevokeTellsOnce: a revoke the broker refuses for good is a stop, since no caller asks
// the broker to revoke that enrollment again, so the client tells its teller of the refusal once,
// naming the broker, the revoke and the broker's code.
func TestARefusedRevokeTellsOnce(t *testing.T) {
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusForbidden, body: `{"code":"DENIED","error":"revoke refused"}`}}
	var told []*fault.Error
	c.TellRefusal = func(_ context.Context, refusal *fault.Error) { told = append(told, refusal) }
	if err := c.Revoke(context.Background(), "enr-1"); !IsPermanent(err) {
		t.Fatalf("Revoke = %v, want the broker's permanent refusal", err)
	}
	if len(told) != 1 || told[0].Boundary != fault.BrokerBoundary || told[0].Op != fault.BrokerRevoke || told[0].Class != fault.Permanent || told[0].Code != "DENIED" {
		t.Fatalf("told %v, want the one permanent refusal of %s by the broker, coded DENIED", told, fault.BrokerRevoke)
	}
}

// Carried reads the contract's shape alone (review of #4355): `{"carried": []}` is none, a list is
// its enrollments, and a 200 that names no carried list, or a null one, is an error rather than
// none, since a release reads none as leave to free. A 4xx is a permanent refusal and a 5xx a
// transient one, as for every launcher call.
//
// The control (the pull request records the run): Carried with no check of a missing list
// answers "{}" as none.
func TestCarriedReadsOnlyTheContractsShape(t *testing.T) {
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusOK, body: `{"carried":[{"session_id":"ses_a","enrollment_id":"enr-1","state":"dormant","ends_at":"2026-09-26T12:15:00Z"}]}`}}
	got, err := c.Carried(context.Background(), []string{"ses_a", "ses_b"})
	if err != nil || len(got) != 1 || got[0].SessionID != "ses_a" || got[0].EnrollmentID != "enr-1" || got[0].State != "dormant" {
		t.Fatalf("Carried = %+v, %v; want enr-1 of ses_a, dormant", got, err)
	}
	req := broker.lastEnrollRequest()
	if req.method != http.MethodPost || req.path != "/v1/enrollments/carried" || req.authorization != "" || req.proof == "" {
		t.Fatalf("request %s %s (authorization %q, proof %q), want a POST to the carried route with a proof alone", req.method, req.path, req.authorization, req.proof)
	}
	for _, tc := range []struct {
		body string
		none bool
	}{
		{`{"carried":[]}`, true},
		{`{}`, false},
		{`{"carried":null}`, false},
	} {
		broker, c := newIssuedClient(t)
		broker.enrollAnswers = []enrollAnswer{{status: http.StatusOK, body: tc.body}}
		got, err := c.Carried(context.Background(), []string{"ses_a"})
		if tc.none && (err != nil || got == nil || len(got) != 0) {
			t.Fatalf("Carried answered %s = %v, %v; want none", tc.body, got, err)
		}
		if !tc.none && err == nil {
			t.Fatalf("Carried answered %s = %v, <nil>; want an error, not none", tc.body, got)
		}
	}
	broker, c = newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusForbidden, body: `{"code":"SERVICE_LOGIN_REQUIRED","error":"why"}`}}
	if _, err := c.Carried(context.Background(), []string{"ses_a"}); !IsPermanent(err) {
		t.Fatalf("a 403 to Carried = %v, want a permanent refusal", err)
	}
	broker, c = newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusServiceUnavailable, body: `{"code":"DATABASE","error":"down"}`}}
	if _, err := c.Carried(context.Background(), []string{"ses_a"}); err == nil || IsPermanent(err) {
		t.Fatalf("a 503 to Carried = %v, want a transient failure", err)
	}
}

// Carried reads its answer up to carriedAnswerBytes, not the 64 KiB every other call reads (side
// review of #4355): an answer of 1,000 enrollments, about 150 KB, is read whole, and one longer
// than the bound is a CarriedAnswerTooLargeError, a carry the machine cannot list
// (UnlistedCarry), never an answer cut short and read as an outage.
//
// The control (the pull request records the run): Carried reading through answerBytes answers the
// 1,000-row answer "a body that is not the contract's shape".
func TestCarriedReadsAnAnswerPastTheOtherCallsBound(t *testing.T) {
	row := func(i int) string {
		return fmt.Sprintf(`{"session_id":"ses_%036d","enrollment_id":"enr-%036d","state":"dormant","ends_at":"2026-09-26T12:15:00Z"}`, i, i)
	}
	rows := make([]string, 1000)
	for i := range rows {
		rows[i] = row(i)
	}
	long := `{"carried":[` + strings.Join(rows, ",") + `]}`
	if len(long) <= answerBytes {
		t.Fatalf("the answer is %d bytes, want more than the %d other calls read", len(long), answerBytes)
	}
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusOK, body: long}}
	got, err := c.Carried(context.Background(), []string{"ses_a"})
	if err != nil || len(got) != 1000 || got[999].EnrollmentID != fmt.Sprintf("enr-%036d", 999) {
		t.Fatalf("Carried of a %d-byte answer = %d rows, %v; want all 1,000", len(long), len(got), err)
	}

	for len(rows)*len(row(0)) <= carriedAnswerBytes {
		rows = append(rows, rows...)
	}
	broker, c = newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusOK, body: `{"carried":[` + strings.Join(rows, ",") + `]}`}}
	_, err = c.Carried(context.Background(), []string{"ses_a"})
	var tooLarge *CarriedAnswerTooLargeError
	if !errors.As(err, &tooLarge) || !tooLarge.UnlistedCarry() || IsPermanent(err) {
		t.Fatalf("Carried of an answer past %d bytes = %v, want a CarriedAnswerTooLargeError", carriedAnswerBytes, err)
	}
}

func TestAnUnreachableBrokerIsATransientError(t *testing.T) {
	c := &Client{URL: "http://127.0.0.1:1", HTTP: &http.Client{Timeout: time.Second}}
	withCredential(t, c, "cred-1")
	_, err := c.Enroll(context.Background(), podEnrollment)
	if err == nil || IsPermanent(err) {
		t.Fatalf("err %v, want a transient failure", err)
	}
}

func TestARefusalBodyThatIsNotTheContractsShapeFallsBackToUNKNOWN(t *testing.T) {
	broker, c := newIssuedClient(t)
	broker.enrollAnswers = []enrollAnswer{{status: http.StatusBadGateway, body: "<html>Bad Gateway</html>"}}
	_, err := c.Enroll(context.Background(), podEnrollment)
	var api *APIError
	if !errors.As(err, &api) {
		t.Fatalf("err %v is not an *APIError", err)
	}
	if api.Code != "UNKNOWN" || api.Message != "<html>Bad Gateway</html>" {
		t.Fatalf("api = %+v, want code UNKNOWN and the raw body as the message", api)
	}
	if api.Permanent() || IsPermanent(err) {
		t.Fatalf("api = %+v permanent, want a 5xx to be transient", api)
	}
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// TestAPodEnrolmentWaitsOutA503sRetryAfter: the broker answers a pod enrolment, and the renewal of
// a live one, 503 with Retry-After when it cannot check the pod's token because the key set of the
// token's issuer could not be read, and the token may well be sound once that wait has passed. The
// 503 is no refusal, so supervise retries the enrolment at a later observation and keeps the pod's
// identity (supervise.PermanentError reads Permanent). And no enrolment goes to the broker before
// the wait has passed: one under a context that ends first, here a 5 s bound as the machine's RPC
// bound is, sends nothing and answers the outage at once, which is no refusal either; one whose
// context leaves the wait waits for it on the client's clock and then sends. Each 503 is the
// broker's own answer (keySetOutage), asking 30 s.
func TestAPodEnrolmentWaitsOutA503sRetryAfter(t *testing.T) {
	const wait = 30 * time.Second
	created := enrollAnswer{status: http.StatusCreated, body: `{"enrollment_id":"enr-1","lease_expires_at":"2026-09-26T12:15:00Z"}`}
	live := enrollAnswer{status: http.StatusOK, body: `{"enrollment_id":"enr-1","lease_expires_at":"2026-09-26T12:20:00Z"}`}
	outage := keySetOutage(t).asking("30")
	for _, row := range []struct {
		name string
		// before is what the broker answers ahead of the 503: nothing ahead of the pod's first
		// enrolment, the enrolment itself ahead of the renewal of a live one. after is its answer
		// once the wait has passed.
		before []enrollAnswer
		after  enrollAnswer
	}{
		{name: "enrolment", after: created},
		{name: "renewal", before: []enrollAnswer{created}, after: live},
	} {
		t.Run(row.name, func(t *testing.T) {
			broker, c := newIssuedClient(t)
			clock := clocktest.New(outageStart)
			c.clock = clock
			broker.enrollAnswers = append(slices.Clone(row.before), row.after)
			for range row.before {
				if _, err := c.Enroll(context.Background(), podEnrollment); err != nil {
					t.Fatalf("the enrolment ahead of the outage: %v", err)
				}
			}
			broker.mu.Lock()
			broker.outages = []keySetAnswer{outage}
			broker.mu.Unlock()

			if _, err := c.Enroll(context.Background(), podEnrollment); !isKeySetOutage(err) {
				t.Fatalf("the %s the broker answered 503 = %v, want its outage, ISSUER_UNAVAILABLE, not permanent", row.name, err)
			}
			sent := broker.enrollCount()

			rpc, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			_, err := c.Enroll(rpc, podEnrollment)
			ended := rpc.Err()
			cancel()
			var notBefore *notBeforeError
			if !errors.As(err, &notBefore) || !isKeySetOutage(err) || ended != nil {
				t.Fatalf("the %s under a 5 s context within the 30 s wait = %v (its context: %v), want the outage answered at once, not permanent", row.name, err, ended)
			}
			if n := broker.enrollCount(); n != sent {
				t.Fatalf("the %s under a 5 s context within the 30 s wait sent %d requests, want none", row.name, n-sent)
			}

			type answer struct {
				enrollment Enrollment
				err        error
			}
			answered := make(chan answer, 1)
			go func() {
				enrollment, err := c.Enroll(context.Background(), podEnrollment)
				answered <- answer{enrollment, err}
			}()
			armed := clock.AwaitArmed(t, "the "+row.name+"'s wait for the broker's Retry-After", 1)
			if want := outageStart.Add(wait); !armed[0].Equal(want) {
				t.Fatalf("the %s waits until %s, want %s, 30 s after the 503", row.name, armed[0], want)
			}
			if n := broker.enrollCount(); n != sent {
				t.Fatalf("the %s sent %d requests before the wait had passed, want none", row.name, n-sent)
			}
			clock.Advance(wait)
			got := <-answered
			if got.err != nil || got.enrollment.ID != "enr-1" {
				t.Fatalf("the %s once the wait had passed = %+v, %v; want enr-1", row.name, got.enrollment, got.err)
			}
			if n := broker.enrollCount(); n != sent+1 {
				t.Fatalf("the %s once the wait had passed sent %d requests, want one", row.name, n-sent)
			}
		})
	}
}
