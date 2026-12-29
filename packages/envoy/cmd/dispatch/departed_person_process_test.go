package main

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	dispatchcipher "github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestACompiledDispatchSignsAPersonInWithTheFakeGoogle(t *testing.T) {
	t.Parallel()
	if os.Getenv(storetest.DatabaseURLEnv) == "" {
		t.Fatalf("%s is unset: the test starts a Dispatch process against Postgres", storetest.DatabaseURLEnv)
	}
	google := newProcessGoogle(t)
	broker := newBrokerStandIn(t)
	database := storetest.Open(t)
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), domainSignInOptions(google, dispatchOptions{Env: broker.env(t)}))
	process.waitHealthy(t)

	cookie := processSignIn(t, process, google, rigAda, googleSubject(rigAda))
	token := processMintPersonalToken(t, process, cookie)
	if answer := processBearerGet(t, process, token, "/api/v1/whoami"); answer.status != http.StatusOK || !strings.Contains(answer.body, `"owner":"`+rigAda+`"`) {
		t.Errorf("ada's personal token at GET /api/v1/whoami: %s, want 200 naming her as its owner", answer)
	}
	setConfirmationAge(t, database.Pool, rigAda, 2*time.Hour)
	var age float64
	if err := database.Pool.QueryRow(testwait.Context(t), `select extract(epoch from now() - confirmed_at) from people where email = $1`, rigAda).Scan(&age); err != nil || age < 7200 || age > 7260 {
		t.Errorf("ada's confirmation is %.0f s old (%v), want two hours", age, err)
	}

	broker.setAccess(rigAda, dispatchcipher.PersonAccess{MachineLogins: 1, PodOperatorMappings: 2})
	client := dispatchcipher.New(broker.url, broker.tokenFile)
	if access, err := client.PersonAccess(testwait.Context(t), " Ada@Example.com"); err != nil || access != (dispatchcipher.PersonAccess{MachineLogins: 1, PodOperatorMappings: 2}) {
		t.Errorf("Dispatch's broker client at the stand-in, for ada: %+v, %v; want one machine login and two pod accounts", access, err)
	}
	broker.slow(300 * time.Millisecond)
	started := time.Now()
	if _, err := client.PersonAccess(testwait.Context(t), rigBob); err != nil || time.Since(started) < 300*time.Millisecond {
		t.Errorf("Dispatch's broker client at the slowed stand-in answered after %s (%v), want at least 300ms", time.Since(started), err)
	}
	broker.slow(0)
	if access, err := client.PersonAccess(testwait.Context(t), rigBob); err != nil || access.Any() {
		t.Errorf("Dispatch's broker client at the stand-in, for bob: %+v, %v; want nothing", access, err)
	}
	broker.stop(true)
	if access, err := client.PersonAccess(testwait.Context(t), rigAda); err == nil {
		t.Errorf("Dispatch's broker client at the stopped stand-in: %+v and no error, want the call to fail", access)
	}
	var asked []string
	for _, ask := range broker.asks() {
		asked = append(asked, ask.person)
	}
	if len(asked) < 4 || !slices.Equal(asked[:3], []string{rigAda, rigBob, rigBob}) || slices.ContainsFunc(asked[3:], func(person string) bool { return person != rigAda }) {
		t.Errorf("the stand-in was asked about %q, want ada, bob, bob, then ada", asked)
	}
}

func newProcessGoogle(t *testing.T) *oidctest.Issuer {
	t.Helper()
	google := oidctest.New(t)
	google.EnableCodeFlow(google.PublishKey(t, "signing-key"), cookieClientID, cookieClientSecret, loopbackCallback)
	return google
}

const processOrigin = "http://127.0.0.1"

func domainSignInOptions(google *oidctest.Issuer, options dispatchOptions) dispatchOptions {
	env := map[string]string{
		"DISPATCH_SIGNIN_ISSUER":             google.URL(),
		"DISPATCH_SIGNIN_CLIENT_ID":          cookieClientID,
		"DISPATCH_SIGNIN_CLIENT_SECRET":      cookieClientSecret,
		"DISPATCH_SIGNIN_DOMAIN":             "example.com",
		"DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER": "1",
		"DISPATCH_INSECURE_COOKIE":           "1",
		"DISPATCH_SERVER_URL":                processOrigin,
	}
	maps.Copy(env, options.Env)
	options.Env = env
	options.Without = append(options.Without, "DISPATCH_IDENTITY", "DISPATCH_IDENTITY_HEADER_TRUSTED")
	return options
}

func processSignIn(t *testing.T, p *dispatchProcess, google *oidctest.Issuer, email, subject string) *http.Cookie {
	t.Helper()
	google.SignInAs(map[string]any{"sub": subject, "email": email, "email_verified": true, "hd": "example.com"})
	return processCodeFlow(t, p, google, email)
}

func processCodeFlow(t *testing.T, p *dispatchProcess, issuer *oidctest.Issuer, email string) *http.Cookie {
	t.Helper()
	started := browserGet(t, p.url("/auth/start"), nil)
	_ = started.Body.Close()
	var state *http.Cookie
	for _, cookie := range started.Cookies() {
		if cookie.Name == "dispatch_oauth_state" {
			state = cookie
		}
	}
	if started.StatusCode != http.StatusFound || state == nil {
		t.Fatalf("/auth/start answered %d with cookies %v, want a redirect to the issuer and the sign-in state cookie", started.StatusCode, started.Cookies())
	}
	code, returned := issuer.Authorize(t, started.Header.Get("Location"))
	callback := browserGet(t, p.url("/auth/callback?code="+url.QueryEscape(code)+"&state="+url.QueryEscape(returned)), state)
	defer callback.Body.Close()
	for _, cookie := range callback.Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			return cookie
		}
	}
	body, _ := io.ReadAll(callback.Body)
	t.Fatalf("/auth/callback for %s answered %d and set no session cookie: %s", email, callback.StatusCode, body)
	return nil
}

func processCookieSend(t *testing.T, p *dispatchProcess, cookie *http.Cookie, method, path, body string) credentialAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, p.url(path), strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.AddCookie(cookie)
	request.Header.Set("Origin", processOrigin)
	request.Header.Set("Content-Type", "application/json")
	return processAnswer(t, request)
}

func processBearerGet(t *testing.T, p *dispatchProcess, bearer, path string) credentialAnswer {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, p.url(path), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	return processAnswer(t, request)
}

func processAnswer(t *testing.T, request *http.Request) credentialAnswer {
	t.Helper()
	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	response, err := (&http.Client{Transport: transport}).Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read the answer to %s %s: %v", request.Method, request.URL.Path, err)
	}
	return answerOf(response.StatusCode, body)
}

func processMintPersonalToken(t *testing.T, p *dispatchProcess, cookie *http.Cookie) string {
	t.Helper()
	answer := processCookieSend(t, p, cookie, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"refused sign-in rig"}`)
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(answer.body), &minted); err != nil || minted.Token == "" {
		t.Fatalf("mint a personal token at the process: %s", answer)
	}
	return minted.Token
}

type brokerStandIn struct {
	url       string
	tokenFile string
	token     string
	stopped   atomic.Bool
	delay     atomic.Int64

	mu       sync.Mutex
	access   map[string]dispatchcipher.PersonAccess
	answered []standInAsk
}

type standInAsk struct {
	person string
	at     time.Time
}

func newBrokerStandIn(t *testing.T) *brokerStandIn {
	t.Helper()
	var bearer [16]byte
	if _, err := rand.Read(bearer[:]); err != nil {
		t.Fatal(err)
	}
	b := &brokerStandIn{token: "dispatch-account-" + hex.EncodeToString(bearer[:]), access: map[string]dispatchcipher.PersonAccess{}}
	b.tokenFile = writeFile(t, "broker-stand-in-account-token", b.token+"\n")
	server := httptest.NewServer(http.HandlerFunc(b.serve))
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

func (b *brokerStandIn) env(t *testing.T) map[string]string {
	t.Helper()
	return map[string]string{"DISPATCH_AGENT_SECRETS_URL": b.url, dispatchcipher.TokenFileSetting: b.tokenFile}
}

func (b *brokerStandIn) setAccess(person string, access dispatchcipher.PersonAccess) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.access[fold.Login(person)] = access
}

func (b *brokerStandIn) stop(stopped bool) { b.stopped.Store(stopped) }

func (b *brokerStandIn) slow(delay time.Duration) { b.delay.Store(int64(delay)) }

func (b *brokerStandIn) asks() []standInAsk {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]standInAsk(nil), b.answered...)
}

func (b *brokerStandIn) serve(w http.ResponseWriter, r *http.Request) {
	person := fold.Login(r.URL.Query().Get("person"))
	if r.Method == http.MethodGet && r.URL.Path == "/v1/person-access" {
		b.mu.Lock()
		b.answered = append(b.answered, standInAsk{person: person, at: time.Now()})
		b.mu.Unlock()
	}
	if delay := time.Duration(b.delay.Load()); delay > 0 {
		select {
		case <-time.After(delay):
		case <-r.Context().Done():
			return
		}
	}
	if b.stopped.Load() {
		if hijacker, ok := w.(http.Hijacker); ok {
			if conn, _, err := hijacker.Hijack(); err == nil {
				_ = conn.Close()
				return
			}
		}
		panic(http.ErrAbortHandler)
	}
	refuse := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": code})
	}
	switch {
	case r.Header.Get("Authorization") != "Bearer "+b.token:
		refuse(http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID")
	case r.Method != http.MethodGet || r.URL.Path != "/v1/person-access":
		refuse(http.StatusNotFound, "NOT_FOUND")
	case person == "":
		refuse(http.StatusBadRequest, "PERSON_REQUIRED")
	default:
		b.mu.Lock()
		access := b.access[person]
		b.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(wire.PersonAccessResponse{
			Person: person, MachineLogins: access.MachineLogins, SignIns: access.SignIns,
			ExchangeEntries: access.ExchangeEntries, PodOperatorMappings: access.PodOperatorMappings,
		})
	}
}
