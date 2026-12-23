package api_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const (
	// appDaemonAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the daemons' caller.
	appDaemonAccount = "system:serviceaccount:legion-system:example-daemond"
	// appProofAccount is the answer-loop proof's ServiceAccount, which the rig lists under no caller
	// name: the broker knows none for the proof.
	appProofAccount = "system:serviceaccount:example-ns:example-answer-loop-proof"
	// appSource is the stored github-app-kms (or github-app) secret every binding names, served
	// through one profile of another name, as the deployment's App is; appID is the App its value
	// names (policytest.TypeValue).
	appSource = "APP_SOURCE"
	appID     = "123456"
	// appAudience is the audience the rig's callers' tokens are minted for.
	appAudience = "legion-broker-app-operations"
)

// appSeen is one request the stand-in GitHub got.
type appSeen struct{ method, path, query, bearer string }

// String is the request as a failure prints it, without its bearer, the App's JSON Web Token.
func (s appSeen) String() string { return s.method + " " + s.path + "?" + s.query }

// appGitHub is a stand-in GitHub for App operations. It records every request, and answers each of
// the seven operations' routes as GitHub does, with the headers a caller reads and two it must not
// see, unless a test queued another answer for that route (answerOnce).
type appGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []appSeen
	queued map[string][]http.HandlerFunc
}

// appBodies is what the stand-in answers each route with, by "<method> <path>".
var appBodies = map[string]struct {
	status int
	body   string
}{
	"GET /app":                             {http.StatusOK, `{"id":123456,"slug":"widgets-app"}`},
	"GET /app/installations":               {http.StatusOK, `[{"id":7,"account":{"login":"acme"}}]`},
	"GET /app/installations/7":             {http.StatusOK, `{"id":7,"account":{"login":"acme"}}`},
	"GET /repos/acme/widgets/installation": {http.StatusOK, `{"id":7,"account":{"login":"acme"}}`},
	"GET /app/hook/deliveries":             {http.StatusOK, `[{"id":9,"guid":"0b3e2f10-0000-4000-8000-000000000009","status":"Invalid HTTP Response: 502"}]`},
	"GET /app/hook/deliveries/9":           {http.StatusOK, `{"id":9,"guid":"0b3e2f10-0000-4000-8000-000000000009"}`},
	"POST /app/hook/deliveries/9/attempts": {http.StatusAccepted, `{}`},
}

func newAppGitHub(t *testing.T) *appGitHub {
	t.Helper()
	g := &appGitHub{queued: map[string][]http.HandlerFunc{}}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route := r.Method + " " + r.URL.Path
		g.mu.Lock()
		g.seen = append(g.seen, appSeen{r.Method, r.URL.Path, r.URL.RawQuery, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")})
		var queued http.HandlerFunc
		if next := g.queued[route]; len(next) > 0 {
			queued, g.queued[route] = next[0], next[1:]
		}
		g.mu.Unlock()
		if queued != nil {
			queued(w, r)
			return
		}
		answer, known := appBodies[route]
		if !known {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/json; charset=utf-8")
		h.Set("Link", `<`+g.server.URL+r.URL.Path+`?per_page=1&cursor=v1_8`+`>; rel="next", <`+g.server.URL+r.URL.Path+`?page=9>; rel="last"`)
		h.Set("X-RateLimit-Limit", "5000")
		h.Set("X-RateLimit-Remaining", "4998")
		h.Set("X-RateLimit-Used", "2")
		h.Set("X-RateLimit-Reset", "1700000000")
		h.Set("X-RateLimit-Resource", "core")
		h.Set("Retry-After", "7")
		h.Set("X-GitHub-Request-Id", "0400:1:2:3:4")
		h.Set("X-Echo-Authorization", r.Header.Get("Authorization"))
		h.Set("Set-Cookie", "session=stand-in")
		w.WriteHeader(answer.status)
		_, _ = io.WriteString(w, answer.body)
	}))
	t.Cleanup(g.server.Close)
	return g
}

// answerOnce makes the stand-in answer the next request of route with handler.
func (g *appGitHub) answerOnce(route string, handler http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queued[route] = append(g.queued[route], handler)
}

// requests is every request the stand-in got since the rig was built, in order.
func (g *appGitHub) requests() []appSeen {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.seen)
}

func (g *appGitHub) reset() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.seen = nil
}

// appOpsRig is the broker's API serving POST /v1/github/app-operations as cmd/cipherd wires it:
// BROKER_API_ACCOUNTS listing Dispatch, the daemons, the Envoy listener and
// the access review, each by its own ServiceAccount; the executor reading appSource from the live
// policy and its store; and the GitHub App minter signing with a fake Cloud KMS, or with the key a
// github-app value holds, and sending to the stand-in GitHub. A github-app-kms binding is checked
// first, as the policy's first load checks it at boot (secrets.GitHubApp.CheckValue), so an
// operation reuses the token that check signed; the stand-in's record starts after it.
type appOpsRig struct {
	url    string
	issuer *oidctest.Issuer
	key    *oidctest.Key
	github *appGitHub
	kms    *kmssigntest.Server
}

type appOpsSetup struct {
	// secretType is appSource's type, policy.TypeGitHubAppKMS where empty.
	secretType string
	// bindings is BROKER_GITHUB_APP_OPERATIONS; nil binds Dispatch and the daemons to appSource and
	// appID.
	bindings map[string]appops.Binding
	// unchecked leaves a github-app-kms binding unchecked, so the first operation signs.
	unchecked bool
	// keyVersion is the Cloud KMS key version BROKER_KMS_APP_SECRETS binds appSource to, the one
	// its value names (policytest.FixtureKMSKeyVersion) where empty.
	keyVersion string
	// daemonRepositories is the repositories the daemons' account may name
	// (BROKER_GITHUB_APP_REPOSITORIES); nil leaves it unscoped.
	daemonRepositories []string
}

func newAppOpsRig(t *testing.T, setup appOpsSetup) *appOpsRig {
	t.Helper()
	secretType := setup.secretType
	if secretType == "" {
		secretType = policy.TypeGitHubAppKMS
	}
	bindings := setup.bindings
	if bindings == nil {
		bound := appops.Binding{Source: appSource, AppID: appID}
		bindings = map[string]appops.Binding{"dispatch": bound, "legion-daemond": bound}
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	github := newAppGitHub(t)
	value := policytest.TypeValue(secretType)
	store := memory.New(policytest.TypeSecret(appSource, policy.OwnerShared, policy.TierAgent, secretType, value))
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(
		`{"name": "GITHUB_READ", "source": "`+appSource+`", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`))
	keyVersion := cmp.Or(setup.keyVersion, policytest.FixtureKMSKeyVersion)
	githubApp := secrets.GitHubApp{Base: github.server.URL, KMS: &secrets.KMS{Signers: kms.Client()}, KMSKeyVersions: map[string]string{appSource: keyVersion}}
	if secretType == policy.TypeGitHubAppKMS && !setup.unchecked {
		if err := githubApp.CheckValue(t.Context(), appSource, secretType, value); err != nil {
			t.Fatalf("check the github-app-kms binding: %v", err)
		}
		github.reset()
	}

	issuer := oidctest.New(t)
	signing := issuer.PublishKey(t, "app-operations-key")
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}}})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	mux := http.NewServeMux()
	server := httptest.NewServer(answer.Middleware(mux, answer.NewAnswers(metrics.New())))
	t.Cleanup(server.Close)
	daemon := ciphertest.Caller(t, "legion-daemond")
	daemon.Repositories = setup.daemonRepositories
	api.Register(mux, api.Deps{
		PublicURL: server.URL,
		APIAccounts: map[identity.Account]api.Account{
			inCluster(dispatchAccount):  ciphertest.Caller(t, "dispatch"),
			inCluster(appDaemonAccount): daemon,
			inCluster(listenerAccount):  ciphertest.Caller(t, listenerCaller),
			inCluster(reviewAccount):    ciphertest.Caller(t, reviewCaller),
		},
		Callers:       []identity.CallerVerifier{pods.CallerVerifier([]string{appAudience})},
		Proof:         &proof.Verifier{Skew: time.Minute},
		AppOperations: &appops.Executor{Policy: current, Store: store, GitHub: githubApp, Bindings: bindings},
	})
	return &appOpsRig{url: server.URL, issuer: issuer, key: signing, github: github, kms: kms}
}

// token is account's projected ServiceAccount token for the rig's audience, issued a few seconds
// ago and living half an hour.
func (r *appOpsRig) token(t *testing.T, account string) string {
	t.Helper()
	claims := r.issuer.Claims(account, appAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
	return r.issuer.Mint(t, r.key, claims)
}

// bearer is a cipherappops.Account that presents one token.
type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

// client is the App operations client of the caller whose ServiceAccount is account.
func (r *appOpsRig) client(t *testing.T, account string) *cipherappops.Client {
	t.Helper()
	return cipherappops.New(r.url, bearer(r.token(t, account)))
}

// post sends body, raw JSON, as account, and answers the status and body.
func (r *appOpsRig) post(t *testing.T, account, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, r.url+cipherappops.Path, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+r.token(t, account))
	request.Header.Set("Content-Type", "application/json")
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", cipherappops.Path, err)
	}
	defer response.Body.Close()
	answered, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(answered)
}

// refusedAs fails t unless err is the broker's refusal of status and code.
func refusedAs(t *testing.T, what string, err error, status int, code string) {
	t.Helper()
	var refused *cipherappops.RefusedError
	if !errors.As(err, &refused) || refused.Status != status || refused.Code != code {
		t.Fatalf("%s = %v, want the broker's %d %s", what, err, status, code)
	}
}

// jwtIssuer is the iss of token, a JSON Web Token, "" for a token that is none.
func jwtIssuer(t *testing.T, token string) string {
	t.Helper()
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Iss string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return claims.Iss
}

// appCall is one operation as a caller makes it through the client, and the one request GitHub
// is to get for it.
type appCall struct {
	name, method, path, query string
	call                      func(*cipherappops.Client) (cipherappops.Answer, error)
}

var appCalls = []appCall{
	{wire.AppOperationGetApp, http.MethodGet, "/app", "", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.GetApp(testContext())
	}},
	{wire.AppOperationListInstallations, http.MethodGet, "/app/installations", "page=2&per_page=100", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.ListInstallations(testContext(), 2, 100)
	}},
	{wire.AppOperationGetInstallation, http.MethodGet, "/app/installations/7", "", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.GetInstallation(testContext(), 7)
	}},
	{wire.AppOperationGetRepositoryInstallation, http.MethodGet, "/repos/acme/widgets/installation", "", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.GetRepositoryInstallation(testContext(), "acme", "widgets")
	}},
	{wire.AppOperationListHookDeliveries, http.MethodGet, "/app/hook/deliveries", "cursor=v1_8&per_page=100", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.ListHookDeliveries(testContext(), 100, "v1_8")
	}},
	{wire.AppOperationGetHookDelivery, http.MethodGet, "/app/hook/deliveries/9", "", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.GetHookDelivery(testContext(), 9)
	}},
	{wire.AppOperationRedeliverHookDelivery, http.MethodPost, "/app/hook/deliveries/9/attempts", "", func(c *cipherappops.Client) (cipherappops.Answer, error) {
		return c.RedeliverHookDelivery(testContext(), 9)
	}},
}

// appCallNamed is the appCalls row of operation.
func appCallNamed(t *testing.T, operation string) appCall {
	t.Helper()
	for _, c := range appCalls {
		if c.name == operation {
			return c
		}
	}
	t.Fatalf("no appCalls row for %s", operation)
	return appCall{}
}

// testContext is the context the calls of this file run on, the table's among them: each call is
// bounded by its client's timeout, and the whole by the test binary's deadline.
func testContext() context.Context { return context.Background() }

// TestAppOperationsSendEachOperationsOneRequestAndCarryGitHubsAnswer: each of the seven
// operations, asked for by Dispatch, reaches GitHub as its one fixed request, with the App's JSON
// Web Token, and the caller gets GitHub's status and body as they came, the headers it pages and
// waits by, and no other header of GitHub's: neither the one that echoes the credential nor the
// cookie. Named revert: carry GitHub's headers whole (appops' kept), and the echoed credential
// reaches the caller; drop a header from keptHeader, and its row fails.
func TestAppOperationsSendEachOperationsOneRequestAndCarryGitHubsAnswer(t *testing.T) {
	t.Parallel()
	for _, secretType := range []string{policy.TypeGitHubAppKMS, policy.TypeGitHubApp} {
		t.Run(secretType, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, appOpsSetup{secretType: secretType})
			client := rig.client(t, dispatchAccount)
			for _, c := range appCalls {
				before := len(rig.github.requests())
				answered, err := c.call(client)
				if err != nil {
					t.Fatalf("%s as Dispatch: %v", c.name, err)
				}
				sent := rig.github.requests()[before:]
				if len(sent) != 1 || sent[0].method != c.method || sent[0].path != c.path || sent[0].query != c.query {
					t.Fatalf("%s sent GitHub %+v, want one %s %s?%s", c.name, sent, c.method, c.path, c.query)
				}
				if issuer := jwtIssuer(t, sent[0].bearer); issuer != appID {
					t.Fatalf("%s carried a bearer whose iss is %q, want the App's JSON Web Token for %s", c.name, issuer, appID)
				}
				want := appBodies[c.method+" "+c.path]
				if answered.Status != want.status || string(answered.Body) != want.body {
					t.Fatalf("%s answered %d %q, want GitHub's %d %q", c.name, answered.Status, answered.Body, want.status, want.body)
				}
				for _, name := range []string{"Content-Type", "Link", "Retry-After", "X-RateLimit-Limit", "X-RateLimit-Remaining", "X-RateLimit-Used", "X-RateLimit-Reset", "X-RateLimit-Resource", "X-GitHub-Request-Id"} {
					if answered.Header.Get(name) == "" {
						t.Fatalf("%s answered no %s; want GitHub's", c.name, name)
					}
				}
				for _, name := range []string{"X-Echo-Authorization", "Set-Cookie", "Authorization"} {
					if answered.Header.Get(name) != "" {
						t.Fatalf("%s answered a %s header; want none of GitHub's headers a caller does not read", c.name, name)
					}
				}
				if strings.Contains(string(answered.Body)+strings.Join(answered.Header.Values("Link"), ""), sent[0].bearer) {
					t.Fatalf("%s's answer holds the App's JSON Web Token", c.name)
				}
			}
			listed, err := client.ListHookDeliveries(testContext(), 1, "")
			if err != nil {
				t.Fatal(err)
			}
			if cursor, ok := cipherappops.NextCursor(listed); !ok || cursor != "v1_8" {
				t.Fatalf("NextCursor of a listing = %q, %t; want the rel=\"next\" link's cursor v1_8", cursor, ok)
			}
		})
	}
}

// TestAppOperationsAreRefusedToEveryOtherAccount: the Envoy listener and the access review are
// listed callers without the power, and an account BROKER_API_ACCOUNTS does not list, the
// answer-loop proof's among them, is no caller at all; each is refused before GitHub or Cloud KMS
// is asked anything.
func TestAppOperationsAreRefusedToEveryOtherAccount(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{})
	signed := len(rig.kms.Asked())
	for _, row := range []struct{ account, code string }{
		{listenerAccount, "ACCOUNT_LACKS_POWER"},
		{reviewAccount, "ACCOUNT_LACKS_POWER"},
		{unlistedAccount, "ACCOUNT_NOT_LISTED"},
		{appProofAccount, "ACCOUNT_NOT_LISTED"},
	} {
		for _, c := range appCalls {
			_, err := c.call(rig.client(t, row.account))
			refusedAs(t, row.account+" asking for "+c.name, err, http.StatusForbidden, row.code)
		}
	}
	if sent := rig.github.requests(); len(sent) != 0 {
		t.Fatalf("refused callers sent GitHub %+v, want nothing", sent)
	}
	if asked := len(rig.kms.Asked()); asked != signed {
		t.Fatalf("refused callers had Cloud KMS sign %d times, want none", asked-signed)
	}
}

// If this test fails because it is brittle, delete it.
func TestAppOperationsAreHeldByDispatchAndTheDaemonsAlone(t *testing.T) {
	t.Parallel()
	reads := []string{
		wire.AppOperationGetApp,
		wire.AppOperationListInstallations,
		wire.AppOperationGetInstallation,
		wire.AppOperationGetRepositoryInstallation,
	}
	all := append(slices.Clone(reads), wire.AppOperationListHookDeliveries, wire.AppOperationGetHookDelivery, wire.AppOperationRedeliverHookDelivery)
	want := map[string][]string{
		"dispatch":       all,
		"legion-daemond": reads,
	}
	for name, operations := range want {
		if got := api.AppOperationsOf(name); !slices.Equal(got, operations) {
			t.Errorf("AppOperationsOf(%q) = %v, want %v", name, got, operations)
		}
	}
	for _, name := range api.KnownCallers() {
		if _, listed := want[name]; !listed && len(api.AppOperationsOf(name)) != 0 {
			t.Errorf("AppOperationsOf(%q) names operations for a caller that holds none", name)
		}
	}
}

// TestAppOperationsGiveTheDaemonsTheFourReadsAlone: the daemons' account is refused the App
// webhook's delivery list, a delivery and its redelivery, with nothing sent to GitHub, and the
// control, each of the four reads, reaches GitHub as itself. Named revert: give the daemons every
// operation (api's table of App operations), and their redelivery reaches GitHub.
// If this test fails because it is brittle, delete it.
func TestAppOperationsGiveTheDaemonsTheFourReadsAlone(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{})
	for _, account := range []string{appDaemonAccount} {
		client := rig.client(t, account)
		for _, operation := range []string{wire.AppOperationListHookDeliveries, wire.AppOperationGetHookDelivery, wire.AppOperationRedeliverHookDelivery} {
			_, err := appCallNamed(t, operation).call(client)
			refusedAs(t, account+" asking for "+operation, err, http.StatusForbidden, "APP_OPERATION_NOT_PERMITTED")
		}
		if sent := rig.github.requests(); len(sent) != 0 {
			t.Fatalf("%s's refused operations sent GitHub %+v, want nothing", account, sent)
		}
		for _, operation := range appops.Reads {
			c := appCallNamed(t, operation)
			before := len(rig.github.requests())
			if answered, err := c.call(client); err != nil || answered.Status != http.StatusOK {
				t.Fatalf("%s asking for %s = %+v, %v; want GitHub's 200", account, operation, answered, err)
			}
			if sent := rig.github.requests()[before:]; len(sent) != 1 || sent[0].path != c.path {
				t.Fatalf("%s's %s sent GitHub %+v, want one %s", account, operation, sent, c.path)
			}
		}
		rig.github.reset()
	}
}

// TestAppOperationsRefuseABodyThatNamesMoreThanItsOperation: a body naming a URL, an App id, a
// header, a permission map or a payload to sign, any field the body does not declare, an argument
// another operation takes, an argument out of its range or form, an operation the broker does not
// make, and a body that is not one JSON object are each 400 APP_OPERATION_INVALID, with nothing
// signed and nothing sent. The control, the same operation's own body, reaches GitHub. Named
// revert: decode the body without refusing unknown fields (readJSON), and the URL row is sent.
// If this test fails because it is brittle, delete it.
func TestAppOperationsRefuseABodyThatNamesMoreThanItsOperation(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{})
	signed := len(rig.kms.Asked())
	for _, body := range []string{
		`{"operation":"getApp","url":"https://attacker.example/app"}`,
		`{"operation":"getApp","app_id":"654321"}`,
		`{"operation":"getApp","headers":{"Authorization":"Bearer forged"}}`,
		`{"operation":"listInstallations","page":1,"per_page":1,"permissions":{"contents":"write"}}`,
		`{"operation":"getApp","payload":"eyJhbGciOiJSUzI1NiJ9.e30"}`,
		`{"operation":"getApp","signing_payload":"e30"}`,
		`{"operation":"getApp","path":"/app/installations/7/access_tokens"}`,
		`{"operation":"getApp","method":"POST"}`,
		`{"operation":"getApp","page":1}`,
		`{"operation":"getInstallation","installation_id":7,"delivery_id":9}`,
		`{"operation":"listInstallations","page":0,"per_page":1}`,
		`{"operation":"listInstallations","page":1,"per_page":101}`,
		`{"operation":"listInstallations","page":1}`,
		`{"operation":"getInstallation","installation_id":-7}`,
		`{"operation":"getInstallation","installation_id":"7"}`,
		`{"operation":"getInstallation"}`,
		`{"operation":"getRepositoryInstallation","owner":"acme/../../app","repo":"widgets"}`,
		`{"operation":"getRepositoryInstallation","owner":"acme","repo":".."}`,
		`{"operation":"getRepositoryInstallation","owner":"acme","repo":"widgets/../../app/hook/config"}`,
		`{"operation":"listHookDeliveries","per_page":100,"cursor":"v1 8"}`,
		`{"operation":"listHookDeliveries","per_page":100,"cursor":"` + strings.Repeat("a", 257) + `"}`,
		`{"operation":"listHookDeliveries"}`,
		`{"operation":"redeliverHookDelivery","delivery_id":0}`,
		`{"operation":"createAccessToken","installation_id":7}`,
		`{"operation":"getHookDeliveries"}`,
		`{}`,
		`{"operation":"getApp"} {"operation":"redeliverHookDelivery","delivery_id":9}`,
		`[{"operation":"getApp"}]`,
	} {
		if status, answered := rig.post(t, dispatchAccount, body); status != http.StatusBadRequest || !strings.Contains(answered, `"APP_OPERATION_INVALID"`) {
			t.Fatalf("POST %s = %d %s, want 400 APP_OPERATION_INVALID", body, status, answered)
		}
	}
	if sent := rig.github.requests(); len(sent) != 0 {
		t.Fatalf("refused bodies sent GitHub %+v, want nothing", sent)
	}
	if asked := len(rig.kms.Asked()); asked != signed {
		t.Fatalf("refused bodies had Cloud KMS sign %d times, want none", asked-signed)
	}
	if status, answered := rig.post(t, dispatchAccount, `{"operation":"getApp"}`); status != http.StatusOK || answered != appBodies["GET /app"].body {
		t.Fatalf("the control, getApp's own body, = %d %s, want GitHub's answer", status, answered)
	}
	if status, answered := rig.post(t, dispatchAccount, `{"operation":"listHookDeliveries","per_page":100,"cursor":"v1_8&per_page=1"}`); status != http.StatusOK {
		t.Fatalf("a cursor holding & = %d %s, want GitHub's answer", status, answered)
	}
	if sent := rig.github.requests(); len(sent) != 2 || sent[1].query != "cursor=v1_8%26per_page%3D1&per_page=100" {
		t.Fatalf("a cursor holding & sent GitHub %+v, want it as the one cursor value beside per_page=100", sent)
	}
}

// TestAppOperationsCarryGitHubsRefusalAsGitHubsAnswer: GitHub's 404 and its rate-limited 403 reach
// the caller as GitHub's own answers, body byte for byte and the rate headers kept, marked as
// GitHub's (wire.HeaderUpstream); the broker's own refusal of the same status carries no such
// mark and its own code, so the two are told apart. Named revert: leave the answer unnoted as
// carried (answer.Recorder.NoteCarried), and GitHub's 404 gains the broker's answer_id.
func TestAppOperationsCarryGitHubsRefusalAsGitHubsAnswer(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{})
	const notFound = `{"message":"Not Found","documentation_url":"https://docs.github.com/rest/apps/apps#get-an-installation-for-the-authenticated-app","status":"404"}`
	const limited = `{"message":"API rate limit exceeded for installation ID 7.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api","status":"403"}`
	rig.github.answerOnce("GET /app/installations/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, notFound)
	})
	rig.github.answerOnce("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.Header().Set("X-RateLimit-Remaining", "0")
		w.Header().Set("X-RateLimit-Reset", "1700003600")
		w.Header().Set("Retry-After", "60")
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, limited)
	})
	client := rig.client(t, dispatchAccount)
	missing, err := client.GetInstallation(testContext(), 7)
	if err != nil || missing.Status != http.StatusNotFound || string(missing.Body) != notFound {
		t.Fatalf("GitHub's 404 = %+v, %v; want it carried as it came", missing, err)
	}
	spent, err := client.ListInstallations(testContext(), 1, 100)
	if err != nil || spent.Status != http.StatusForbidden || string(spent.Body) != limited ||
		spent.Header.Get("X-RateLimit-Remaining") != "0" || spent.Header.Get("Retry-After") != "60" || spent.Header.Get(wire.HeaderUpstream) != wire.UpstreamGitHub {
		t.Fatalf("GitHub's rate-limited 403 = %+v, %v; want it carried with its rate headers and marked as GitHub's", spent, err)
	}
	_, err = rig.client(t, appDaemonAccount).RedeliverHookDelivery(testContext(), 9)
	refusedAs(t, "the broker's own 403", err, http.StatusForbidden, "APP_OPERATION_NOT_PERMITTED")
}

// TestAppOperationsSendARedeliveryOnceAndAReadAgainOnARefusedReusedToken: GitHub's 401 to a JSON
// Web Token Cloud KMS signed earlier sends a read once more with a new one, which the caller is
// answered, while a redelivery is sent once, its 401 carried as it came, and the operation after
// it signs a new token. Named revert: resend a request marked Once (secrets.AppRequest), and the
// redelivery reaches GitHub twice.
func TestAppOperationsSendARedeliveryOnceAndAReadAgainOnARefusedReusedToken(t *testing.T) {
	t.Parallel()
	unauthorized := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"message":"A JSON web token could not be decoded","status":"401"}`)
	}
	t.Run("a read", func(t *testing.T) {
		t.Parallel()
		rig := newAppOpsRig(t, appOpsSetup{})
		signed := len(rig.kms.Asked())
		rig.github.answerOnce("GET /app/installations/7", unauthorized)
		answered, err := rig.client(t, dispatchAccount).GetInstallation(testContext(), 7)
		if err != nil || answered.Status != http.StatusOK {
			t.Fatalf("a read GitHub refused the reused token for = %+v, %v; want the answer to its second sending", answered, err)
		}
		sent := rig.github.requests()
		if len(sent) != 2 || len(rig.kms.Asked()) != signed+1 {
			t.Fatalf("a read sent GitHub %d requests with Cloud KMS signing %d tokens, want two requests and one new token", len(sent), len(rig.kms.Asked())-signed)
		}
	})
	t.Run("a read whose new token Cloud KMS refuses", func(t *testing.T) {
		t.Parallel()
		rig := newAppOpsRig(t, appOpsSetup{})
		rig.github.answerOnce("GET /app/installations/7", unauthorized)
		rig.kms.Refuse(codes.PermissionDenied)
		answered, err := rig.client(t, dispatchAccount).GetInstallation(testContext(), 7)
		if err != nil || answered.Status != http.StatusUnauthorized || answered.Header.Get(wire.HeaderUpstream) != wire.UpstreamGitHub {
			t.Fatalf("a read whose new token Cloud KMS refuses = %+v, %v; want GitHub's 401 carried", answered, err)
		}
		if sent := rig.github.requests(); len(sent) != 1 {
			t.Fatalf("a read whose new token Cloud KMS refuses sent GitHub %v, want one request", sent)
		}
	})
	t.Run("a redelivery", func(t *testing.T) {
		t.Parallel()
		rig := newAppOpsRig(t, appOpsSetup{})
		signed := len(rig.kms.Asked())
		rig.github.answerOnce("POST /app/hook/deliveries/9/attempts", unauthorized)
		client := rig.client(t, dispatchAccount)
		answered, err := client.RedeliverHookDelivery(testContext(), 9)
		if err != nil || answered.Status != http.StatusUnauthorized {
			t.Fatalf("a redelivery GitHub refused the reused token for = %+v, %v; want GitHub's 401 carried", answered, err)
		}
		if sent := rig.github.requests(); len(sent) != 1 || len(rig.kms.Asked()) != signed {
			t.Fatalf("a redelivery sent GitHub %d requests with Cloud KMS signing %d tokens, want one request and none", len(sent), len(rig.kms.Asked())-signed)
		}
		if _, err := client.GetApp(testContext()); err != nil {
			t.Fatal(err)
		}
		if sent := rig.github.requests(); len(sent) != 2 || len(rig.kms.Asked()) != signed+1 {
			t.Fatalf("the operation after a refused redelivery signed %d tokens, want one new token", len(rig.kms.Asked())-signed)
		}
	})
}

// TestAppOperationsSendNothingAgainThatGitHubRefused: a github-app source's operation signs a new
// token for each operation, so GitHub's 401 to a read and to a redelivery each reach the caller as
// GitHub's answer, its body as it came and marked as GitHub's, after the one request. Named
// revert: send a request GitHub answered 401 once more (secrets.GitHubApp.AppOperation), and each
// row reaches GitHub twice.
func TestAppOperationsSendNothingAgainThatGitHubRefused(t *testing.T) {
	t.Parallel()
	const unauthorized = `{"message":"A JSON web token could not be decoded","status":"401"}`
	for _, c := range []appCall{appCallNamed(t, wire.AppOperationGetInstallation), appCallNamed(t, wire.AppOperationRedeliverHookDelivery)} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, appOpsSetup{secretType: policy.TypeGitHubApp})
			rig.github.answerOnce(c.method+" "+c.path, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = io.WriteString(w, unauthorized)
			})
			answered, err := c.call(rig.client(t, dispatchAccount))
			if err != nil || answered.Status != http.StatusUnauthorized || string(answered.Body) != unauthorized || answered.Header.Get(wire.HeaderUpstream) != wire.UpstreamGitHub {
				t.Fatalf("%s GitHub answered 401 = %+v, %v; want GitHub's 401 carried", c.name, answered, err)
			}
			if sent := rig.github.requests(); len(sent) != 1 {
				t.Fatalf("%s GitHub answered 401 sent GitHub %v, want one request", c.name, sent)
			}
		})
	}
}

// TestAppOperationsReportAnIncompleteAnswerAsTheBrokersRefusal: an answer GitHub cut off, one past
// wire.AppOperationAnswerLimit, a request GitHub gave no answer to and a new binding's check that
// GitHub gave no answer to are each the broker's own 502, never a part of GitHub's answer; the
// redelivery GitHub gave no answer to was sent once, and the operation whose check went unanswered
// was not sent. Named revert: answer that check's failure as Cloud KMS's (503 KMS_UNAVAILABLE), and
// its row fails.
func TestAppOperationsReportAnIncompleteAnswerAsTheBrokersRefusal(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{})
	rig.github.answerOnce("GET /app/installations/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":7,`)
	})
	rig.github.answerOnce("GET /app/hook/deliveries/9", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(bytes.Repeat([]byte(" "), wire.AppOperationAnswerLimit+1))
	})
	rig.github.answerOnce("POST /app/hook/deliveries/9/attempts", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	client := rig.client(t, dispatchAccount)
	_, err := client.GetInstallation(testContext(), 7)
	refusedAs(t, "an answer GitHub cut off", err, http.StatusBadGateway, "GITHUB_ANSWER_INCOMPLETE")
	_, err = client.GetHookDelivery(testContext(), 9)
	refusedAs(t, "an answer past the limit", err, http.StatusBadGateway, "GITHUB_ANSWER_INCOMPLETE")
	_, err = client.RedeliverHookDelivery(testContext(), 9)
	refusedAs(t, "a redelivery GitHub gave no answer to", err, http.StatusBadGateway, "UPSTREAM_UNAVAILABLE")
	posts := 0
	for _, sent := range rig.github.requests() {
		if sent.method == http.MethodPost {
			posts++
		}
	}
	if posts != 1 {
		t.Fatalf("the redelivery GitHub gave no answer to was sent %d times, want once", posts)
	}

	unchecked := newAppOpsRig(t, appOpsSetup{unchecked: true})
	unchecked.github.answerOnce("GET /app", func(w http.ResponseWriter, _ *http.Request) {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			conn.Close()
		}
	})
	_, err = unchecked.client(t, dispatchAccount).GetInstallation(testContext(), 7)
	refusedAs(t, "an operation whose new binding's check GitHub gave no answer to", err, http.StatusBadGateway, "APP_JWT_UNSIGNED")
	if sent := unchecked.github.requests(); len(sent) != 1 || sent[0].method != http.MethodGet || sent[0].path != "/app" {
		t.Fatalf("an operation whose new binding's check GitHub gave no answer to sent GitHub %v, want the check's GET /app alone", sent)
	}
}

// TestAppOperationsRefuseABindingTheyCannotMakeBeforeGitHub: a caller BROKER_GITHUB_APP_OPERATIONS
// binds to nothing, a binding whose source names another App, one whose source the policy does not
// serve, a github-app-kms source BROKER_KMS_APP_SECRETS binds to another key version, and a Cloud
// KMS that refuses to sign are each the broker's refusal, with nothing sent to GitHub; the key
// version row has Cloud KMS sign nothing either. Named revert: sign without the key-version
// binding (secrets.GitHubApp.boundKeyVersion), and that row reaches GitHub.
func TestAppOperationsRefuseABindingTheyCannotMakeBeforeGitHub(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		bindings   map[string]appops.Binding
		keyVersion string
		refuse     bool
		status     int
		code       string
	}{
		{"no binding", map[string]appops.Binding{}, "", false, http.StatusServiceUnavailable, "APP_OPERATIONS_UNBOUND"},
		{"another App", map[string]appops.Binding{"dispatch": {Source: appSource, AppID: "654321"}}, "", false, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH"},
		{"an unserved source", map[string]appops.Binding{"dispatch": {Source: "OTHER_APP", AppID: appID}}, "", false, http.StatusServiceUnavailable, "APP_SOURCE_UNSERVED"},
		{"another key version", nil, policytest.FixtureKMSKeyVersion + "0", false, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH"},
		{"Cloud KMS refusing", nil, "", true, http.StatusServiceUnavailable, "KMS_UNAVAILABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, appOpsSetup{bindings: row.bindings, keyVersion: row.keyVersion, unchecked: true})
			if row.refuse {
				rig.kms.Refuse(codes.PermissionDenied)
			}
			_, err := rig.client(t, dispatchAccount).GetApp(testContext())
			refusedAs(t, "getApp with "+row.name, err, row.status, row.code)
			if sent := rig.github.requests(); len(sent) != 0 {
				t.Fatalf("getApp with %s sent GitHub %+v, want nothing", row.name, sent)
			}
			if asked := rig.kms.Asked(); row.keyVersion != "" && len(asked) != 0 {
				t.Fatalf("getApp with %s had Cloud KMS sign %d times, want none", row.name, len(asked))
			}
		})
	}
}

// TestAppOperationsHoldAScopedAccountToItsRepositories: the daemons' account, scoped to
// acme/widgets and every repository of ada, reaches GitHub for those, letter case aside, and is
// refused 403 APP_REPOSITORY_NOT_PERMITTED for acme/gadgets, with nothing signed or sent. Dispatch,
// whose account names no repositories, reaches GitHub for acme/gadgets as
// before. Named revert: drop the repository check from the route, and acme/gadgets reaches GitHub
// for the daemons.
func TestAppOperationsHoldAScopedAccountToItsRepositories(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{daemonRepositories: []string{"acme/widgets", "ada/*"}})
	daemon := rig.client(t, appDaemonAccount)
	for _, repository := range [][2]string{{"acme", "widgets"}, {"ACME", "Widgets"}, {"ada", "notes"}} {
		before := len(rig.github.requests())
		answered, err := daemon.GetRepositoryInstallation(testContext(), repository[0], repository[1])
		if err != nil || answered.Header.Get(wire.HeaderUpstream) != wire.UpstreamGitHub {
			t.Fatalf("the scoped daemons asking for %s/%s = %+v, %v; want GitHub's answer", repository[0], repository[1], answered, err)
		}
		if sent := rig.github.requests()[before:]; len(sent) != 1 || sent[0].path != "/repos/"+repository[0]+"/"+repository[1]+"/installation" {
			t.Fatalf("the scoped daemons asking for %s/%s sent GitHub %v, want its one request", repository[0], repository[1], sent)
		}
	}

	before, signed := len(rig.github.requests()), len(rig.kms.Asked())
	_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedAs(t, "the scoped daemons asking for acme/gadgets", err, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED")
	if sent := rig.github.requests()[before:]; len(sent) != 0 || len(rig.kms.Asked()) != signed {
		t.Fatalf("the refused acme/gadgets sent GitHub %v with %d new Cloud KMS signatures, want neither", sent, len(rig.kms.Asked())-signed)
	}

	for _, account := range []string{dispatchAccount} {
		before := len(rig.github.requests())
		if _, err := rig.client(t, account).GetRepositoryInstallation(testContext(), "acme", "gadgets"); err != nil {
			t.Fatalf("%s, unscoped, asking for acme/gadgets = %v; want GitHub's answer", account, err)
		}
		if sent := rig.github.requests()[before:]; len(sent) != 1 {
			t.Fatalf("%s, unscoped, asking for acme/gadgets sent GitHub %v, want its one request", account, sent)
		}
	}
}
