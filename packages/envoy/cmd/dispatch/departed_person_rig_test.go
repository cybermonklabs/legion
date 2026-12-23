package main

import (
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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

	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	cipherstoretest "github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The people of the tests of a refused sign-in, as the verification names them: Google refuses
// ada's refresh, confirms bob's, and carol holds only a machine login.
const (
	rigAda   = "ada@example.com"
	rigBob   = "bob@example.com"
	rigCarol = "carol@example.com"
)

// rigOrigin is the address the rig's own requests reach its Dispatch at: the sign-in client
// registers its callback there (signInPool), and a broker token's proof names it.
const rigOrigin = "http://dispatch.test"

// The broker's account at Dispatch's access routes, as production names it: the subject of the
// broker's projected ServiceAccount token, the audience it is projected for, and the setting
// that names the file the broker reads it from.
const (
	brokerAccountSubject   = "system:serviceaccount:dispatch:envoy-broker"
	brokerAccountAudience  = "dispatch"
	brokerAccountTokenFile = "BROKER_PROJECT_ACCESS_TOKEN_FILE"
)

// The rig signs ada and bob in, and each makes a machine login, enrolls a session, obtains two
// grants and trades its machine token with the broker's gate at Dispatch's real person route.
// Both database settings are required so a skip cannot hide a broken gate.
func TestTheRigSignsPeopleInAndMintsTheirCredentials(t *testing.T) {
	t.Parallel()
	r := newCredentialsRig(t, rigOptions{machineSignIn: true})
	for _, email := range []string{rigAda, rigBob} {
		p := r.personWithEveryCredential(email)
		if answer := r.personalTokenGet(p, "/api/v1/whoami"); answer.status != http.StatusOK || !strings.Contains(answer.body, `"owner":"`+email+`"`) {
			t.Errorf("%s's personal token at GET /api/v1/whoami: %s, want 200 naming %s as its owner", email, answer, email)
		}
		if answer := r.brokerTokenGet(p, p.brokerToken, "/api/v1/whoami"); answer.status != http.StatusOK || !strings.Contains(answer.body, `"owner":"`+email+`"`) {
			t.Errorf("%s's broker token at GET /api/v1/whoami: %s, want 200 naming %s as its owner", email, answer, email)
		}
	}
	if asks := r.brokerFront.asks(); !slices.ContainsFunc(asks, func(ask brokerAsk) bool {
		return ask.method == http.MethodPost && ask.path == "/v1/machine-logins/lookup"
	}) {
		t.Errorf("the broker's front recorded %+v, want Dispatch's relay of the machine-login lookup", asks)
	}
	ada := r.signIn(rigAda)
	if answer := r.signInOnMachine(ada); answer.status != http.StatusOK || ada.signInCredential == "" || ada.signInToken == "" {
		t.Errorf("ada's sign-in on a machine: %s, want 200 with an access token and the box's credential", answer)
	}
}

// A test's own options cannot move the broker's gate off Dispatch: given a WithDispatchAccess of
// its own, pointed at a stand-in for the person route, the rig's broker still asks Dispatch's
// person route when ada's machine enrols a session, and never asks the stand-in.
func TestTheRigsBrokerAsksDispatchWhateverOptionsATestGives(t *testing.T) {
	t.Parallel()
	stand := projectaccesstest.NewServer(t, nil, map[string]string{rigAda: "full"})
	r := newCredentialsRig(t, rigOptions{broker: []ciphertest.Option{ciphertest.WithDispatchAccess(stand.URL, stand.Account, nil)}})
	ada := r.signIn(rigAda)
	r.mintMachineLogin(ada)
	enrolled := r.enrollNewSession(ada)
	if enrolled.status != http.StatusCreated {
		t.Errorf("enroll ada's session: %s, want 201", enrolled)
	}
	if asks := r.dispatch.personRouteAsks(); !slices.Contains(asks, rigAda) {
		t.Errorf("Dispatch's person route was asked about %q while ada's machine enrolled a session (%s), want ada", asks, enrolled)
	}
	if calls := stand.Calls(); calls != 0 {
		t.Errorf("the test's own person route was asked %d times, want none: the rig's gate asks Dispatch", calls)
	}
}

// credentialsRig is the real Dispatch router and a real broker (ciphertest.NewRig), each on a
// Postgres database of its own, wired to each other as production wires them:
//
//   - Dispatch relays machine-login and secret approvals to the broker and checks the broker's
//     tokens against its introspection (DISPATCH_AGENT_SECRETS_URL, with the broker's API account
//     token as Dispatch's own), through a front the test can stop or slow (stopBroker,
//     slowBroker);
//   - the broker's hold gate asks Dispatch's person route (ciphertest.WithDispatchAccess, as
//     BROKER_PROJECT_ACCESS_URL), on a loopback listener that serves Dispatch's router, with a
//     projected token of brokerAccountSubject for brokerAccountAudience that the rig's cluster
//     issuer mints;
//   - Dispatch verifies that token against the same issuer (DISPATCH_OIDC_ISSUER,
//     DISPATCH_OIDC_AUDIENCE) and lists its subject in DISPATCH_ACCESS_ACCOUNTS;
//   - Dispatch signs people in under DISPATCH_SIGNIN_DOMAIN example.com against google, a fake
//     Google (DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER), whose RefuseRefreshOf, DelayRefreshOf and
//     FailRefreshOf make it refuse, slow or fail one person's refresh.
//
// The rig's own requests reach Dispatch's router in-process at rigOrigin, and the broker through
// client, at its own address.
type credentialsRig struct {
	t *testing.T
	// google is the fake Google Dispatch signs people in with, and googleKey the key it signs
	// identity tokens with.
	google    *oidctest.Issuer
	googleKey *oidctest.Key
	broker    *ciphertest.Rig
	client    *ciphertest.Client
	// handler is Dispatch's router, as main builds it from the rig's boot settings, and dispatch
	// the loopback listener the broker reaches it at.
	handler       http.Handler
	dispatch      *laterHandler
	people        testPeople
	identityCache *identity.Cache
	// brokerFront is what Dispatch reaches the broker through.
	brokerFront         *brokerFront
	brokerAccessTimeout time.Duration
	// transport carries the token exchange and the front's calls to the broker. It is the rig's,
	// so a test server's Close beside it breaks none of them.
	transport *http.Transport
	// secrets is each person's agent-tier secret, made by agentSecretOf on first use.
	secretsMu sync.Mutex
	secrets   map[string]string
}

// rigOptions is what a test varies about the rig: options for its broker, and whether the broker
// takes a person's sign-in on a machine with the rig's own fake Google
// (ciphertest.WithPersonSignIn).
type rigOptions struct {
	broker              []ciphertest.Option
	machineSignIn       bool
	dispatchConnections int32
	withoutPrincipal    bool
}

// newCredentialsRig builds the rig under options. The broker's options come before the rig's own
// ciphertest.WithDispatchAccess, so no option moves the broker's gate off Dispatch's person route,
// and ciphertest.NewRig refuses a ciphertest.WithProjectAccess beside it.
func newCredentialsRig(t *testing.T, options rigOptions) *credentialsRig {
	t.Helper()
	for _, name := range []string{storetest.DatabaseURLEnv, cipherstoretest.DatabaseURLEnv} {
		if os.Getenv(name) == "" {
			t.Fatalf("%s is unset: the rig runs Dispatch and the broker each on Postgres", name)
		}
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)

	// Dispatch's listener comes first, since the broker is built with its URL; it serves the
	// router once that is built, and until then answers 503, which the broker reads as a
	// Dispatch that cannot be asked.
	dispatch := &laterHandler{}
	listener := httptest.NewServer(dispatch)
	t.Cleanup(listener.Close)

	google := oidctest.New(t)
	googleKey := google.PublishKey(t, "signing-key")
	google.EnableCodeFlow(googleKey, "dispatch-client", "client-secret", rigOrigin+"/auth/callback")
	cluster := newClusterIssuer(t)
	account := ciphertoken.NewAccountToken(brokerAccountTokenFile, cluster.tokenFile(t, brokerAccountSubject, brokerAccountAudience))
	brokerOptions := slices.Clone(options.broker)
	if options.machineSignIn {
		brokerOptions = append(brokerOptions, ciphertest.WithPersonSignIn(google))
	}
	broker := ciphertest.NewRig(t, append(brokerOptions, ciphertest.WithDispatchAccess(listener.URL, account, nil))...)
	front := newBrokerFront(t, broker.URL, transport)

	boot := resolveWith(t, googleSignInEnvironment(map[string]string{
		"DISPATCH_TEST_HOOKS":                       "1",
		"DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER":        "1",
		"DISPATCH_SIGNIN_ISSUER":                    google.URL(),
		"DISPATCH_AGENT_SECRETS_URL":                front.url,
		"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE": writeFile(t, "agent-secrets-account-token", broker.UIToken+"\n"),
		"DISPATCH_OIDC_ISSUER":                      cluster.issuer.URL(),
		"DISPATCH_OIDC_AUDIENCE":                    brokerAccountAudience,
		"DISPATCH_ACCESS_ACCOUNTS":                  brokerAccountSubject,
	}))
	database := storetest.Open(t)
	if options.dispatchConnections != 0 {
		config := database.Pool.Config()
		config.MaxConns, config.MinConns, config.MinIdleConns = options.dispatchConnections, 0, 0
		small, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatal(err)
		}
		database.Pool = store.NewPool(small)
		t.Cleanup(small.Close)
	}
	signIn := signInFlow(boot)
	people := testPeople{PgPeopleStore: peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, signIn), pool: database.Pool}
	var signInPeople auth.PeopleStore = people
	if options.withoutPrincipal {
		signInPeople = struct{ auth.PeopleStore }{people}
	}
	serviceTokens := serviceTokenVerifier(boot)
	if err := serviceTokens.Discover(testwait.Context(t)); err != nil {
		t.Fatalf("discover the cluster issuer Dispatch verifies the broker's token against: %v", err)
	}
	brokerTokens, err := brokerTokenVerifier(boot, database, rigOrigin)
	if err != nil {
		t.Fatalf("build Dispatch's check of the broker's tokens: %v", err)
	}
	appCtx, err := appContextFor(t, boot, routes.AppContextOptions{
		SignIn: signIn, People: signInPeople, Store: database, Sessions: peoplestore.NewPgSessionStore(database.Pool),
		BrokerTokens: brokerTokens, OIDC: serviceTokens, ServerURL: rigOrigin, Lifetime: t.Context(),
	})
	if err != nil {
		t.Fatalf("build the router: %v", err)
	}
	handler := routerFromAppContext(t, appCtx)
	brokerAccessTimeout := appCtx.APIDeps().AgentSecrets.HTTP.Timeout
	dispatch.serve(handler)

	client := ciphertest.NewClient(t, broker.URL, strings.TrimPrefix(broker.URL, "http://"))
	client.UIToken, client.DPoP = broker.UIToken, cipherclient.NewDPoPTransport
	return &credentialsRig{
		t: t, google: google, googleKey: googleKey, broker: broker, client: client, handler: handler, dispatch: dispatch,
		people: people, brokerFront: front, transport: transport, secrets: map[string]string{},
		brokerAccessTimeout: brokerAccessTimeout,
		identityCache:       appCtx.APIDeps().IdentityCache,
	}
}

// laterHandler serves the handler serve gives it, and 503 before, and records whom each ask of
// Dispatch's person route named.
type laterHandler struct {
	handler atomic.Pointer[http.Handler]
	mu      sync.Mutex
	asked   []string
}

func (l *laterHandler) serve(handler http.Handler) { l.handler.Store(&handler) }

// personRouteAsks is whom each ask of Dispatch's person route that reached the listener named,
// in order.
func (l *laterHandler) personRouteAsks() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.asked)
}

func (l *laterHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/v1/access/person" {
		l.mu.Lock()
		l.asked = append(l.asked, r.URL.Query().Get("person"))
		l.mu.Unlock()
	}
	if handler := l.handler.Load(); handler != nil {
		(*handler).ServeHTTP(w, r)
		return
	}
	http.Error(w, "Dispatch is not built yet", http.StatusServiceUnavailable)
}

// clusterIssuer is a cluster's OIDC issuer, which mints projected ServiceAccount tokens.
type clusterIssuer struct {
	issuer *oidctest.Issuer
	key    *oidctest.Key
}

func newClusterIssuer(t *testing.T) *clusterIssuer {
	t.Helper()
	issuer := oidctest.New(t)
	return &clusterIssuer{issuer: issuer, key: issuer.PublishKey(t, "cluster-key")}
}

// token is a projected token of subject for audience, valid for an hour.
func (c *clusterIssuer) token(t *testing.T, subject, audience string) string {
	t.Helper()
	return c.issuer.Mint(t, c.key, c.issuer.Claims(subject, audience))
}

// tokenFile is the path of a file holding token(subject, audience), as the kubelet projects one.
func (c *clusterIssuer) tokenFile(t *testing.T, subject, audience string) string {
	t.Helper()
	return writeFile(t, filepath.Join("projected", strings.NewReplacer(":", "-").Replace(subject), "token"), c.token(t, subject, audience)+"\n")
}

// brokerFront passes Dispatch's calls to the broker on, unless the test has stopped it, when it
// closes each connection with no answer, as a broker that is not there fails a call, or slowed
// it, when it waits that long before it passes a call on. It records every call it receives,
// stopped, slowed or not.
type brokerFront struct {
	lookupHook     atomic.Pointer[func(*http.Request)]
	accessCanceled atomic.Pointer[func()]
	url            string
	stopped        atomic.Bool
	delay          atomic.Int64

	mu       sync.Mutex
	received []brokerAsk
}

// brokerAsk is one call Dispatch made to the broker: its method and path, the person its
// ?person= names, and when it arrived.
type brokerAsk struct {
	method, path, person string
	at                   time.Time
}

// asks is every call the front received, in the order they arrived.
func (f *brokerFront) asks() []brokerAsk {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.received)
}

func newBrokerFront(t *testing.T, brokerURL string, transport http.RoundTripper) *brokerFront {
	t.Helper()
	target, err := url.Parse(brokerURL)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = transport
	front := &brokerFront{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		front.mu.Lock()
		front.received = append(front.received, brokerAsk{method: r.Method, path: r.URL.Path, person: r.URL.Query().Get("person"), at: time.Now()})
		front.mu.Unlock()
		if delay := time.Duration(front.delay.Load()); delay > 0 {
			select {
			case <-time.After(delay):
			case <-r.Context().Done():
				if r.URL.Path == "/v1/person-access" {
					if note := front.accessCanceled.Load(); note != nil {
						(*note)()
					}
				}
				return
			}
		}
		if front.stopped.Load() {
			if hijacker, ok := w.(http.Hijacker); ok {
				if conn, _, err := hijacker.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			panic(http.ErrAbortHandler)
		}
		if hook := front.lookupHook.Load(); hook != nil {
			(*hook)(r)
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	front.url = server.URL
	return front
}

// stopBroker makes every later call Dispatch makes to the broker fail with no answer, or, with
// stopped false, reach the broker again.
func (r *credentialsRig) stopBroker(stopped bool) { r.brokerFront.stopped.Store(stopped) }

// slowBroker makes every later call Dispatch makes to the broker wait delay before the broker
// is asked; zero asks at once again.
func (r *credentialsRig) slowBroker(delay time.Duration) { r.brokerFront.delay.Store(int64(delay)) }

// rigPerson is one person's credentials: at Dispatch, a session cookie and a personal token; at
// the broker, a machine login approved through Dispatch, a session enrolled under it, an
// agent-tier grant of the person's own secret, a human-tier grant approved by ada, a broker
// token the exchange minted from the machine login's access token, and a sign-in on a machine
// with its box key, the box's credential and the token the sign-in minted. Each is empty until a
// helper mints it.
type rigPerson struct {
	email string
	// subject is the Google account the person signed in with.
	subject          string
	cookie           *http.Cookie
	dsp              string
	machineKey       *ecdsa.PrivateKey
	token            *oauth2.Token
	credential       string
	enrollment       string
	sessionKey       *ecdsa.PrivateKey
	agentGrant       string
	humanGrant       string
	brokerToken      string
	boxKey           *ecdsa.PrivateKey
	signInCredential string
	signInToken      string
}

// personWithEveryCredential signs email in with the Google account its row then records and
// mints each credential of rigPerson.
func (r *credentialsRig) personWithEveryCredential(email string) *rigPerson {
	r.t.Helper()
	p := r.signIn(email)
	r.mintPersonalToken(p)
	r.mintMachineLogin(p)
	r.enrollSession(p)
	r.mintGrants(p)
	r.mintBrokerToken(p)
	return p
}

// googleSubject is the Google account the rig signs email in with unless a test names another.
func googleSubject(email string) string { return "google-" + email }

// signIn signs email in to Dispatch through the fake Google, as the Google account googleSubject
// names, a verified Workspace account of example.com.
func (r *credentialsRig) signIn(email string) *rigPerson {
	r.t.Helper()
	p := &rigPerson{email: email, subject: googleSubject(email)}
	r.signInAs(p, p.subject)
	return p
}

// signInAs signs p in again through the fake Google as the Google account subject, and keeps the
// session cookie that sign-in set. It fails the test when the sign-in sets none.
func (r *credentialsRig) signInAs(p *rigPerson, subject string) {
	r.t.Helper()
	response := codeFlowSignIn(r.t, r.handler, r.google, map[string]any{"sub": subject, "email": p.email, "email_verified": true, "hd": "example.com"})
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "dsession" && cookie.Value != "" {
			p.cookie = cookie
			return
		}
	}
	r.t.Fatalf("sign %s in as %s: %d %s, and no session cookie", p.email, subject, response.Code, response.Body.String())
}

// setConfirmationAge dates email's last confirmation age back by the clock of the database pool
// serves, and fails the test unless the row holds a refresh token, which is what a confirmation
// refreshes.
func setConfirmationAge(t *testing.T, pool *store.Pool, email string, age time.Duration) {
	t.Helper()
	tag, err := pool.Exec(testwait.Context(t), `update people set confirmed_at = now() - make_interval(secs => $2)
		where email = $1 and refresh_token is not null`, email, age.Seconds())
	if err != nil {
		t.Fatalf("date %s's confirmation %s back: %v", email, age, err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatalf("date %s's confirmation %s back: no people row of %s holds a refresh token", email, age, email)
	}
}

// dateConfirmationBack simulates the elapsed time of the old confirmation, including expiry
// of this process's much younger cached answer. It does not perform the refresh or hold.
func (r *credentialsRig) dateConfirmationBack(email string, age time.Duration) {
	r.t.Helper()
	setConfirmationAge(r.t, r.people.pool, email, age)
	r.identityCache.ForgetLogin(email)
}

// mintPersonalToken mints p a personal token with p's cookie.
func (r *credentialsRig) mintPersonalToken(p *rigPerson) {
	r.t.Helper()
	minted := r.cookieSend(p, http.MethodPost, "/api/v1/me/agent-tokens", `{"name":"refused sign-in rig"}`)
	var answer struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal([]byte(minted.body), &answer); err != nil || answer.Token == "" {
		r.t.Fatalf("mint %s's personal token: %s", p.email, minted)
	}
	p.dsp = answer.Token
}

// mintMachineLogin logs a machine of p's in at the broker, approves the login at Dispatch with
// p's cookie, which Dispatch relays to the broker, and redeems the device code for the machine's
// token pair.
func (r *credentialsRig) mintMachineLogin(p *rigPerson) {
	r.t.Helper()
	p.machineKey = ciphertest.NewSigningKey(r.t)
	login := r.client.DeviceLogin(r.t, p.machineKey, p.email, strings.Split(p.email, "@")[0]+"-box")
	p.credential = r.approveMachineLogin(p, login.UserCode)
	token, err := r.client.DeviceToken(r.t, p.machineKey, login)
	if err != nil {
		r.t.Fatalf("redeem the device code of %s's machine login: %v", p.email, err)
	}
	p.token = token
}

// approveMachineLogin approves the pending machine login whose confirmation code is code at
// Dispatch, with p's cookie, as p does on Dispatch's machine-login page (the v1 routes), and
// answers the launcher credential the broker minted.
func (r *credentialsRig) approveMachineLogin(p *rigPerson, code string) string {
	r.t.Helper()
	looked := r.cookieSend(p, http.MethodPost, "/api/v1/credential-requests/machine-lookup", fmt.Sprintf(`{"code":%q}`, code))
	var lookup struct {
		RecordID string `json:"record_id"`
	}
	if err := json.Unmarshal([]byte(looked.body), &lookup); err != nil || lookup.RecordID == "" {
		r.t.Fatalf("look %s's machine login up at Dispatch: %s", p.email, looked)
	}
	approved := r.cookieSend(p, http.MethodPost, "/api/v1/credential-requests/"+lookup.RecordID+"/approve", fmt.Sprintf(`{"code":%q}`, code))
	var decided struct {
		State        string `json:"state"`
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal([]byte(approved.body), &decided); err != nil || decided.State != "approved" || decided.CredentialID == "" {
		r.t.Fatalf("approve %s's machine login at Dispatch: %s", p.email, approved)
	}
	return decided.CredentialID
}

// enrollSession enrolls a session under p's machine login.
func (r *credentialsRig) enrollSession(p *rigPerson) {
	r.t.Helper()
	p.enrollment, p.sessionKey = r.client.EnrollSession(r.t, p.machineKey, p.credential, p.email+"-session")
}

// mintGrants gives p's session an agent-tier grant of p's own secret, which the broker releases
// at once, and a human-tier grant of TEST_SECRET, which ada, its owner, approves at the broker's
// approval page.
func (r *credentialsRig) mintGrants(p *rigPerson) {
	r.t.Helper()
	p.agentGrant = r.client.RequestAgentSecret(r.t, p.sessionKey, p.enrollment, "refused sign-in rig", r.agentSecretOf(p.email))
	requestID, recordID := r.askHumanSecretPending(p)
	r.broker.Decide(r.t, recordID, true)
	status, body := r.client.Session(r.t, p.sessionKey, p.enrollment, http.MethodGet, "/v1/requests/"+requestID, nil)
	var read struct {
		State   string `json:"state"`
		GrantID string `json:"grant_id"`
	}
	if err := json.Unmarshal(body, &read); err != nil || status != http.StatusOK || read.State != "granted" || read.GrantID == "" {
		r.t.Fatalf("%s's human-tier request once ada approved it: %d %s", p.email, status, body)
	}
	p.humanGrant = read.GrantID
}

// agentSecretOf is an agent-tier secret email owns, made in the broker's store on first ask.
func (r *credentialsRig) agentSecretOf(email string) string {
	r.t.Helper()
	r.secretsMu.Lock()
	defer r.secretsMu.Unlock()
	if name, made := r.secrets[email]; made {
		return name
	}
	name := strings.ToUpper(strings.NewReplacer(".", "_", "-", "_").Replace(strings.Split(email, "@")[0])) + "_AGENT_SECRET"
	r.broker.Secrets.Put(policytest.Secret(name, email, policy.TierAgent, strings.ToLower(name)+"-v1"))
	if err := r.broker.Policy.Refresh(testwait.Context(r.t)); err != nil {
		r.t.Fatalf("reload the broker's policy with %s: %v", name, err)
	}
	r.secrets[email] = name
	return name
}

// askHumanSecretPending asks for TEST_SECRET, human-tier and ada's, from p's session, and answers
// the request and the approval record the broker made, failing the test unless it made one.
func (r *credentialsRig) askHumanSecretPending(p *rigPerson) (requestID, recordID string) {
	r.t.Helper()
	signed, err := record.Sign(p.sessionKey, r.broker.URL, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "TEST_SECRET", Actions: []string{"inject"}}}, "refused sign-in rig", "", nil, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	status, body := r.client.Session(r.t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/requests", map[string]any{"request": signed, "session_id": nil})
	var created struct {
		RequestID string  `json:"request_id"`
		RecordID  *string `json:"record_id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.RecordID == nil {
		r.t.Fatalf("%s asks for TEST_SECRET: %d %s", p.email, status, body)
	}
	return created.RequestID, *created.RecordID
}

// mintBrokerToken mints p a broker token by the exchange of p's machine login's access token.
func (r *credentialsRig) mintBrokerToken(p *rigPerson) {
	r.t.Helper()
	token, answer := r.exchange(p)
	if token == "" {
		r.t.Fatalf("mint %s a broker token: %s", p.email, answer)
	}
	p.brokerToken = token
}

// credentialAnswer is what one use of a credential was answered: its HTTP status, the code of a
// refusal (Dispatch's and the broker's code, or an OAuth error) or the state the broker put a
// secret request in, and the body.
type credentialAnswer struct {
	status int
	code   string
	body   string
}

func (a credentialAnswer) String() string {
	if a.code != "" {
		return fmt.Sprintf("%d %s", a.status, a.code)
	}
	return fmt.Sprintf("%d %s", a.status, clipped(a.body))
}

// answerOf reads status and body as a credentialAnswer.
func answerOf(status int, body []byte) credentialAnswer {
	var fields struct {
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	_ = json.Unmarshal(body, &fields)
	code := fields.Code
	if code == "" && !strings.ContainsAny(fields.Error, " \t") {
		code = fields.Error
	}
	return credentialAnswer{status: status, code: code, body: string(body)}
}

func clipped(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 160 {
		return s[:160] + "…"
	}
	return s
}

// credentialRead is one credential's answer, named by what was used.
type credentialRead struct {
	what   string
	answer credentialAnswer
}

// readEach uses each credential p holds once: Dispatch's cookie and personal token, the machine
// login's refresh, a new enrolment under it, the session's lease, a new broker token, the broker
// token minted before, and, from p's session, a request of p's agent-tier secret, a read of each
// grant and a request of the human-tier secret. It answers what each was answered. A credential
// p does not hold is not used.
func (r *credentialsRig) readEach(p *rigPerson) []credentialRead {
	r.t.Helper()
	var reads []credentialRead
	read := func(what string, answer credentialAnswer) {
		reads = append(reads, credentialRead{what: what, answer: answer})
	}
	if p.cookie != nil {
		read("Dispatch cookie, GET /api/v1/whoami", r.cookieGet(p, "/api/v1/whoami"))
	}
	if p.dsp != "" {
		read("personal token, GET /api/v1/whoami", r.personalTokenGet(p, "/api/v1/whoami"))
	}
	if p.token != nil {
		read("machine login, refresh grant", r.refreshMachineLogin(p))
	}
	if p.credential != "" {
		read("machine login, enroll a new session", r.enrollNewSession(p))
	}
	if p.enrollment != "" {
		read("session enrolled before, renew its lease", r.renewLease(p))
	}
	if p.token != nil {
		_, answer := r.exchange(p)
		read("broker token mint (exchange of the machine login's token)", answer)
	}
	if p.brokerToken != "" {
		read("broker token minted before, GET /api/v1/whoami at Dispatch", r.brokerTokenGet(p, p.brokerToken, "/api/v1/whoami"))
	}
	if p.enrollment != "" {
		read("agent-tier secret: the session asks", r.askSecret(p, r.agentSecretOf(p.email)))
	}
	if p.agentGrant != "" {
		read("agent-tier grant from before, read", r.readGrant(p, p.agentGrant))
	}
	if p.humanGrant != "" {
		read("human-tier grant approved before, read", r.readGrant(p, p.humanGrant))
	}
	if p.enrollment != "" {
		read("human-tier secret: the session asks", r.askSecret(p, "TEST_SECRET"))
	}
	return reads
}

// cookieGet is a GET of path at Dispatch with p's cookie.
func (r *credentialsRig) cookieGet(p *rigPerson, path string) credentialAnswer {
	r.t.Helper()
	request := httptest.NewRequest(http.MethodGet, rigOrigin+path, nil)
	request.AddCookie(p.cookie)
	return r.serve(request)
}

// cookieSend is a write of body to path at Dispatch with p's cookie, from Dispatch's own page.
func (r *credentialsRig) cookieSend(p *rigPerson, method, path, body string) credentialAnswer {
	r.t.Helper()
	request := httptest.NewRequest(method, rigOrigin+path, strings.NewReader(body))
	request.AddCookie(p.cookie)
	request.Header.Set("Origin", rigOrigin)
	request.Header.Set("Content-Type", "application/json")
	return r.serve(request)
}

// personalTokenGet is a GET of path at Dispatch with p's personal token.
func (r *credentialsRig) personalTokenGet(p *rigPerson, path string) credentialAnswer {
	r.t.Helper()
	request := httptest.NewRequest(http.MethodGet, rigOrigin+path, nil)
	request.Header.Set("Authorization", "Bearer "+p.dsp)
	return r.serve(request)
}

// brokerTokenGet is a GET of path at Dispatch with token, a broker token bound to p's machine
// key, under a DPoP proof that key signs.
func (r *credentialsRig) brokerTokenGet(p *rigPerson, token, path string) credentialAnswer {
	r.t.Helper()
	capture := &proofCapture{}
	signing, err := http.NewRequest(http.MethodGet, rigOrigin+path, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	signing.Header.Set("Authorization", "DPoP "+token)
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(p.machineKey, capture)}).Do(signing)
	if err != nil {
		r.t.Fatalf("sign a proof of %s's machine key for GET %s: %v", p.email, path, err)
	}
	_ = response.Body.Close()
	request := httptest.NewRequest(http.MethodGet, rigOrigin+path, nil)
	request.Header.Set("Authorization", capture.last.Header.Get("Authorization"))
	request.Header.Set("DPoP", capture.last.Header.Get("DPoP"))
	return r.serve(request)
}

// proofCapture keeps the last request a DPoP transport signed, and answers it 200 unsent.
type proofCapture struct{ last *http.Request }

func (c *proofCapture) RoundTrip(request *http.Request) (*http.Response, error) {
	c.last = request
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
}

// serve answers request from Dispatch's router.
func (r *credentialsRig) serve(request *http.Request) credentialAnswer {
	response := httptest.NewRecorder()
	r.handler.ServeHTTP(response, request)
	return answerOf(response.Code, response.Body.Bytes())
}

// refreshMachineLogin redeems p's machine login's refresh token, keeping the new pair when the
// broker grants one.
func (r *credentialsRig) refreshMachineLogin(p *rigPerson) credentialAnswer {
	r.t.Helper()
	refreshed, err := r.client.Refresh(r.t, p.machineKey, p.token)
	if err == nil {
		p.token = refreshed
		return credentialAnswer{status: http.StatusOK, body: "a new access token, expiring " + refreshed.Expiry.UTC().Format(time.RFC3339)}
	}
	var refused *oauth2.RetrieveError
	if errors.As(err, &refused) && refused.Response != nil {
		return credentialAnswer{status: refused.Response.StatusCode, code: refused.ErrorCode, body: string(refused.Body)}
	}
	r.t.Fatalf("redeem %s's machine login's refresh token: %v", p.email, err)
	return credentialAnswer{}
}

// enrollNewSession enrolls a new session under p's machine login.
func (r *credentialsRig) enrollNewSession(p *rigPerson) credentialAnswer {
	r.t.Helper()
	key := ciphertest.NewSigningKey(r.t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		r.t.Fatal(err)
	}
	status, body := r.client.Launcher(r.t, p.machineKey, p.credential, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": fmt.Sprintf("%s-session-%d", p.email, time.Now().UnixNano()), "thumbprint": thumbprint})
	return answerOf(status, body)
}

// renewLease renews the lease of p's session.
func (r *credentialsRig) renewLease(p *rigPerson) credentialAnswer {
	r.t.Helper()
	status, body := r.client.Session(r.t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/enrollments/"+p.enrollment+"/renew", map[string]any{})
	return answerOf(status, body)
}

// askSecret asks for name from p's session.
func (r *credentialsRig) askSecret(p *rigPerson, name string) credentialAnswer {
	r.t.Helper()
	answer := r.client.AskForAgentSecret(r.t, p.sessionKey, p.enrollment, "refused sign-in rig", name)
	read := answerOf(answer.Status, []byte(answer.Body))
	if answer.Status == http.StatusOK {
		read.code = answer.State
	}
	return read
}

// readGrant reads the values grant releases to p's session.
func (r *credentialsRig) readGrant(p *rigPerson, grant string) credentialAnswer {
	r.t.Helper()
	status, body := r.client.Session(r.t, p.sessionKey, p.enrollment, http.MethodPost, "/v1/grants/"+grant+"/values", nil)
	if status == http.StatusOK {
		return credentialAnswer{status: status, body: "the grant's values"}
	}
	return answerOf(status, body)
}

// exchange trades p's machine login's access token at the broker for a broker token bound to p's
// machine key, and answers the token, empty when the broker minted none, and the answer.
func (r *credentialsRig) exchange(p *rigPerson) (string, credentialAnswer) {
	r.t.Helper()
	minted, answer := r.tokenRequest(p.machineKey, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {p.token.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		oauthwire.FormSession: {strings.Split(p.email, "@")[0] + "-rig"},
	})
	return minted.AccessToken, answer
}

// signInOnMachine signs p in on a machine of ciphertest.GoogleMachineAccount at the broker, as
// `agent-secrets login` does: p's own identity token from the rig's fake Google, for
// ciphertest.GooglePersonAudience, traded with the machine's own, for
// ciphertest.GoogleMachineAudience, as the actor, under a new box key of p's. On a grant it keeps
// the box key, the box's credential and the minted token in p. A rig built without
// rigOptions.machineSignIn refuses the trade.
func (r *credentialsRig) signInOnMachine(p *rigPerson) credentialAnswer {
	r.t.Helper()
	box := ciphertest.NewSigningKey(r.t)
	minted, answer := r.tokenRequest(box, r.machineSignInForm(p))
	if minted.AccessToken != "" {
		p.boxKey, p.signInCredential, p.signInToken = box, minted.CredentialID, minted.AccessToken
	}
	return answer
}

func (r *credentialsRig) machineSignInForm(p *rigPerson) url.Values {
	r.t.Helper()
	now := time.Now()
	identity := func(claims map[string]any) string {
		claims["iss"], claims["iat"], claims["exp"] = r.google.URL(), now.Add(-time.Minute).Unix(), now.Add(time.Hour).Unix()
		return r.google.Mint(r.t, r.googleKey, claims)
	}
	return url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token":       {identity(map[string]any{"sub": p.subject, "aud": ciphertest.GooglePersonAudience, "email": p.email, "email_verified": true, "hd": "example.com"})},
		"subject_token_type":  {oauthwire.SubjectTokenTypePerson},
		"actor_token":         {identity(map[string]any{"sub": "machine-" + ciphertest.GoogleMachineAccount, "aud": ciphertest.GoogleMachineAudience, "email": ciphertest.GoogleMachineAccount, "email_verified": true})},
		"actor_token_type":    {oauthwire.ActorTokenTypeMachine},
		oauthwire.FormSession: {strings.Split(p.email, "@")[0] + "-box"},
	}
}

// tokenAnswer is what the broker's token endpoint granted: the access token, and the box's
// credential a sign-in on a machine names.
type tokenAnswer struct {
	AccessToken    string `json:"access_token"`
	CredentialID   string `json:"credential_id"`
	GrantID        string `json:"grant_id"`
	ApproveRequest struct {
		Code string `json:"code"`
	} `json:"approve_request"`
}

// tokenRequest posts form to the broker's token endpoint under a DPoP proof key signs, and answers
// what it granted, empty when it granted nothing, and the answer.
func (r *credentialsRig) tokenRequest(key *ecdsa.PrivateKey, form url.Values) (tokenAnswer, credentialAnswer) {
	r.t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(r.t), http.MethodPost, r.broker.URL+"/v1/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		r.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	response, err := (&http.Client{Transport: cipherclient.NewDPoPTransport(key, r.transport)}).Do(request)
	if err != nil {
		r.t.Fatalf("POST /v1/oauth/token at the broker: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		r.t.Fatalf("read the broker's answer to POST /v1/oauth/token: %v", err)
	}
	var granted tokenAnswer
	if json.Unmarshal(body, &granted) == nil && granted.AccessToken != "" {
		return granted, credentialAnswer{status: response.StatusCode, body: "an access token"}
	}
	return tokenAnswer{}, answerOf(response.StatusCode, body)
}
