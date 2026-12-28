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
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/ghrequest"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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
	url     string
	issuer  *oidctest.Issuer
	key     *oidctest.Key
	github  *appGitHub
	kms     *kmssigntest.Server
	records *appRecorder
	// raise commits another process's raise of the profile generation, which leaves the rig's own
	// process behind the head, and closeDatabase takes the policy's database away.
	raise         func()
	closeDatabase func()
}

// appRecorder is the decision writer the rig gives the route: every decision the route makes, in
// the order it made them, so a test reads what was decided and what was not.
type appRecorder struct {
	mu      sync.Mutex
	records []ghrequest.Record
}

func (r *appRecorder) Record(rec ghrequest.Record) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec)
}

func (r *appRecorder) all() []ghrequest.Record {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.records)
}

// appBinding is the binding profile the conversion writes for caller, the one profile row of the
// credential that carries a BindingAppID.
func appBinding(caller string) string { return appSource + ".app-operations." + caller }

// appRepositoryCondition is the condition the conversion puts on an account's app-operation
// permits from that account's BROKER_GITHUB_APP_REPOSITORIES patterns: owner/name as ==, owner/*
// as in GitHubAccount, read only where the operation names a repository.
func appRepositoryCondition(patterns []string) string {
	tests := make([]string, len(patterns))
	for i, pattern := range patterns {
		if owner, name, _ := strings.Cut(pattern, "/"); name == "*" {
			tests[i] = `context.target.repository in GitHubAccount::"` + owner + `"`
		} else {
			tests[i] = `context.target.repository == GitHubRepository::"` + pattern + `"`
		}
	}
	return "(if context.target has repository then (" + strings.Join(tests, " || ") + ") else true)"
}

// appPermit is one converted app-operation permit: this account, at the automatic kind, on this
// binding profile, with its account's repository condition where it has one.
func appPermit(id, account, profile string, patterns []string) policyrev.PolicyRow {
	text := `permit (principal == Workload::"` + account + `", action == Action::"app-operation", resource == Profile::"` + profile +
		`") when { context.decision == "automatic" }`
	if len(patterns) != 0 {
		text += " when { " + appRepositoryCondition(patterns) + " }"
	}
	return policyrev.PolicyRow{ID: id, Effect: "permit", Credentials: []string{appSource}, Text: text + ";"}
}

type appOpsSetup struct {
	secretType string
	unchecked  bool
	keyVersion string
	// bindingAppID is the App id the binding profiles carry; "" is the App the stored value names.
	bindingAppID string
	// unbound leaves the policy store with no binding profile at all, as it is for a caller
	// BROKER_GITHUB_APP_OPERATIONS never named.
	unbound bool
	// noPermit keeps the binding profiles and writes no app-operation permit, as it is after an
	// owner removes the caller's permit.
	noPermit bool
	// daemonRepositories is the repository patterns on the daemons' account's permit; none leaves
	// that permit with no repository condition.
	daemonRepositories []string
	// project is the credential's Dispatch project tag, which the App operations never read.
	project string
	// extra is written beside the converted rows, as an owner's own change is.
	extra []policyrev.PolicyRow
	// decide replaces the route's decision, which is how a control puts another check in Cedar's
	// place; production leaves it nil.
	decide appops.Decision
	// noRows leaves the policy store with no row of any kind, which is an unconverted store: the
	// settings decide, by the rules of the release before this one.
	noRows bool
	// emptyConversion records a conversion that wrote no row. Such a store has converted, so the
	// new rule decides it and refuses every operation no permit names.
	emptyConversion bool
	// settings is BROKER_GITHUB_APP_OPERATIONS and BROKER_GITHUB_APP_REPOSITORIES as the
	// deployment still carries them, which only an unconverted store reads.
	settings appops.Legacy
	// unreadable has the store answer no value, at the load or to the executor, as a store whose
	// reads fail does; the policy still lists it as it stands and serves its secrets.
	unreadable bool
}

// appRows is the policy store after the github-apps conversion of one App credential bound to both
// App-operations callers.
func appRows(t *testing.T, setup appOpsSetup, secretType string) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme", "ada"}, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	if setup.noRows {
		return policyrev.Rows{}
	}
	rows := policyrev.Rows{Credentials: []policyrev.CredentialRow{{
		Name: appSource, StoreID: policytest.Source(appSource),
		Attributes: policyrev.CredentialAttributes{
			Kind: policy.TypeGitHubApp, Owner: policy.OwnerShared, Tier: policy.TierAgent, Project: setup.project,
			Accounts: []string{"acme", "ada"}, AppID: appID, Legacy: map[string]string{policy.TagType: secretType},
		},
	}}}
	if setup.unbound {
		return policyrev.Rows{Credentials: rows.Credentials, Policies: setup.extra}
	}
	bindingAppID := cmp.Or(setup.bindingAppID, appID)
	for _, caller := range []string{"dispatch", "legion-daemond"} {
		rows.Profiles = append(rows.Profiles, policyrev.ProfileRow{
			Name: appBinding(caller), Credential: appSource, GitHub: github, BindingAppID: bindingAppID,
		})
	}
	if !setup.noPermit {
		rows.Policies = append(rows.Policies,
			appPermit("converted/"+appSource+"/app-operation/dispatch/1", dispatchAccount, appBinding("dispatch"), nil),
			appPermit("converted/"+appSource+"/app-operation/legion-daemond/1", appDaemonAccount, appBinding("legion-daemond"), setup.daemonRepositories))
	}
	rows.Policies = append(rows.Policies, setup.extra...)
	return rows
}

// appRowSource is the policy source the rig gives the loader: these rows, already converted, so
// every load reads them and converts nothing.
type appRowSource struct{ rows policyrev.Rows }

func (s appRowSource) At(context.Context, int64) (policy.CredentialPolicies, error) {
	return s.Of(1, s.rows)
}

func (s appRowSource) Of(revision int64, rows policyrev.Rows) (policy.CredentialPolicies, error) {
	return cedarpolicy.NewSnapshot(revision, rows)
}

func (s appRowSource) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	return nil, nil
}

func newAppOpsRig(t *testing.T, setup appOpsSetup) *appOpsRig {
	t.Helper()
	secretType := setup.secretType
	if secretType == "" {
		secretType = policy.TypeGitHubAppKMS
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	kms := kmssigntest.Start(t)
	kms.AddVersion(policytest.FixtureKMSKeyVersion, key)
	github := newAppGitHub(t)
	value := policytest.TypeValue(secretType)
	var store secretstore.Store = memory.New(policytest.TypeSecret(appSource, policy.OwnerShared, policy.TierAgent, secretType, value))
	if setup.unreadable {
		store = secretstoretest.Failing{Store: store, ReadErr: errors.New("the store is unavailable")}
	}
	loader := policytest.Loader(store)
	file := policytest.ProfilesFile()
	if setup.noRows {
		// Before a conversion the profiles file is what serves the App (appops' servedApp), so it has
		// the entry of the release before this one's rig.
		file = policytest.ProfilesFile(`{"name": "GITHUB_READ", "source": "` + appSource + `", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`)
	}
	loader.Profiles = policytest.Profiles(t, file)
	loader.Policies = appRowSource{rows: appRows(t, setup, secretType)}
	if setup.emptyConversion {
		loader.Converted = func(context.Context) (bool, error) { return true, nil }
	}
	database := storetest.Open(t)
	current := policytest.Bound(t, loader, database, nil)
	// Which rule this rig is on is said here and checked here. An App operation is decided by the
	// settings or by the policy store, and a case that slipped from one to the other would go on
	// passing while it tested the other rule.
	if unconverted := current.Get().Unconverted(); unconverted != (setup.noRows && !setup.emptyConversion) {
		t.Fatalf("the rig's set answers Unconverted() %t; the setup says %t, and a case must not change rule without saying so", unconverted, setup.noRows && !setup.emptyConversion)
	}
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
	records := &appRecorder{}
	api.Register(mux, api.Deps{
		PublicURL: server.URL,
		APIAccounts: map[identity.Account]api.Account{
			inCluster(dispatchAccount):  appCaller(t, "dispatch", dispatchAccount),
			inCluster(appDaemonAccount): appCaller(t, "legion-daemond", appDaemonAccount),
			inCluster(listenerAccount):  appCaller(t, listenerCaller, listenerAccount),
			inCluster(reviewAccount):    appCaller(t, reviewCaller, reviewAccount),
		},
		Callers: []identity.CallerVerifier{kubernetesCaller(t, issuer.URL(), appAudience)},
		Proof:   &proof.Verifier{Skew: time.Minute},
		AppOperations: &appops.Route{
			Policy:    current,
			Decisions: records,
			Executor:  &appops.Executor{GitHub: githubApp},
			Legacy:    setup.settings,
			Decide:    setup.decide,
		},
	})
	return &appOpsRig{url: server.URL, issuer: issuer, key: signing, github: github, kms: kms, records: records,
		raise: func() {
			next := loader
			next.Profiles = policytest.Profiles(t, policytest.NextGeneration(t, current, file))
			policytest.Bound(t, next, database, nil)
		},
		closeDatabase: database.Pool.Close}
}

// appCaller is the caller entry config.Load writes for one account: its name's powers and the
// account as BROKER_API_ACCOUNTS writes it, which is the Workload a converted permit names.
func appCaller(t *testing.T, name, account string) api.Account {
	t.Helper()
	caller := ciphertest.Caller(t, name)
	caller.Workload = account
	return caller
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

// appPatternCheck is the check the route made before the policy store decided it: the repository
// against the account's own patterns and nothing else. A build that keeps it in Cedar's place
// serves a repository a forbid names; every test that runs it must fail on it.
func appPatternCheck(patterns []string) appops.Decision {
	return func(_ *cedarpolicy.Snapshot, _ policy.Requester, _ record.Groups, _, _, repository string) ghrequest.Outcome {
		if repository != "" && len(patterns) != 0 {
			owner, _, _ := strings.Cut(repository, "/")
			inside := slices.ContainsFunc(patterns, func(p string) bool {
				return strings.EqualFold(p, repository) || strings.EqualFold(p, owner+"/*")
			})
			if !inside {
				return ghrequest.Outcome{Refusal: &ghrequest.Refusal{Reason: "none", Repositories: []string{strings.ToLower(repository)}}}
			}
		}
		return ghrequest.Outcome{Allowed: true}
	}
}

// refusedDecisionAs holds a refusal to the decision's own body: its code, its reason, the policies
// of that reason where the case names them, and a revision, which every decided refusal carries.
func refusedDecisionAs(t *testing.T, what string, err error, code, reason string, policies []string) {
	t.Helper()
	var refused *cipherappops.RefusedError
	if !errors.As(err, &refused) || refused.Status != http.StatusForbidden || refused.Code != code || refused.Reason != reason {
		t.Fatalf("%s = %v, want 403 %s with reason %s", what, err, code, reason)
	}
	if policies != nil && !slices.Equal(refused.Policies, policies) {
		t.Fatalf("%s named the policies %v, want %v", what, refused.Policies, policies)
	}
	if refused.Revision == "" || refused.Revision == "0" {
		t.Fatalf("%s named the revision %q, want the revision the broker decided at", what, refused.Revision)
	}
}

func TestAppOperationsRefuseABindingTheyCannotMakeBeforeGitHub(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		setup  appOpsSetup
		refuse bool
		code   string
	}{
		{"another App", appOpsSetup{bindingAppID: "654321", unchecked: true}, false, "APP_BINDING_MISMATCH"},
		{"another key version", appOpsSetup{keyVersion: policytest.FixtureKMSKeyVersion + "0", unchecked: true}, false, "APP_BINDING_MISMATCH"},
		{"Cloud KMS refusing", appOpsSetup{unchecked: true}, true, "KMS_UNAVAILABLE"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, row.setup)
			if row.refuse {
				rig.kms.Refuse(codes.PermissionDenied)
			}
			_, err := rig.client(t, dispatchAccount).GetApp(testContext())
			refusedAs(t, "getApp with "+row.name, err, http.StatusServiceUnavailable, row.code)
			if sent := rig.github.requests(); len(sent) != 0 {
				t.Fatalf("getApp with %s sent GitHub %+v, want nothing", row.name, sent)
			}
			if records := rig.records.all(); len(records) != 1 || !records[0].Allowed {
				t.Fatalf("getApp with %s recorded %+v, want the one decision that allowed it before signing refused it", row.name, records)
			}
		})
	}
}

// TestAppOperationsHoldAScopedAccountToItsRepositories asks for three cases: a repository inside
// its account's patterns, one outside them, and the inside one after an owner adds a forbid on the
// binding profile for it.
func TestAppOperationsHoldAScopedAccountToItsRepositories(t *testing.T) {
	t.Parallel()
	patterns := []string{"acme/widgets", "ada/*"}
	rig := newAppOpsRig(t, appOpsSetup{daemonRepositories: patterns})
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
	refusedDecisionAs(t, "the scoped daemons asking for acme/gadgets", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	if sent := rig.github.requests()[before:]; len(sent) != 0 || len(rig.kms.Asked()) != signed {
		t.Fatalf("the refused acme/gadgets sent GitHub %v with %d new Cloud KMS signatures, want neither", sent, len(rig.kms.Asked())-signed)
	}

	before = len(rig.github.requests())
	if _, err := rig.client(t, dispatchAccount).GetRepositoryInstallation(testContext(), "acme", "gadgets"); err != nil {
		t.Fatalf("dispatch, whose permit names no repository, asking for acme/gadgets = %v; want GitHub's answer", err)
	}
	if sent := rig.github.requests()[before:]; len(sent) != 1 {
		t.Fatalf("dispatch asking for acme/gadgets sent GitHub %v, want its one request", sent)
	}

	const forbidID = "team/widgets-no-app-operations"
	forbid := policyrev.PolicyRow{ID: forbidID, Effect: "forbid", Credentials: []string{appSource},
		Text: `forbid (principal, action == Action::"app-operation", resource == Profile::"` + appBinding("legion-daemond") +
			`") when { context.target has repository && context.target.repository == GitHubRepository::"acme/widgets" };`}
	forbidden := newAppOpsRig(t, appOpsSetup{daemonRepositories: patterns, extra: []policyrev.PolicyRow{forbid}})
	_, err = forbidden.client(t, appDaemonAccount).GetRepositoryInstallation(testContext(), "acme", "widgets")
	refusedDecisionAs(t, "acme/widgets after its owner forbids it", err, "APP_REPOSITORY_NOT_PERMITTED", "forbid", []string{forbidID})
	if sent := forbidden.github.requests(); len(sent) != 0 {
		t.Fatalf("the forbidden acme/widgets sent GitHub %v, want nothing", sent)
	}

	control := newAppOpsRig(t, appOpsSetup{daemonRepositories: patterns, extra: []policyrev.PolicyRow{forbid}, decide: appPatternCheck(patterns)})
	if _, err := control.client(t, appDaemonAccount).GetRepositoryInstallation(testContext(), "acme", "widgets"); err != nil {
		t.Fatalf("the control, the pattern check from before the conversion in Cedar's place, refused the forbidden acme/widgets: %v; it must serve it, or this test cannot fail on it", err)
	}
}

// TestAppOperationsRefuseACallerNoBindingProfileNames asks as an account that no permit names. No
// answer is 503 APP_OPERATIONS_UNBOUND: a caller the conversion bound to no App, and one whose
// permit an owner removed, are each refused by the decision itself.
func TestAppOperationsRefuseACallerNoBindingProfileNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		setup appOpsSetup
	}{
		{"no binding profile", appOpsSetup{unbound: true}},
		{"a binding profile no permit names", appOpsSetup{noPermit: true}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, row.setup)
			_, err := rig.client(t, dispatchAccount).GetApp(testContext())
			refusedDecisionAs(t, "getApp with "+row.name, err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
			if sent := rig.github.requests(); len(sent) != 0 {
				t.Fatalf("getApp with %s sent GitHub %+v, want nothing", row.name, sent)
			}
			bound := newAppOpsRig(t, appOpsSetup{})
			if _, err := bound.client(t, dispatchAccount).GetApp(testContext()); err != nil {
				t.Fatalf("the same caller with its own binding profile = %v; want the bound App's answer, which is what %s takes away", err, row.name)
			}
			// The control keeps the caller's binding profile, so its credential is served and the
			// decision is the one thing left that can refuse: with the pattern check from before
			// the conversion in its place the operation goes through. It cannot be run on the row
			// that holds no binding profile, where there is no App to sign as whatever decides, so
			// what that row proves is the code and the reason, which this control shows are the
			// decision's and not the route's own.
			control := newAppOpsRig(t, appOpsSetup{noPermit: true, decide: appPatternCheck(nil)})
			if _, err := control.client(t, dispatchAccount).GetApp(testContext()); err != nil {
				t.Fatalf("the control, the pattern check from before the conversion in Cedar's place over a caller whose binding profile is in the store, refused the operation: %v; it must serve it, or no row of this test can fail", err)
			}
		})
	}
}

// TestBindingAppIDMismatchAnswers503: a binding whose App id differs from the App the stored value
// names keeps its permits, so a repository inside its patterns reaches signing and is refused
// there, and one outside them is refused by the decision before anything is signed.
func TestBindingAppIDMismatchAnswers503(t *testing.T) {
	t.Parallel()
	patterns := []string{"acme/widgets"}
	rig := newAppOpsRig(t, appOpsSetup{bindingAppID: "654321", daemonRepositories: patterns, unchecked: true})
	daemon := rig.client(t, appDaemonAccount)
	_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets")
	refusedAs(t, "a differing binding on a repository inside its patterns", err, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH")
	_, err = daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedDecisionAs(t, "a differing binding on a repository outside its patterns", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	if sent := rig.github.requests(); len(sent) != 0 {
		t.Fatalf("a differing binding sent GitHub %v, want nothing", sent)
	}
	records := rig.records.all()
	if len(records) != 2 || !records[0].Allowed || records[1].Allowed {
		t.Fatalf("a differing binding recorded %+v, want the inside repository allowed and the outside one refused", records)
	}
}

// TestProjectTaggedCredentialStillPassesAppOperation holds the App operations clear of a
// credential's Dispatch project, which the route never read before the conversion: the converted
// app-operation permit carries no project condition, and the caller's account carries no project
// facts.
func TestProjectTaggedCredentialStillPassesAppOperation(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{project: "PRIV"})
	if _, err := rig.client(t, dispatchAccount).GetApp(testContext()); err != nil {
		t.Fatalf("getApp on a credential of a private project = %v; want GitHub's answer", err)
	}
	plain := newAppOpsRig(t, appOpsSetup{})
	if _, err := plain.client(t, dispatchAccount).GetApp(testContext()); err != nil {
		t.Fatalf("the control, the same credential with no project = %v; want GitHub's answer", err)
	}
}

// TestAppOperationChecksInTodaysOrder holds the broker's own checks ahead of the decision: a
// malformed body and an operation outside the caller's table get the answers they got before the
// conversion, and neither reaches the policy store, so neither is decided and neither is recorded.
func TestAppOperationChecksInTodaysOrder(t *testing.T) {
	t.Parallel()
	var asked atomic.Int64
	counting := func(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) ghrequest.Outcome {
		asked.Add(1)
		return ghrequest.DecideAppOperation(snap, account, groups, profile, operation, repository)
	}
	rig := newAppOpsRig(t, appOpsSetup{decide: counting})
	if status, answered := rig.post(t, dispatchAccount, `{"operation":"getApp","page":1}`); status != http.StatusBadRequest || !strings.Contains(answered, `"APP_OPERATION_INVALID"`) {
		t.Fatalf("a body naming an argument of another operation = %d %s, want 400 APP_OPERATION_INVALID", status, answered)
	}
	_, err := rig.client(t, appDaemonAccount).RedeliverHookDelivery(testContext(), 9)
	refusedAs(t, "an operation outside the daemons' table", err, http.StatusForbidden, "APP_OPERATION_NOT_PERMITTED")
	if decided := asked.Load(); decided != 0 {
		t.Fatalf("the broker's own checks made %d decisions, want none before them", decided)
	}
	if records := rig.records.all(); len(records) != 0 {
		t.Fatalf("the broker's own checks recorded %+v, want nothing", records)
	}
	if _, err := rig.client(t, dispatchAccount).GetApp(testContext()); err != nil {
		t.Fatal(err)
	}
	if decided, records := asked.Load(), rig.records.all(); decided != 1 || len(records) != 1 {
		t.Fatalf("the control, an operation that passes the broker's own checks, made %d decisions and recorded %d, want one of each; with none this test cannot fail", decided, len(records))
	}
}

// TestAppOperationNeverAsksAnotherProfile holds each caller to its own binding profile: the daemons
// get the daemons' row and nothing else, whatever another caller's row would answer.
func TestAppOperationNeverAsksAnotherProfile(t *testing.T) {
	t.Parallel()
	var mu sync.Mutex
	var asked []string
	counting := func(snap *cedarpolicy.Snapshot, account policy.Requester, groups record.Groups, profile, operation, repository string) ghrequest.Outcome {
		mu.Lock()
		asked = append(asked, profile)
		mu.Unlock()
		return ghrequest.DecideAppOperation(snap, account, groups, profile, operation, repository)
	}
	// The daemons' account is scoped away from acme/gadgets while dispatch's is not, so a route
	// that reached for another caller's profile after a refusal would serve it.
	rig := newAppOpsRig(t, appOpsSetup{daemonRepositories: []string{"acme/widgets"}, decide: counting})
	_, err := rig.client(t, appDaemonAccount).GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedDecisionAs(t, "the daemons asking for acme/gadgets", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	mu.Lock()
	seen := slices.Clone(asked)
	mu.Unlock()
	if want := []string{appBinding("legion-daemond")}; !slices.Equal(seen, want) {
		t.Fatalf("the route asked %v, want %v alone", seen, want)
	}
	if sent := rig.github.requests(); len(sent) != 0 {
		t.Fatalf("the refused acme/gadgets sent GitHub %v, want nothing", sent)
	}
	if _, err := rig.client(t, dispatchAccount).GetRepositoryInstallation(testContext(), "acme", "gadgets"); err != nil {
		t.Fatalf("the control, dispatch's own profile on acme/gadgets = %v; it must be served, or this test cannot fail on a route that reached for it", err)
	}
}

// TestAppOperationRecordForm holds each decision's row to the form of an App operation's record,
// with and without a repository.
func TestAppOperationRecordForm(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{daemonRepositories: []string{"acme/widgets"}})
	daemon := rig.client(t, appDaemonAccount)
	if _, err := daemon.GetApp(testContext()); err != nil {
		t.Fatal(err)
	}
	if _, err := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets"); err != nil {
		t.Fatal(err)
	}
	_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedDecisionAs(t, "the daemons asking for acme/gadgets", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	records := rig.records.all()
	if len(records) != 3 {
		t.Fatalf("three operations recorded %+v, want one row each", records)
	}
	for i, row := range records {
		if row.Route != "app-operation" || row.Host != "api.github.com" || row.Profile != appBinding("legion-daemond") ||
			row.Principal != appDaemonAccount || row.Kind != "automatic" || row.Revision == 0 ||
			row.Lifetime != (policy.Lifetime{}) || row.Project != "" || row.Issue != "" || len(row.RequestType) != 0 || row.GraphQL != nil {
			t.Fatalf("record %d is %+v, want the form of an App operation's record", i, row)
		}
	}
	if records[0].Method != "app-operation:getApp" || records[0].Path != "" || len(records[0].Repositories) != 0 {
		t.Fatalf("the record of an operation that names no repository is %+v, want no path and no repository", records[0])
	}
	if records[1].Method != "app-operation:getRepositoryInstallation" ||
		records[1].Path != "/repos/acme/widgets/installation" || !slices.Equal(records[1].Repositories, []string{"acme/widgets"}) {
		t.Fatalf("the record of an operation that names a repository is %+v, want its path and that repository", records[1])
	}
	if !records[1].Allowed || records[1].Reason != "" || len(records[1].Policies) == 0 {
		t.Fatalf("an allowed decision recorded %+v, want it allowed, with no reason and its deciding permit", records[1])
	}
	if records[2].Allowed || records[2].Reason != "none" || !slices.Equal(records[2].Repositories, []string{"acme/gadgets"}) {
		t.Fatalf("a refused decision recorded %+v, want it refused with its reason and its repository", records[2])
	}
	control := newAppOpsRig(t, appOpsSetup{daemonRepositories: []string{"acme/widgets"}, decide: appPatternCheck([]string{"acme/widgets", "acme/gadgets"})})
	if _, err := control.client(t, appDaemonAccount).GetRepositoryInstallation(testContext(), "acme", "gadgets"); err != nil {
		t.Fatalf("the control, a decision that admits acme/gadgets = %v; it must be served", err)
	}
	if rows := control.records.all(); len(rows) != 1 || !rows[0].Allowed {
		t.Fatalf("the control recorded %+v, want the row to follow the decision and not a fixed answer", rows)
	}
}

// A person and a service are refused where this route looks its caller up, before any binding:
// 403 ACCOUNT_NOT_LISTED, with no request to GitHub, no new signature and no decision recorded. The
// person presents the credential a person holds, a Google identity token whose verified email is
// their own address, which does name an account; the service presents the ServiceAccount token of
// the account it runs as, and the same token is admitted as that service on a route that takes
// services, so it is a service here and not a workload named one. The listed App caller is the
// positive control: it is admitted, decided, recorded and its operation is made.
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
// The policy is a converted one, and it holds a permit for each refused account on the listed
// caller's binding profile. Cedar would admit both, which the test asks it directly, so only the
// route's own lookup can be what refuses them.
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
	const person = "ada@example.com"
	profile := appBinding("legion-daemond")
	outsiders := []string{"google:" + person, daemonAccount}
	loader := policytest.Loader(store)
	loader.Policies = appRowSource{rows: appRows(t, appOpsSetup{extra: []policyrev.PolicyRow{
		appPermit("outsider/person", outsiders[0], profile, nil),
		appPermit("outsider/service", outsiders[1], profile, nil),
	}}, policy.TypeGitHubAppKMS)}
	current := policytest.Bound(t, loader, storetest.Open(t), nil)
	snapshot, converted := current.Get().Policies().(*cedarpolicy.Snapshot)
	if !converted {
		t.Fatalf("the live policy is a %T; want the converted rows", current.Get().Policies())
	}
	for _, account := range outsiders {
		if out := ghrequest.DecideAppOperation(snapshot, policy.Requester{Holder: account}, nil, profile, wire.AppOperationGetApp, ""); !out.Allowed {
			t.Fatalf("Cedar refuses %s: %+v; it must admit it, or the refusal below could be the policy's", account, out)
		}
	}
	records := &appRecorder{}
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
		d.APIAccounts[inCluster(appDaemonAccount)] = appCaller(t, "legion-daemond", appDaemonAccount)
		d.Callers = append(d.Callers, googleCaller(t, directory.URL(), keys, machineAudience))
		d.AppOperations = &appops.Route{Policy: current, Decisions: records, Executor: &appops.Executor{GitHub: githubApp}}
	})
	ask := func(bearer string) (int, []byte) {
		t.Helper()
		return ts.req(t, http.MethodPost, cipherappops.Path, map[string]string{"Authorization": "Bearer " + bearer},
			map[string]any{"operation": wire.AppOperationGetApp})
	}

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
	if decided := records.all(); len(decided) != 0 {
		t.Fatalf("a refused caller recorded %+v; the route must refuse it before it asks the policy", decided)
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
	decided := records.all()
	if len(decided) != 1 || !decided[0].Allowed || decided[0].Principal != appDaemonAccount || decided[0].Profile != profile {
		t.Fatalf("the admitted caller recorded %+v, want one allowed decision of %s on %s", decided, appDaemonAccount, profile)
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

// appSettings is BROKER_GITHUB_APP_OPERATIONS and BROKER_GITHUB_APP_REPOSITORIES as a deployment
// that has not converted yet still carries them: both callers bound to the one App, and the
// daemons' account held to acme/widgets.
func appSettings() appops.Legacy {
	bound := appops.Binding{Source: appSource, AppID: appID}
	return appops.Legacy{
		AppOperations: map[string]appops.Binding{"dispatch": bound, "legion-daemond": bound},
		Repositories:  map[string][]string{appDaemonAccount: {"acme/widgets"}},
	}
}

// TestUnconvertedStoreAnswersAppOperationsBySettings holds the route to the rules of the release
// before this one while the served store has converted nothing. A deployment activates a policy
// only once every serving process holds the candidate, so a process that refused every operation
// until the conversion would take the App operations away from a running fleet: no caller of an
// unconverted store has a binding profile.
//
// The planted fault api-app-operations-ignore-the-conversion, which asks the policy store on an
// unconverted set, refuses the first case, and this test must fail on it.
func TestUnconvertedStoreAnswersAppOperationsBySettings(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{noRows: true, settings: appSettings()})
	daemon := rig.client(t, appDaemonAccount)
	if _, err := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets"); err != nil {
		t.Fatalf("an unconverted store refuses a repository the settings list: %v; want GitHub's answer", err)
	}
	_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedAs(t, "an unconverted store on a repository outside the settings", err, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED")
	if records := rig.records.all(); len(records) != 0 {
		t.Fatalf("an unconverted store recorded %+v; no policy decided these operations, so there is nothing to record", records)
	}
}

// TestUnconvertedStoreRefusesACallerNoSettingBinds is the ordering the release before this one
// had, which a caller can see: the account's repositories are read before the binding, so a caller
// that is bound to nothing and names a repository outside its scope is refused the repository and
// not the binding.
func TestUnconvertedStoreRefusesACallerNoSettingBinds(t *testing.T) {
	t.Parallel()
	settings := appSettings()
	delete(settings.AppOperations, "legion-daemond")
	rig := newAppOpsRig(t, appOpsSetup{noRows: true, settings: settings})
	daemon := rig.client(t, appDaemonAccount)
	_, outside := daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedAs(t, "an unbound caller naming a repository outside its scope", outside, http.StatusForbidden, "APP_REPOSITORY_NOT_PERMITTED")
	_, inside := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets")
	refusedAs(t, "an unbound caller naming a repository inside its scope", inside, http.StatusServiceUnavailable, "APP_OPERATIONS_UNBOUND")
}

// TestAnAppOperationIsDecidedAtTheExactHead: no App operation is decided by a policy that is not the
// committed one, on a deployment that has converted and on one that never does. Another process's
// raise of the profile generation can have taken away a repository or a binding that this
// process's own settings and rows still hold, so this process, which cannot use that head, refuses
// 503 POLICY_STALE. With the database away it cannot say which policy is committed, and refuses 503
// DATABASE_UNAVAILABLE. Neither refusal sends GitHub anything or records a decision. The same
// operation is answered at the head first, so a route that refused everything fails here.
func TestAnAppOperationIsDecidedAtTheExactHead(t *testing.T) {
	t.Parallel()
	for _, side := range []struct {
		name  string
		setup appOpsSetup
	}{
		{"unconverted", appOpsSetup{noRows: true, settings: appSettings()}},
		{"converted", appOpsSetup{}},
	} {
		t.Run(side.name, func(t *testing.T) {
			t.Parallel()
			rig := newAppOpsRig(t, side.setup)
			daemon := rig.client(t, appDaemonAccount)
			ask := func() error {
				_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets")
				return err
			}
			if err := ask(); err != nil {
				t.Fatalf("the operation at the head = %v; want GitHub's answer", err)
			}
			sent, decided := len(rig.github.requests()), len(rig.records.all())

			rig.raise()
			refusedAs(t, "the operation behind another process's raise", ask(), http.StatusServiceUnavailable, "POLICY_STALE")
			rig.closeDatabase()
			refusedAs(t, "the operation with the database away", ask(), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
			if now := len(rig.github.requests()); now != sent {
				t.Errorf("GitHub was sent %d requests by the refused operations; want none", now-sent)
			}
			if now := len(rig.records.all()); now != decided {
				t.Errorf("the refused operations recorded %d decisions; want none, since none was made", now-decided)
			}
		})
	}
}

// TestAnUnconvertedStoreRefusesABindingItCannotMakeBeforeGitHub asks on a store that has converted
// nothing, whose bindings are BROKER_GITHUB_APP_OPERATIONS'. Each binding the broker cannot make
// is refused, before anything reaches GitHub, with the status, the code and the words the release
// before this one answered, which a caller reads until the deployment converts, and no decision is
// recorded, since no policy decided it.
//
// The planted fault api-app-operations-ignore-the-conversion, which asks the policy store on an
// unconverted set, answers every row 403 APP_REPOSITORY_NOT_PERMITTED, and this test must fail on
// it.
func TestAnUnconvertedStoreRefusesABindingItCannotMakeBeforeGitHub(t *testing.T) {
	t.Parallel()
	const (
		mismatch = "the source the caller's binding names is not the App that binding names"
		unsigned = "Cloud KMS signed no App JSON Web Token for the operation, and no other key signs in its place, so the operation was not sent to GitHub"
	)
	for _, row := range []struct {
		name       string
		bindings   map[string]appops.Binding
		keyVersion string
		unreadable bool
		refuse     bool
		status     int
		code, says string
	}{
		{"no binding", map[string]appops.Binding{}, "", false, false, http.StatusServiceUnavailable, "APP_OPERATIONS_UNBOUND", `BROKER_GITHUB_APP_OPERATIONS binds the caller "dispatch" to no App`},
		{"another App", map[string]appops.Binding{"dispatch": {Source: appSource, AppID: "654321"}}, "", false, false, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH", mismatch},
		{"an unserved source", map[string]appops.Binding{"dispatch": {Source: "OTHER_APP", AppID: appID}}, "", false, false, http.StatusServiceUnavailable, "APP_SOURCE_UNSERVED", "the policy serves the source the caller's binding names as no github-app or github-app-kms secret"},
		{"a value the store does not answer", nil, "", true, false, http.StatusServiceUnavailable, "APP_SOURCE_UNREADABLE", "the secret store did not answer the value of the source the caller's binding names"},
		{"another key version", nil, policytest.FixtureKMSKeyVersion + "0", false, false, http.StatusServiceUnavailable, "APP_BINDING_MISMATCH", mismatch},
		{"Cloud KMS refusing", nil, "", false, true, http.StatusServiceUnavailable, "KMS_UNAVAILABLE", unsigned},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			settings := appSettings()
			if row.bindings != nil {
				settings.AppOperations = row.bindings
			}
			rig := newAppOpsRig(t, appOpsSetup{noRows: true, settings: settings, keyVersion: row.keyVersion, unreadable: row.unreadable, unchecked: true})
			if row.refuse {
				rig.kms.Refuse(codes.PermissionDenied)
			}
			_, err := rig.client(t, dispatchAccount).GetApp(testContext())
			refusedAs(t, "getApp with "+row.name, err, row.status, row.code)
			var refused *cipherappops.RefusedError
			if !errors.As(err, &refused) || refused.Message != row.says {
				t.Fatalf("getApp with %s = %v; want the words of the release before this one, %q", row.name, err, row.says)
			}
			if sent := rig.github.requests(); len(sent) != 0 {
				t.Fatalf("getApp with %s sent GitHub %+v, want nothing", row.name, sent)
			}
			if asked := rig.kms.Asked(); row.keyVersion != "" && len(asked) != 0 {
				t.Fatalf("getApp with %s had Cloud KMS sign %d times, want none", row.name, len(asked))
			}
			if records := rig.records.all(); len(records) != 0 {
				t.Fatalf("getApp with %s recorded %+v; no policy decided it on an unconverted store, so there is nothing to record", row.name, records)
			}
		})
	}
}

// TestAnUnconvertedStoreHoldsAScopedAccountToItsRepositories asks on a store that has converted
// nothing: BROKER_GITHUB_APP_REPOSITORIES holds the daemons' account to its patterns, an exact
// repository in any case and an owner's every repository; one outside them is refused in the words
// of the release before this one with nothing sent to GitHub or Cloud KMS; and an account the
// setting gives no list may name any repository.
func TestAnUnconvertedStoreHoldsAScopedAccountToItsRepositories(t *testing.T) {
	t.Parallel()
	settings := appSettings()
	settings.Repositories = map[string][]string{appDaemonAccount: {"acme/widgets", "ada/*"}}
	rig := newAppOpsRig(t, appOpsSetup{noRows: true, settings: settings})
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
	const says = `the caller "legion-daemond"'s account may not name the repository acme/gadgets (BROKER_GITHUB_APP_REPOSITORIES)`
	if refused := (*cipherappops.RefusedError)(nil); !errors.As(err, &refused) || refused.Message != says || refused.Reason != "" {
		t.Fatalf("the scoped daemons asking for acme/gadgets = %v; want the words of the release before this one, %q, and no policy's reason", err, says)
	}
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
	if records := rig.records.all(); len(records) != 0 {
		t.Fatalf("an unconverted store recorded %+v; no policy decided these operations, so there is nothing to record", records)
	}
}

// TestConvertedStoreIgnoresTheAppOperationSettings holds the two rules apart in both directions on
// a store that has converted, with the settings still set: a repository the settings allow and no
// permit does is refused, and one the settings refuse and a permit allows is served. The planted
// fault api-app-operations-answer-after-the-conversion, which lets the settings answer a converted
// store, is what this test must fail on.
func TestConvertedStoreIgnoresTheAppOperationSettings(t *testing.T) {
	t.Parallel()
	settings := appSettings()
	settings.Repositories = map[string][]string{appDaemonAccount: {"acme/gadgets"}}
	rig := newAppOpsRig(t, appOpsSetup{daemonRepositories: []string{"acme/widgets"}, settings: settings})
	daemon := rig.client(t, appDaemonAccount)
	_, err := daemon.GetRepositoryInstallation(testContext(), "acme", "gadgets")
	refusedDecisionAs(t, "a converted store on the repository only the settings allow", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	if _, err := daemon.GetRepositoryInstallation(testContext(), "acme", "widgets"); err != nil {
		t.Fatalf("a converted store refuses the repository its permit allows: %v; want the permit's answer", err)
	}
	if records := rig.records.all(); len(records) != 2 {
		t.Fatalf("a converted store recorded %+v; want one decision for each operation", records)
	}
}

// TestAnEmptyConversionDecidesByThePolicyStore is the store a conversion wrote no row into: it has
// converted, so the new rule decides it and the settings answer nothing, however they are set. A
// build that read the rows alone would take it for an unconverted store and hand the operations
// back to the settings after the deployment had moved past them.
func TestAnEmptyConversionDecidesByThePolicyStore(t *testing.T) {
	t.Parallel()
	rig := newAppOpsRig(t, appOpsSetup{noRows: true, emptyConversion: true, settings: appSettings()})
	_, err := rig.client(t, appDaemonAccount).GetRepositoryInstallation(testContext(), "acme", "widgets")
	refusedDecisionAs(t, "an empty conversion with the settings still set", err, "APP_REPOSITORY_NOT_PERMITTED", "none", []string{})
	if sent := rig.github.requests(); len(sent) != 0 {
		t.Fatalf("an empty conversion sent GitHub %v; want nothing", sent)
	}
}
