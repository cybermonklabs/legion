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
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	appDaemonAccount = "system:serviceaccount:legion-system:example-daemond"
	appProofAccount  = "system:serviceaccount:example-ns:example-answer-loop-proof"
	appSource        = "APP_SOURCE"
	appID            = "123456"
	appAudience      = "legion-broker-app-operations"
)

type appSeen struct{ method, path, query, bearer string }

func (s appSeen) String() string { return s.method + " " + s.path + "?" + s.query }

type appGitHub struct {
	server *httptest.Server
	mu     sync.Mutex
	seen   []appSeen
	queued map[string][]http.HandlerFunc
}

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

func (g *appGitHub) answerOnce(route string, handler http.HandlerFunc) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queued[route] = append(g.queued[route], handler)
}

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

type appOpsRig struct {
	url    string
	issuer *oidctest.Issuer
	key    *oidctest.Key
	github *appGitHub
	kms    *kmssigntest.Server
}

type appOpsSetup struct {
	secretType         string
	bindings           map[string]appops.Binding
	unchecked          bool
	keyVersion         string
	daemonRepositories []string
	log                *slog.Logger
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
		Callers:       []identity.CallerVerifier{kubernetesCaller(t, issuer.URL(), appAudience)},
		Proof:         &proof.Verifier{Skew: time.Minute},
		AppOperations: &appops.Executor{Policy: current, Store: store, GitHub: githubApp, Bindings: bindings, Log: setup.log},
	})
	return &appOpsRig{url: server.URL, issuer: issuer, key: signing, github: github, kms: kms}
}

func (r *appOpsRig) token(t *testing.T, account string) string {
	t.Helper()
	claims := r.issuer.Claims(account, appAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(30 * time.Minute).Unix()
	return r.issuer.Mint(t, r.key, claims)
}

type bearer string

func (b bearer) Read() (string, error) { return string(b), nil }

func (r *appOpsRig) client(t *testing.T, account string) *cipherappops.Client {
	t.Helper()
	client := cipherappops.New(r.url, bearer(r.token(t, account)))
	client.HTTP.Transport = oidc.NewArmedTransport(client.HTTP.Transport, testwait.BoundArm(t), client.HTTP.Timeout)
	client.HTTP.Timeout = 0
	return client
}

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

func refusedAs(t *testing.T, what string, err error, status int, code string) {
	t.Helper()
	var refused *cipherappops.RefusedError
	if !errors.As(err, &refused) || refused.Status != status || refused.Code != code {
		t.Fatalf("%s = %v, want the broker's %d %s", what, err, status, code)
	}
}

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

func testContext() context.Context { return context.Background() }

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

// lockedBuffer is a log destination the server's goroutines write to while the test reads it.
type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// TestAppOperationsWriteTheRefusalOfAnAnswerTheyCannotCarry: a 429 GitHub gives an App operation is
// written as github_quota_refusal under the App's budget and the App, from its status and headers,
// though its body was cut off or passed the relay limit and the broker carries none of it; each also
// writes github_quota_inspection_gap, since its body was not read whole.
func TestAppOperationsWriteTheRefusalOfAnAnswerTheyCannotCarry(t *testing.T) {
	t.Parallel()
	logs := &lockedBuffer{}
	rig := newAppOpsRig(t, appOpsSetup{log: slog.New(slog.NewJSONHandler(logs, nil))})
	rig.github.answerOnce("GET /app/installations/7", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Ratelimit-Resource", "core")
		w.Header().Set("Retry-After", "30")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, `{"message":"You have exceeded`)
	})
	rig.github.answerOnce("GET /app/hook/deliveries/9", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Ratelimit-Resource", "core")
		w.Header().Set("X-Ratelimit-Remaining", "0")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write(bytes.Repeat([]byte(" "), wire.AppOperationAnswerLimit+1))
	})
	client := rig.client(t, dispatchAccount)
	_, err := client.GetInstallation(testContext(), 7)
	refusedAs(t, "a 429 GitHub cut off", err, http.StatusBadGateway, "GITHUB_ANSWER_INCOMPLETE")
	_, err = client.GetHookDelivery(testContext(), 9)
	refusedAs(t, "a 429 past the limit", err, http.StatusBadGateway, "GITHUB_ANSWER_INCOMPLETE")
	if sent := rig.github.requests(); len(sent) != 2 {
		t.Fatalf("GitHub was sent %v, want the two operations once each", sent)
	}
	var classes []string
	gaps := 0
	for line := range strings.Lines(logs.String()) {
		var written struct {
			Msg, Installation, App, Resource, Class string
		}
		if err := json.Unmarshal([]byte(line), &written); err != nil {
			t.Fatalf("the broker wrote %q: %v", line, err)
		}
		switch written.Msg {
		case githubrate.QuotaRefusalMsg:
			classes = append(classes, written.Class)
		case githubrate.QuotaInspectionGapMsg:
			gaps++
		default:
			continue
		}
		if written.Installation != githubrate.AppKey(appID) || written.App != appID || written.Resource != githubrate.Core {
			t.Errorf("the broker wrote %q; want it under installation %s, app %s and resource core", line, githubrate.AppKey(appID), appID)
		}
	}
	if !slices.Equal(classes, []string{"secondary", "primary"}) || gaps != 2 {
		t.Errorf("the broker wrote refusals of classes %v and %d gap lines; want secondary (Retry-After) and primary (none remaining), and two gaps:\n%s", classes, gaps, logs.String())
	}
}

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

// A person and a service are refused where this route looks its caller up, before any binding:
// 403 ACCOUNT_NOT_LISTED, with no request to GitHub and no new signature. The person presents the
// credential a person holds, a Google identity token whose verified email is their own address,
// which does name an account; the service presents the ServiceAccount token of the account it
// runs as, and the same token is admitted as that service on a route that takes services, so it
// is a service here and not a workload named one. The listed App caller is the positive control.
//
// What each check shows. The status and code of a refused answer are what catch an unintended
// admission, since an admitted caller gets GitHub's answer. The count of requests the GitHub
// stand saw catches work sent to GitHub behind a 403. The Cloud KMS count shows only that no
// extra mint happened: the broker reuses the App token the binding check already signed
// (secrets/githubapp_kms.go, kmsJWT holds it for eight minutes), so an admitted caller moves that
// count by nothing, and the check that it is not zero is what says the counter counts. The one
// request's bearer carries the App's id as its iss, which is what shows the admitted operation
// went out as the App. No failure here prints a token or a header that carries one.
//
// This route has one admission path and no converted one in this change: appOperation reads no
// policy snapshot, so these denials under a converted policy are not driven here and that half
// stays unverified.
func TestAppOperationsRefuseAPersonAndAServiceAtAdmission(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	github := newAppGitHub(t)
	value := policytest.TypeValue(policy.TypeGitHubAppKMS)
	store := memory.New(policytest.TypeSecret(appSource, policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, value))
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(
		`{"name": "GITHUB_READ", "source": "`+appSource+`", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`))
	githubApp := secrets.GitHubApp{Base: github.server.URL, KMS: &secrets.KMS{Signers: kms.Client()},
		KMSKeyVersions: map[string]string{appSource: policytest.FixtureKMSKeyVersion}}
	if err := githubApp.CheckValue(t.Context(), appSource, policy.TypeGitHubAppKMS, value); err != nil {
		t.Fatalf("check the github-app-kms binding: %v", err)
	}
	github.reset()

	directory := oidctest.New(t)
	directoryKey := directory.PublishKey(t, "app-operations-google-key")
	keys, err := oidc.NewKeys(t.Context(), directory.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	if err != nil {
		t.Fatalf("oidc.NewKeys for Google: %v", err)
	}
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.APIAccounts[inCluster(appDaemonAccount)] = ciphertest.Caller(t, "legion-daemond")
		d.Callers = append(d.Callers, googleCaller(t, directory.URL(), keys, machineAudience))
		d.AppOperations = &appops.Executor{Policy: current, Store: store, GitHub: githubApp,
			Bindings: map[string]appops.Binding{"legion-daemond": {Source: appSource, AppID: appID}}}
	})
	ask := func(bearer string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodPost, cipherappops.Path, map[string]string{"Authorization": "Bearer " + bearer},
			map[string]any{"operation": wire.AppOperationGetApp})
	}

	const person = "ada@example.com"
	claims := directory.Claims("sub-"+person, machineAudience)
	claims["email"], claims["email_verified"] = person, true
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(20 * time.Minute).Unix()
	personToken := directory.Mint(t, directoryKey, claims)
	serviceToken := ts.accountToken(t, daemonAccount, "daemon-pod", 20*time.Minute)
	// The same account and the same token, admitted as a service on a route that takes services.
	if status, body := ts.releasePodSessions(t, serviceToken, map[string]any{"sessions": []string{"not-registered"}}); status != http.StatusOK {
		t.Fatalf("the service route answered %d %s for %s; want the admission that makes it a service here", status, body, daemonAccount)
	}

	signed := len(kms.Asked())
	if signed == 0 {
		t.Fatal("the binding check asked Cloud KMS for no signature, so its count says nothing about what follows")
	}
	for _, row := range []struct{ what, token string }{
		{"a person's own Google identity token", personToken},
		{"the service's own ServiceAccount token", serviceToken},
	} {
		status, body := ask(row.token)
		if status != http.StatusForbidden || decode[wireError](t, body).Code != "ACCOUNT_NOT_LISTED" {
			t.Fatalf("%s answered %d %s, want 403 ACCOUNT_NOT_LISTED where the route looks its caller up", row.what, status, body)
		}
	}
	if sent := github.requests(); len(sent) != 0 {
		t.Fatalf("a refused caller sent GitHub %d requests, %v; want none", len(sent), sentRoutes(sent))
	}
	if asked := len(kms.Asked()); asked != signed {
		t.Fatalf("a refused caller had Cloud KMS sign %d more times; want none", asked-signed)
	}

	status, body := ask(ts.accountToken(t, appDaemonAccount, "", 20*time.Minute))
	if status != http.StatusOK {
		t.Fatalf("the listed App caller answered %d %s, want GitHub's answer to its operation", status, body)
	}
	sent := github.requests()
	if len(sent) != 1 || sent[0].method != http.MethodGet || sent[0].path != "/app" {
		t.Fatalf("the listed App caller sent GitHub %d requests, %v; want one GET /app", len(sent), sentRoutes(sent))
	}
	if issuer := jwtIssuer(t, sent[0].bearer); issuer != appID {
		t.Fatalf("the operation the stand saw carried a bearer whose iss is %q; want the App's id %s", issuer, appID)
	}
}

// sentRoutes names each request a stand saw by its method and path alone: an appSeen also holds
// the bearer that was sent, which no failure of this file prints.
func sentRoutes(sent []appSeen) []string {
	routes := make([]string, 0, len(sent))
	for _, one := range sent {
		routes = append(routes, one.method+" "+one.path)
	}
	return routes
}
