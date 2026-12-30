package api_test

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	testApprover    = "sami@example.com"
	dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	dispatchCaller  = "dispatch"
	unlistedAccount = "system:serviceaccount:example-ns:example-stranger"
)

type testServer struct {
	URL           string
	Store         *store.Store
	Secrets       *memory.Store
	podIssuer     *oidctest.Issuer
	podKey        *oidctest.Key
	machine       *requests.Machine
	uiToken       string
	ServiceLogins map[string]enroll.ServiceLogin

	registry *metrics.Registry

	sessions *oauthstore.Store

	handler http.Handler

	deps api.Deps
}

const podAudience = "legion-broker-pod"

const registrationAudience = "legion-broker-pod-registration"

const (
	daemonAccount      = "system:serviceaccount:legion-system:legion-daemon-test"
	otherDaemonAccount = "system:serviceaccount:legion-system:legion-daemon-other"
)

func newTestServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t, func(*api.Deps) {})
}

func newTestServerWith(t *testing.T, adjust func(*api.Deps)) *testServer {
	t.Helper()
	return newProfiledTestServer(t, "", adjust)
}

func newProfiledTestServer(t *testing.T, file string, adjust func(*api.Deps), providerOptions ...ciphertest.ProviderOption) *testServer {
	t.Helper()
	return newTestServerOf(t, file, clocktest.TimeoutsAtGiveUp(t, clock.Real()), testwait.BoundArm(t), adjust, providerOptions...)
}

func newTestServerOf(t *testing.T, file string, clk clock.Clock, arm oidc.WaitArm, adjust func(*api.Deps), providerOptions ...ciphertest.ProviderOption) *testServer {
	t.Helper()
	return newBrokerTestServer(t, file, clk, arm, nil, adjust, providerOptions...)
}

func newBrokerTestServer(t *testing.T, file string, clk clock.Clock, arm oidc.WaitArm, preparePolicy func(*policy.Loader), adjust func(*api.Deps), providerOptions ...ciphertest.ProviderOption) *testServer {
	t.Helper()
	st := storetest.Open(t)

	local := memory.New(
		policytest.Secret("DEEL_API_KEY", testApprover, policy.TierHuman, "deel-v1"),
		policytest.Secret("WORKER_TOKEN", policy.OwnerShared, policy.TierAgent, "worker-v1"),
		policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, "shared-v1"),
	)
	loader := policytest.Loader(local)
	if file != "" {
		loader.Profiles = policytest.Profiles(t, file)
	}
	if preparePolicy != nil {
		preparePolicy(&loader)
	}
	cur := policytest.Bound(t, loader, st, nil)

	mux := http.NewServeMux()
	registry := metrics.New()
	handler := answer.MiddlewareOn(mux, answer.NewAnswers(registry), clk)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	pods, err := kubernetes.New(kubernetes.Config{Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}}, WaitArm: arm})
	if err != nil {
		t.Fatalf("kubernetes.New: %v", err)
	}
	serviceLogins := map[string]enroll.ServiceLogin{daemonAccount: {Service: "legion-daemon"}, otherDaemonAccount: {Service: "legion-daemon"}}
	// BROKER_SERVICES: both accounts the pods these tests enrol run as, bound to the service both
	// daemon accounts log in as, which is what lets their logins enrol those pods. An account
	// outside it is a pod no login here launches (POD_NOT_LAUNCHED).
	servicesByAccount := map[string]string{workerAccount: "legion-daemon", otherAccount: "legion-daemon"}
	subjects := identities(t)
	enr, err := enroll.New(&enroll.Service{Store: st, Lease: time.Hour, Pod: pods.PodVerifier([]string{podAudience}), Issuers: []oidc.NamedIssuer{{URL: issuer.URL()}},
		ServiceLogins: serviceLogins, ServicesByAccount: servicesByAccount, Subjects: subjects, Policy: subjects.Policy()}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)
	sessions := oauthstore.New(st.Pool)
	enr.Sessions = sessions

	// BROKER_POD_REGISTRARS: both daemon accounts listed for every pod account this package's
	// tests register — the worker's and the other pods', the rig exchange's two accounts, an
	// account no exchange entry lists, the first daemon's own account, whose sibling pod a
	// rollout registers, and panePodAccount, a pane registrar whose pods trade too — so every test
	// of the route reaches the refusal it asserts. A test of the list itself narrows it with adjust.
	podRegistrars := api.PodRegistrars{}
	for _, registrar := range []string{daemonAccount, otherDaemonAccount} {
		for _, pod := range []string{workerAccount, otherAccount, ciphertest.ExchangeAccount, ciphertest.ExchangeRolesAccount, unlistedAccount, daemonAccount, panePodAccount} {
			podRegistrars[api.PodRegistrar{Registrar: registrar, Pod: pod}] = struct{}{}
		}
	}

	reqMachine := &requests.Machine{
		Store: st, Policy: cur, Secrets: local,
		PendingTTL: 12 * time.Hour,
		Audience:   srv.URL, Skew: time.Minute, Replay: enr.Replay, Subjects: enr.Subjects, Issuers: enr.Issuers,
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	providerOptions = append([]ciphertest.ProviderOption{ciphertest.WithKeysWaitArm(arm)}, providerOptions...)
	provider := ciphertest.NewOAuthProvider(t, st, issuer, providerOptions...)
	mach, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: cur,
		Audience: srv.URL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
		ApprovalsWithoutGeneration: machine.NewApprovalsWithoutGeneration(registry),
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}

	deps := api.Deps{
		PublicURL:   srv.URL,
		APIAccounts: map[identity.Account]api.Account{inCluster(dispatchAccount): ciphertest.Caller(t, dispatchCaller)},
		Callers:     []identity.CallerVerifier{pods.CallerVerifier([]string{podAudience})},
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		PodRegistrars: podRegistrars, PodRegistrationTokens: pods.PodVerifier([]string{registrationAudience}),
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix, SettingsFields: awsSettings(t),
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, podKey), srv.URL, st, reqMachine),
		Clock:    clk,
	}
	adjust(&deps)
	api.Register(mux, deps)

	ts := &testServer{URL: srv.URL, Store: st, Secrets: local, podIssuer: issuer, podKey: podKey, machine: reqMachine, ServiceLogins: serviceLogins, registry: registry, sessions: sessions, handler: handler, deps: deps}
	ts.uiToken = ts.accountToken(t, dispatchAccount, "", time.Hour)
	return ts
}

func (ts *testServer) newSessionEnrollment(t *testing.T, runtimeID, operator string) (id string, key *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key = newSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	credentialID := uuid.New()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'test-host',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, thumbprint); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	id = uuid.NewString()
	if _, err := ts.Store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + interval '1 hour')`, id, runtimeID, operator, thumbprint, credentialID); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return id, key
}

var newSigningKey = ciphertest.NewSigningKey

func (ts *testServer) req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = bytes.NewReader(b)
	}
	request, err := http.NewRequest(method, ts.URL+path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		request.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	respBody, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read response body: %v", err)
	}
	return resp.StatusCode, respBody
}

func (ts *testServer) ui(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return ts.req(t, method, path, map[string]string{"Authorization": "Bearer " + ts.uiToken}, body)
}

func (ts *testServer) decide(t *testing.T, login, recordID string, approve bool) {
	t.Helper()
	ciphertest.Decide(t, ts.URL, ts.podIssuer, login, recordID, approve)
}

func (ts *testServer) record(t *testing.T, recordID string) requests.RecordDetail {
	t.Helper()
	detail, err := ts.machine.ReadRecord(context.Background(), recordID)
	if err != nil {
		t.Fatalf("ReadRecord(%s): %v", recordID, err)
	}
	return detail
}

func (ts *testServer) session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	signed, _, _ := strings.Cut(path, "?")
	p, err := proof.Sign(key, enrollmentID, method, ts.URL+signed, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return ts.req(t, method, path, map[string]string{"Proof": p}, body)
}

func (ts *testServer) sessionReread(t *testing.T, name string) (int, []byte) {
	t.Helper()
	id, key := ts.newSessionEnrollment(t, "rereader-"+uuid.NewString(), ciphertest.RereaderOperator)
	return ts.session(t, key, id, http.MethodPost, "/v1/secrets/"+name+"/reread", nil)
}

func (ts *testServer) launcher(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, ts.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return ts.req(t, method, path, map[string]string{"Proof": p}, body)
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode %s: %v (body: %s)", "response", err, body)
	}
	return v
}

type wireError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type wireEnrollmentInfo struct {
	Kind      string  `json:"kind"`
	RuntimeID string  `json:"runtime_id"`
	Operator  string  `json:"operator"`
	Slot      *string `json:"slot"`
}

type wireDecided struct {
	Event        string    `json:"event"`
	At           time.Time `json:"at"`
	CredentialID *string   `json:"credential_id"`
}

type wireSession struct {
	Request    *string `json:"request"`
	Enrollment *string `json:"enrollment"`
}

type wireRecord struct {
	RecordID        string              `json:"record_id"`
	Kind            string              `json:"kind"`
	State           string              `json:"state"`
	Approver        string              `json:"approver"`
	Enrollment      *wireEnrollmentInfo `json:"enrollment"`
	Session         wireSession         `json:"session"`
	Identifiers     []string            `json:"identifiers"`
	Service         *string             `json:"service"`
	Reason          string              `json:"reason"`
	LifetimeSeconds *int                `json:"lifetime_seconds"`
	RulesVersion    string              `json:"rules_version"`
	ExpiresAt       time.Time           `json:"expires_at"`
	RequestedAt     time.Time           `json:"requested_at"`
	Decided         *wireDecided        `json:"decided"`
	DispatchScopes  *[]string           `json:"dispatch_scopes"`
}

type wireCreateRequestResponse struct {
	RequestID     string  `json:"request_id"`
	State         string  `json:"state"`
	GrantID       *string `json:"grant_id"`
	RecordID      *string `json:"record_id"`
	Coalesced     bool    `json:"coalesced"`
	FreshGrant    bool    `json:"fresh_grant"`
	ApproveURL    *string `json:"approve_url"`
	JudgeDeciding *bool   `json:"judge_deciding"`
	Detail        *string `json:"detail"`
}

type wireRequestDecision struct {
	By string    `json:"by"`
	At time.Time `json:"at"`
}

type wireRequestStatus struct {
	State         string               `json:"state"`
	GrantID       *string              `json:"grant_id"`
	RecordID      *string              `json:"record_id"`
	DecidedAt     *time.Time           `json:"decided_at"`
	Decision      *wireRequestDecision `json:"decision"`
	ApproveURL    *string              `json:"approve_url"`
	JudgeDeciding *bool                `json:"judge_deciding"`
}

type wirePendingEntry struct {
	RecordID       string      `json:"record_id"`
	Kind           string      `json:"kind"`
	Identifiers    []string    `json:"identifiers"`
	RequestedAt    time.Time   `json:"requested_at"`
	Session        wireSession `json:"session"`
	ApproveURL     *string     `json:"approve_url"`
	State          string      `json:"state"`
	ExpiresAt      *time.Time  `json:"expires_at"`
	DispatchScopes *[]string   `json:"dispatch_scopes"`
	Reason         string      `json:"reason"`
}

type wirePageRefusal struct {
	Code       string `json:"code"`
	Error      string `json:"error"`
	ApproveURL string `json:"approve_url"`
}

type wireApproverGrant struct {
	GrantID    string             `json:"grant_id"`
	Granted    string             `json:"granted"`
	RecordID   *string            `json:"record_id"`
	Enrollment wireEnrollmentInfo `json:"enrollment"`
	Names      []string           `json:"names"`
	Approver   *string            `json:"approver"`
	DecidedBy  *string            `json:"decided_by"`
	ExpiresAt  *time.Time         `json:"expires_at"`
	CreatedAt  time.Time          `json:"created_at"`
}

func signAgentSecretRequest(t *testing.T, key *ecdsa.PrivateKey, audience, reason string, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: "agent_secret", Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, audience, details, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

func signAgentSecretRequestFor(t *testing.T, key *ecdsa.PrivateKey, audience, reason string, lifetime int, names ...string) string {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: "agent_secret", Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, audience, details, reason, "", &lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

func signMachineLoginRequest(t *testing.T, key *ecdsa.PrivateKey, audience, loginHint, host, service string) string {
	t.Helper()
	compact, err := record.Sign(key, audience, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: host, Service: service},
	}, "", loginHint, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

func TestHealthzFailsWhileDrainingAndNothingElseDoes(t *testing.T) {
	t.Parallel()
	var draining atomic.Bool
	ts := newTestServerWith(t, func(d *api.Deps) { d.Draining = draining.Load })

	if status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /healthz before the drain = %d %s, want 200", status, body)
	}
	draining.Store(true)
	status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusServiceUnavailable || decode[wireError](t, body).Code != "SHUTTING_DOWN" {
		t.Fatalf("GET /healthz while draining = %d %s, want 503 SHUTTING_DOWN", status, body)
	}
	if status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /v1/settings while draining = %d %s, want the 200 it always answers", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestHealthzFailsWhileTheProxyHoldsNoIntermediate(t *testing.T) {
	t.Parallel()
	var holds atomic.Bool
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.ProxyReady = func() error {
			if holds.Load() {
				return nil
			}
			return errors.New("the proxy holds no intermediate yet")
		}
	})
	status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusServiceUnavailable || decode[wireError](t, body).Code != "NO_INTERMEDIATE" || !strings.Contains(string(body), "holds no intermediate") {
		t.Fatalf("GET /healthz with no intermediate = %d %s, want 503 NO_INTERMEDIATE with the proxy's reason", status, body)
	}
	if status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /v1/settings with no intermediate = %d %s, want the 200 it always answers", status, body)
	}
	holds.Store(true)
	if status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /healthz once the proxy holds one = %d %s, want 200", status, body)
	}
}

func TestHealthzFailsUntilTheHubHasAnsweredTheAuthService(t *testing.T) {
	t.Parallel()
	var login atomic.Value
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LoginReady = func() error { return login.Load().(func() error)() }
	})
	for _, row := range []struct {
		name   string
		answer error
		status int
		code   string
	}{
		{"no answer yet", errors.New("no answer yet"), http.StatusServiceUnavailable, "LOGIN_LEVEL_PENDING"},
		{"a refusal", api.ErrLoginRefused, http.StatusServiceUnavailable, "LOGIN_LEVEL_REFUSED"},
		{"an accepted level", nil, http.StatusOK, ""},
	} {
		login.Store(func() error { return row.answer })
		status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil)
		if status != row.status || row.code != "" && decode[wireError](t, body).Code != row.code {
			t.Fatalf("GET /healthz after %s = %d %s, want %d %s", row.name, status, body, row.status, row.code)
		}
		if status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil); status != http.StatusOK {
			t.Fatalf("GET /v1/settings after %s = %d %s, want the 200 it always answers", row.name, status, body)
		}
	}
}

func TestHealthzFailsWhileTheHeadIsBeyondThisProcess(t *testing.T) {
	t.Parallel()
	var behind atomic.Bool
	behind.Store(true)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.PolicyReady = func() error {
			if behind.Load() {
				return errors.New("the committed policy head is of a profile generation this process cannot reach")
			}
			return nil
		}
	})
	status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusServiceUnavailable || decode[wireError](t, body).Code != "POLICY_STALE" || !strings.Contains(string(body), "cannot reach") {
		t.Fatalf("GET /healthz behind the head = %d %s, want 503 POLICY_STALE with the reason", status, body)
	}
	if status, body := ts.req(t, http.MethodGet, "/v1/settings", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /v1/settings behind the head = %d %s, want the 200 it always answers", status, body)
	}
	behind.Store(false)
	if status, body := ts.req(t, http.MethodGet, "/healthz", nil, nil); status != http.StatusOK {
		t.Fatalf("GET /healthz at the head = %d %s, want 200", status, body)
	}
}

func TestARouteDispatchCallsRefusesAnyOtherCredential(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	longLived := ts.podIssuer.Claims(dispatchAccount, podAudience)
	longLived["iat"] = time.Now().Add(-time.Hour).Unix()
	longLived["exp"] = time.Now().Add(2 * time.Hour).Unix()
	for name, tc := range map[string]struct {
		headers map[string]string
		status  int
		code    string
	}{
		"no header":        {map[string]string{}, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
		"wrong bearer":     {map[string]string{"Authorization": "Bearer wrong-token"}, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
		"empty bearer":     {map[string]string{"Authorization": "Bearer "}, http.StatusUnauthorized, "ACCOUNT_TOKEN_INVALID"},
		"expired token":    {map[string]string{"Authorization": "Bearer " + ts.accountToken(t, dispatchAccount, "", -time.Minute)}, http.StatusUnauthorized, "ACCOUNT_TOKEN_EXPIRED"},
		"long-lived":       {map[string]string{"Authorization": "Bearer " + ts.podIssuer.Mint(t, ts.podKey, longLived)}, http.StatusUnauthorized, "ACCOUNT_TOKEN_TOO_LONG_LIVED"},
		"unlisted account": {map[string]string{"Authorization": "Bearer " + ts.accountToken(t, unlistedAccount, "", time.Hour)}, http.StatusForbidden, "ACCOUNT_NOT_LISTED"},
	} {
		t.Run(name, func(t *testing.T) {
			status, body := ts.req(t, http.MethodGet, "/v1/pending?approver=sjawhar", tc.headers, nil)
			if werr := decode[wireError](t, body); status != tc.status || werr.Code != tc.code {
				t.Fatalf("GET /v1/pending (%s) = %d %q, want %d %s", name, status, werr.Code, tc.status, tc.code)
			}
		})
	}
	if status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil); status != http.StatusOK {
		t.Fatalf("GET /v1/pending as the listed caller = %d: %s", status, body)
	}
}

func (ts *testServer) deviceLogin(t *testing.T, key *ecdsa.PrivateKey, loginHint, host, service string) (int, map[string]any) {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {"machine"}, "dpop_jkt": {jkt},
		"request": {signMachineLoginRequest(t, key, ts.URL, loginHint, host, service)},
	}
	resp, err := http.Post(ts.URL+"/v1/oauth/device_authorization", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode the device authorization's answer (%d): %v", resp.StatusCode, err)
	}
	return resp.StatusCode, body
}

func (ts *testServer) openMachineLogin(t *testing.T, key *ecdsa.PrivateKey, loginHint, host string) string {
	t.Helper()
	status, body := ts.deviceLogin(t, key, loginHint, host, "")
	code, _ := body["user_code"].(string)
	if status != http.StatusOK || code == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %v, want 200 and a user code", status, body)
	}
	return code
}

func (ts *testServer) mintLauncherCredential(t *testing.T, loginHint, host string) (credentialID string, key *ecdsa.PrivateKey) {
	t.Helper()
	key = newSigningKey(t)
	code := ts.openMachineLogin(t, key, loginHint, host)
	_, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	looked := decode[wireRecord](t, body)
	_, body = ts.ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": loginHint, "code": code})
	approved := decode[struct {
		CredentialID *string `json:"credential_id"`
	}](t, body)
	if approved.CredentialID == nil || *approved.CredentialID == "" {
		t.Fatalf("approve machine login: answered %s, want a credential_id", body)
	}
	return *approved.CredentialID, key
}

func TestSessionProofRejectedOnLauncherAuthRoute(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")

	input := map[string]any{
		"kind": "session", "runtime_id": "session-other", "operator": "sjawhar", "thumbprint": "irrelevant",
	}
	for _, row := range []struct {
		name    string
		headers map[string]string
	}{
		{name: "no credential"},
		{name: "irrelevant bearer header", headers: map[string]string{"Authorization": "Bearer not-a-launcher-proof"}},
	} {
		status, body := ts.req(t, http.MethodPost, "/v1/enrollments", row.headers, input)
		if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
			t.Fatalf("POST /v1/enrollments (%s) = %d %s, want 401 LAUNCHER_INVALID", row.name, status, body)
		}
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/enrollments", input)
	if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "LAUNCHER_INVALID" {
		t.Fatalf("POST /v1/enrollments (valid session proof) = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
}

func TestTmuxEnrollmentRetryAfterLeaseExpiryReturnsGone(t *testing.T) {
	t.Parallel()
	const (
		account = "example-daemon@example-project.iam.gserviceaccount.com"
		service = "legion-daemon"
		claim   = "legion-example-stage-41-implementer"
		path    = "/v1/enrollments"
	)
	daemon, pane := newSigningKey(t), newSigningKey(t)
	thumbprint := thumbprintOf(t, daemon)
	ts := newTestServerWith(t, func(d *api.Deps) {
		registry := identities(t, google.GoogleEntry{Account: account, Service: service})
		d.Enroll.Subjects, d.Enroll.Policy = registry, registry.Policy()
		d.Enroll.TmuxLauncherThumbprint = thumbprint
	})
	box := google.Identity{
		Account: account, EmailVerified: true,
		Compute: google.ComputeEngine{Project: "example-project", Zone: "example-zone-a", Instance: "example-box", InstanceID: "41"},
	}
	jwk, err := json.Marshal(jose.JSONWebKey{Key: &daemon.PublicKey})
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(time.Hour)
	credential, err := ts.deps.Enroll.IssueTokenLogin(t.Context(), enroll.TokenLogin{
		Subject: google.MachineSubject(box, thumbprint), Service: service, Host: "example-project/example-zone-a/example-box",
		TokenExpires: expires, Thumbprint: thumbprint, JWK: jwk, Expires: expires,
	})
	if err != nil {
		t.Fatalf("issue launcher credential: %v", err)
	}
	input := map[string]any{
		"kind": "tmux", "runtime_id": claim, "claim": claim, "generation": 1, "thumbprint": thumbprintOf(t, pane),
	}
	status, body := ts.launcher(t, daemon, credential.String(), http.MethodPost, path, input)
	if status != http.StatusCreated {
		t.Fatalf("first launch = %d %s, want 201", status, body)
	}
	id := decode[wireEnrolled](t, body).EnrollmentID
	if id == "" {
		t.Fatalf("first launch returned no enrollment ID: %s", body)
	}
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set lease_expires_at = now() - interval '1 hour' where id=$1`, id); err != nil {
		t.Fatalf("expire launch lease: %v", err)
	}

	status, body = ts.launcher(t, daemon, credential.String(), http.MethodPost, path, input)
	if status != http.StatusGone || decode[wireError](t, body).Code != "GITHUB_ROLE_ENROLLMENT_ENDED" {
		t.Fatalf("retry expired launch = %d %s, want 410 GITHUB_ROLE_ENROLLMENT_ENDED", status, body)
	}
	answer := decode[map[string]json.RawMessage](t, body)
	if answer["enrollment_id"] != nil || answer["lease_expires_at"] != nil {
		t.Fatalf("expired launch returned an enrollment: %s", body)
	}
}

func TestLauncherProofRejectedOnSessionAuthRoute(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	credentialID, machineKey := ts.mintLauncherCredential(t, "sjawhar", "example-host-devbox")

	status, body := ts.launcher(t, machineKey, credentialID, http.MethodPost, "/v1/requests", map[string]any{
		"request": "irrelevant", "session_id": nil,
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("POST /v1/requests (valid launcher proof) = %d, want 401: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "PROOF_INVALID" {
		t.Fatalf("code = %q, want PROOF_INVALID", werr.Code)
	}
}

func TestMachineLoginApprovalMintsAKeyBoundLauncherCredentialForEnrollment(t *testing.T) {
	t.Parallel()
	approvals := clocktest.New(time.Now().Truncate(time.Microsecond))
	ts := newTestServerWith(t, func(d *api.Deps) { d.MachineLogin.Clock = approvals })
	machineKey := newSigningKey(t)
	login := struct{ Code string }{ts.openMachineLogin(t, machineKey, testApprover, "example-host-devbox")}

	status, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": login.Code})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/machine-logins/lookup = %d: %s", status, body)
	}
	looked := decode[wireRecord](t, body)
	if looked.Kind != "launcher_credential" || looked.State != "pending" || looked.Approver != testApprover {
		t.Fatalf("lookup = %+v, want kind=launcher_credential state=pending approver=%s", looked, testApprover)
	}

	if looked.Enrollment != nil {
		t.Fatalf("machine record enrollment = %+v, want nil (no requesting enrollment)", looked.Enrollment)
	}
	if looked.LifetimeSeconds == nil || *looked.LifetimeSeconds != int((7*24*time.Hour).Seconds()) {
		t.Fatalf("machine record lifetime_seconds = %v, want the credential's week", looked.LifetimeSeconds)
	}

	status, body = ts.ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": "mallory", "code": login.Code})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_APPROVER" {
		t.Fatalf("approve machine record as mallory = %d %s, want 403 NOT_APPROVER", status, body)
	}

	status, body = ts.ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": testApprover, "code": login.Code})
	if status != http.StatusOK {
		t.Fatalf("approve machine record = %d: %s", status, body)
	}
	approved := decode[struct {
		State        string  `json:"state"`
		CredentialID *string `json:"credential_id"`
	}](t, body)
	if approved.State != "approved" || approved.CredentialID == nil || *approved.CredentialID == "" {
		t.Fatalf("approve response = %+v, want state=approved with a credential_id", approved)
	}
	credentialID := *approved.CredentialID

	var minted time.Time
	if err := ts.Store.Pool.QueryRow(context.Background(), `select expires_at from launcher_credentials where id=$1`, credentialID).Scan(&minted); err != nil {
		t.Fatalf("read the minted credential's expiry: %v", err)
	}
	if want := approvals.Now().Add(7 * 24 * time.Hour); !minted.Equal(want) {
		t.Fatalf("minted credential expires %s, want CredentialLifetime from the approval on the service's clock, %s", minted, want)
	}
	if decided := ts.record(t, looked.RecordID).Decided; decided == nil || decided.CredentialID != credentialID {
		t.Fatalf("decided machine record = %+v, want its decision to name credential %s", decided, credentialID)
	}

	sessionKey := newSigningKey(t)
	sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	status, body = ts.launcher(t, machineKey, credentialID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "session-" + t.Name(), "operator": testApprover, "thumbprint": sessionThumbprint,
	})
	if status != http.StatusCreated {
		t.Fatalf("POST /v1/enrollments (launcher proof) = %d, want 201: %s", status, body)
	}
	created := decode[struct {
		EnrollmentID string `json:"enrollment_id"`
	}](t, body)
	if created.EnrollmentID == "" {
		t.Fatalf("created enrollment has no id: %s", body)
	}

	status, body = ts.launcher(t, machineKey, credentialID, http.MethodDelete, "/v1/enrollments/"+created.EnrollmentID, nil)
	if status != http.StatusNoContent {
		t.Fatalf("DELETE /v1/enrollments/{id} = %d, want 204: %s", status, body)
	}
}

func TestMachineLoginLookupUnknownCodeIsNoSuchCode(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	status, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": "ZZZZ-ZZZZ"})
	if status != http.StatusNotFound {
		t.Fatalf("lookup unknown code = %d, want 404: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "NO_SUCH_CODE" {
		t.Fatalf("code = %q, want NO_SUCH_CODE", werr.Code)
	}
}

func TestAgentSecretRequestLifecycle(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)

	const sessionID = "sess-agent-secret-lifecycle"
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it for the demo", "DEEL_API_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": sessionID})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests = %d, want 200: %s", status, body)
	}
	created := decode[wireCreateRequestResponse](t, body)
	if created.State != "pending" || created.RecordID == nil || *created.RecordID == "" {
		t.Fatalf("create response = %+v, want state=pending with a record_id", created)
	}
	requestID, recordID := created.RequestID, *created.RecordID
	page := ts.URL + "/approve/" + recordID
	if created.ApproveURL == nil || *created.ApproveURL != page {
		t.Fatalf("create response approve_url = %v, want the record's page %s", created.ApproveURL, page)
	}

	status, body = ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending = %d: %s", status, body)
	}
	pendingList := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body)
	found := false
	for _, p := range pendingList.Pending {
		if p.RecordID == recordID {
			found = true
			if p.Kind != "agent_secret" || len(p.Identifiers) != 1 || p.Identifiers[0] != "DEEL_API_KEY" {
				t.Fatalf("pending entry = %+v, want kind=agent_secret identifiers=[DEEL_API_KEY]", p)
			}
			if p.Session.Request == nil || *p.Session.Request != sessionID || p.Session.Enrollment != nil {
				t.Fatalf("pending entry session = %+v, want request=%s and no enrollment session_id (this box enrolled none)", p.Session, sessionID)
			}
			if p.ApproveURL == nil || *p.ApproveURL != page {
				t.Fatalf("pending entry approve_url = %v, want the record's page %s", p.ApproveURL, page)
			}
		}
	}
	if !found {
		t.Fatalf("GET /v1/pending = %+v, want record %s listed", pendingList, recordID)
	}

	readBack := ts.record(t, recordID)
	if readBack.State != "pending" || readBack.Approver != testApprover {
		t.Fatalf("record = %+v, want pending with approver %s", readBack, testApprover)
	}
	if readBack.Enrollment == nil || readBack.Enrollment.Kind != "session" || readBack.Enrollment.Operator != testApprover || readBack.Enrollment.Slot != "" {
		t.Fatalf("record enrollment = %+v, want kind=session operator=%s and no slot", readBack.Enrollment, testApprover)
	}
	if readBack.LifetimeSeconds == nil || *readBack.LifetimeSeconds != 900 {
		t.Fatalf("record lifetime_seconds = %v, want 900, the 15-minute default for a human-tier request naming no lifetime", readBack.LifetimeSeconds)
	}
	if readBack.Session.Request != sessionID || readBack.Session.Enrollment != "" {
		t.Fatalf("record session = %+v, want request=%s and no enrollment session_id", readBack.Session, sessionID)
	}

	ts.decide(t, testApprover, recordID, true)

	decidedRead := ts.record(t, recordID)
	if decidedRead.State != "approved" || decidedRead.Decided == nil || decidedRead.Decided.Event != "approved" || decidedRead.Decided.CredentialID != "" {
		t.Fatalf("decided record = %+v, want state=approved with its approved event and no credential", decidedRead)
	}
	if decidedRead.Session.Request != sessionID {
		t.Fatalf("decided record session = %+v, want request=%s still named after approval", decidedRead.Session, sessionID)
	}

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/requests/{id} = %d: %s", status, body)
	}
	statusResp := decode[wireRequestStatus](t, body)
	if statusResp.State != "granted" || statusResp.GrantID == nil || *statusResp.GrantID == "" {
		t.Fatalf("request status = %+v, want granted with a grant_id", statusResp)
	}
	if statusResp.Decision == nil || statusResp.Decision.By != testApprover {
		t.Fatalf("request decision = %+v, want by=%s", statusResp.Decision, testApprover)
	}
	if statusResp.ApproveURL != nil {
		t.Fatalf("granted request's approve_url = %q, want none once it is no longer pending", *statusResp.ApproveURL)
	}
	grantID := *statusResp.GrantID

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/grants/{id}/values = %d: %s", status, body)
	}
	values := decode[struct {
		Values map[string]string `json:"values"`
	}](t, body)
	if values.Values["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("values = %+v, want DEEL_API_KEY=deel-v1", values.Values)
	}

	status, body = ts.ui(t, http.MethodGet, "/v1/grants?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grants = %d: %s", status, body)
	}
	grantList := decode[struct {
		Grants []wireApproverGrant `json:"grants"`
	}](t, body)
	var listed *wireApproverGrant
	for i, g := range grantList.Grants {
		if g.GrantID == grantID {
			listed = &grantList.Grants[i]
		}
	}
	if listed == nil {
		t.Fatalf("GET /v1/grants = %+v, want grant %s listed", grantList, grantID)
	}
	if len(listed.Names) != 1 || listed.Names[0] != "DEEL_API_KEY" || listed.Granted != "approval" || listed.Approver == nil || *listed.Approver != testApprover ||
		listed.RecordID == nil || *listed.RecordID != recordID || listed.Enrollment.Slot != nil {
		t.Fatalf("listed grant = %+v, want names [DEEL_API_KEY] granted on approval by %s, resting on record %s, on an enrollment with no slot", listed, testApprover, recordID)
	}
	if listed.DecidedBy == nil || *listed.DecidedBy != testApprover {
		t.Fatalf("listed grant decided_by = %v, want %s, who approved it", listed.DecidedBy, testApprover)
	}
	if listed.ExpiresAt == nil || !listed.ExpiresAt.Equal(listed.CreatedAt.Add(15*time.Minute)) {
		t.Fatalf("listed grant expires_at = %v, want 15 minutes after the grant was made at %s, the default for a human-tier request naming no lifetime", listed.ExpiresAt, listed.CreatedAt)
	}

	status, body = ts.ui(t, http.MethodPost, "/v1/grants/"+grantID+"/revoke-by-approver",
		map[string]any{"approver": "mallory"})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_APPROVER" {
		t.Fatalf("revoke-by-approver as mallory = %d %s, want 403 NOT_APPROVER", status, body)
	}
	status, body = ts.ui(t, http.MethodPost, "/v1/grants/"+grantID+"/revoke-by-approver",
		map[string]any{"approver": testApprover})
	if status != http.StatusOK {
		t.Fatalf("revoke-by-approver = %d: %s", status, body)
	}

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusForbidden {
		t.Fatalf("values after revoke = %d, want 403: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "GRANT_NOT_LIVE" {
		t.Fatalf("code = %q, want GRANT_NOT_LIVE", werr.Code)
	}

	status, body = ts.ui(t, http.MethodGet, "/v1/grants?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/grants (after revoke) = %d: %s", status, body)
	}
	grantList = decode[struct {
		Grants []wireApproverGrant `json:"grants"`
	}](t, body)
	for _, g := range grantList.Grants {
		if g.GrantID == grantID {
			t.Fatalf("revoked grant %s still listed: %+v", grantID, grantList)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRequestWithProofTypJWSIs400(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")

	proofNotRequest, err := proof.Sign(sessionKey, enrollmentID, http.MethodPost, ts.URL+"/v1/requests", time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": proofNotRequest, "session_id": nil})
	if status != http.StatusBadRequest {
		t.Fatalf("POST /v1/requests (proof-typ JWS) = %d, want 400: %s", status, body)
	}
}

func TestCreateRequestWithUnknownSecretNameIs400UnknownSecret(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	purgeAt := time.Now().Add(24 * time.Hour)
	deleted := policytest.Secret("DELETED_KEY", testApprover, policy.TierHuman, "v1")
	deleted.DeletedAt = &purgeAt
	ts.Secrets.Put(deleted)
	ts.Secrets.Put(refusedSecret("UNOWNED_KEY"))
	for name, want := range map[string]string{"NOT_A_REAL_SECRET": "absent", "DELETED_KEY": "deleted, human tier", "UNOWNED_KEY": "held, no owner"} {
		held, ok := ts.Secrets.Get(policytest.ID(name))
		got := "held"
		switch {
		case !ok:
			got = "absent"
		case held.DeletedAt != nil:
			got = "deleted, " + held.Tags[policy.TagTier] + " tier"
		case held.Tags[policy.TagOwner] == "":
			got = "held, no owner"
		}
		if got != want {
			t.Fatalf("the store holds %s as %q before the requests, want %q", name, got, want)
		}
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	ask := func(names ...string) (int, []byte) {
		t.Helper()
		compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it", names...)
		return ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": compact, "session_id": nil})
	}
	answers := map[string]answerRead{}
	for _, names := range [][]string{{"NOT_A_REAL_SECRET"}, {"github.leg_ion"}, {"DELETED_KEY"}, {"UNOWNED_KEY"}, {"run", "WORKER_TOKEN"}} {
		status, body := ask(names...)
		if status != http.StatusBadRequest {
			t.Fatalf("POST /v1/requests (%v) = %d, want 400: %s", names, status, body)
		}
		werr := decode[wireError](t, body)
		if werr.Code != "UNKNOWN_SECRET" {
			t.Fatalf("POST /v1/requests (%v): code = %q, want UNKNOWN_SECRET", names, werr.Code)
		}
		refused := names[0] + ": "
		if !strings.HasPrefix(werr.Error, refused) || strings.Contains(werr.Error, "WORKER_TOKEN") {
			t.Errorf("POST /v1/requests (%v): error = %q, want it to begin %q and name no served secret", names, werr.Error, refused)
		}
		answer := answerOf(t, status, body)
		answer.body = strings.Replace(answer.body, refused, "", 1)
		answers[names[0]] = answer
	}
	requireSameAnswers(t, "a request, its own name left out", answers)

	deleted.DeletedAt = nil
	for name, repaired := range map[string]memory.Secret{"DELETED_KEY": deleted, "UNOWNED_KEY": policytest.Secret("UNOWNED_KEY", testApprover, policy.TierAgent, "v1")} {
		ts.Secrets.Put(repaired)
		status, body := ask(name)
		if status != http.StatusOK || decode[wireCreateRequestResponse](t, body).State != "pending" {
			t.Fatalf("POST /v1/requests (%s) once nothing is wrong with the secret = %d %s; want 200 pending", name, status, body)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRequestForASourceOrARefusedProfileIs403(t *testing.T) {
	t.Parallel()
	ts := newProfiledTestServer(t, policytest.ProfilesFile(
		`{"name": "GITHUB_READ", "source": "APP_KEY", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`,
		`{"name": "GHOST_READ", "source": "NO_SUCH_APP", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}}}`,
	), func(*api.Deps) {})
	ts.Secrets.Put(policytest.TypeSecret("APP_KEY", testApprover, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	ts.Secrets.Put(policytest.TypeSecret("OTHER_APP", testApprover, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	ts.Secrets.Put(policytest.TypeSecret("github.alice", "alice@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	for _, name := range []string{"APP_KEY", "OTHER_APP", "github.alice"} {
		if status, body := ts.sessionReread(t, name); status != http.StatusOK {
			t.Fatalf("reread %s = %d %s", name, status, body)
		}
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	for _, row := range []struct {
		name, code string
		says       []string
	}{
		{"APP_KEY", "SERVED_ONLY_AS_PROFILES", []string{"APP_KEY", "GITHUB_READ"}},
		{"GHOST_READ", "PROFILE_REFUSED", []string{"GHOST_READ", policy.ReasonProfileSourceMissing, "NO_SUCH_APP"}},
		{"OTHER_APP", "PROFILE_REFUSED", []string{"OTHER_APP", policy.ReasonGitHubAppByName, "no profile"}},
		{"github.alice", "PROFILE_REFUSED", []string{"github.alice", policy.ReasonGitHubAppByName, "github.alice.read"}},
	} {
		compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it", row.name)
		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": compact, "session_id": nil})
		werr := decode[wireError](t, body)
		if status != http.StatusForbidden || werr.Code != row.code {
			t.Errorf("POST /v1/requests (%s) = %d %s; want 403 %s", row.name, status, body, row.code)
			continue
		}
		for _, said := range row.says {
			if !strings.Contains(werr.Error, said) {
				t.Errorf("POST /v1/requests (%s)'s message %q does not name %q", row.name, werr.Error, said)
			}
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRequestForASecretWaitingForItsValueIs400PendingValue(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	waiting := policytest.Secret("TYPED_KEY", testApprover, policy.TierAgent, "")
	waiting.Tags[secretstore.CreateLabel] = "0123456789abcdef0123456789abcdef"
	created := time.Now()
	waiting.CreatedAt = &created
	ts.Secrets.Put(waiting)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it", "TYPED_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	werr := decode[wireError](t, body)
	if status != http.StatusBadRequest || werr.Code != "PENDING_VALUE" || !strings.Contains(werr.Error, "TYPED_KEY") || !strings.Contains(werr.Error, "ask again") {
		t.Fatalf("POST /v1/requests (a secret waiting for its value) = %d %s; want 400 PENDING_VALUE naming TYPED_KEY and saying to ask again", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestAnAutomaticGrantReturnedNearExpiryStillReleases(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, key := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	ask := func(lifetime int) string {
		t.Helper()
		compact := signAgentSecretRequestFor(t, key, ts.URL, "read the worker token", lifetime, "WORKER_TOKEN")
		status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", map[string]any{"request": compact})
		answer := decode[wireCreateRequestResponse](t, body)
		if (status != http.StatusOK && status != http.StatusCreated) || answer.State != "granted" || answer.GrantID == nil {
			t.Fatalf("POST /v1/requests = %d %s; want a granted request", status, body)
		}
		return *answer.GrantID
	}
	read := func(id string) (int, []byte) {
		return ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+id+"/values", nil)
	}
	setExpiry := func(id, remaining string) {
		t.Helper()
		if _, err := ts.Store.Pool.Exec(t.Context(), `update grants set expires_at=clock_timestamp()+$2::interval where id=$1`, id, remaining); err != nil {
			t.Fatalf("move grant's expiry: %v", err)
		}
	}
	first := ask(60)
	if got := ask(60); got != first {
		t.Fatalf("new request with a fresh grant = %s; want reuse of %s", got, first)
	}
	setExpiry(first, "5 seconds")
	if status, body := read(first); status != http.StatusOK {
		t.Fatalf("read the old grant before expiry = %d %s; want 200", status, body)
	}

	got := ask(60)
	setExpiry(first, "-1 second")
	if status, body := read(got); status != http.StatusOK {
		t.Fatalf("read the returned grant = %d %s; want 200 after the original grant expires", status, body)
	} else if values := decode[struct{ Values map[string]string }](t, body).Values; values["WORKER_TOKEN"] != "worker-v1" {
		t.Fatal("the returned grant did not release WORKER_TOKEN")
	}
	if status, body := read(first); status != http.StatusForbidden || decode[wireError](t, body).Code != "GRANT_NOT_LIVE" {
		t.Fatalf("read the expired original grant = %d %s; want 403 GRANT_NOT_LIVE", status, body)
	}

	short := ask(10)
	if got := ask(10); got != short {
		t.Fatalf("new request with a fresh 10-second grant = %s; want reuse of %s", got, short)
	}
}

func (ts *testServer) askForGrant(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, name string, lifetime int, fresh bool) wireCreateRequestResponse {
	t.Helper()
	const reason = "read the fixture secret"
	var compact string
	if lifetime == 0 {
		compact = signAgentSecretRequest(t, key, ts.URL, reason, name)
	} else {
		compact = signAgentSecretRequestFor(t, key, ts.URL, reason, lifetime, name)
	}
	payload := map[string]any{
		"request":    compact,
		"session_id": "session-a",
	}
	if fresh {
		payload["fresh_grant"] = true
	}
	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", payload)
	if status != http.StatusOK {
		t.Fatalf("create %s with lifetime %d and fresh_grant=%t = %d %s, want 200", name, lifetime, fresh, status, body)
	}
	return decode[wireCreateRequestResponse](t, body)
}

func TestFreshGrantCreatesADifferentRequestAndGrant(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, key := ts.newSessionEnrollment(t, t.Name(), testApprover)

	first := ts.askForGrant(t, enrollmentID, key, "WORKER_TOKEN", 0, false)
	if first.State != "granted" || first.RequestID == "" || first.GrantID == nil || *first.GrantID == "" || first.FreshGrant {
		t.Fatalf("first create = %+v, want an ordinary granted request", first)
	}
	if _, err := ts.Store.Pool.Exec(t.Context(), `update requests set policy_revision = null where id = $1`, first.RequestID); err != nil {
		t.Fatal(err)
	}
	if again := ts.askForGrant(t, enrollmentID, key, "WORKER_TOKEN", 0, false); again.State != "granted" ||
		again.RequestID != first.RequestID || again.GrantID == nil || *again.GrantID != *first.GrantID || again.FreshGrant {
		t.Fatalf("ordinary create = %+v, want request %s and its existing grant %s", again, first.RequestID, *first.GrantID)
	}

	fresh := ts.askForGrant(t, enrollmentID, key, "WORKER_TOKEN", 0, true)
	if fresh.State != "granted" || !fresh.FreshGrant || fresh.RequestID == "" || fresh.RequestID == first.RequestID ||
		fresh.GrantID == nil || *fresh.GrantID == "" || *fresh.GrantID == *first.GrantID {
		t.Fatalf("fresh create = %+v, want acknowledged new request and grant, distinct from %s and %s", fresh, first.RequestID, *first.GrantID)
	}
	var revision *int64
	if err := ts.Store.Pool.QueryRow(t.Context(), `select policy_revision from requests where id = $1`, fresh.RequestID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if want := ts.machine.Policy.Get().Head.Revision; revision == nil || *revision != want {
		t.Fatalf("fresh request revision = %v, want current revision %d", revision, want)
	}
}

func TestFreshGrantCreatesItsOwnPendingRequest(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, key := ts.newSessionEnrollment(t, t.Name(), testApprover)

	first := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", 0, false)
	if first.State != "pending" || first.RequestID == "" || first.RecordID == nil || *first.RecordID == "" || first.GrantID != nil {
		t.Fatalf("first create = %+v, want a pending request with an approval record", first)
	}
	if again := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", 0, false); again.State != "pending" ||
		again.RequestID != first.RequestID || !again.Coalesced || again.FreshGrant {
		t.Fatalf("ordinary create = %+v, want to join pending request %s", again, first.RequestID)
	}

	fresh := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", 0, true)
	if fresh.State != "pending" || !fresh.FreshGrant || fresh.Coalesced || fresh.GrantID != nil ||
		fresh.RequestID == "" || fresh.RequestID == first.RequestID ||
		fresh.RecordID == nil || *fresh.RecordID == "" || *fresh.RecordID == *first.RecordID {
		t.Fatalf("fresh create = %+v, want acknowledged new pending request and record, distinct from %s and %s", fresh, first.RequestID, *first.RecordID)
	}
}

func TestOrdinaryRequestJoinsTheMatchingPendingRequest(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	older := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", 60, false)
	newer := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", 120, true)
	if older.State != "pending" || newer.State != "pending" || older.RequestID == "" ||
		newer.RequestID == "" || newer.RequestID == older.RequestID || !newer.FreshGrant {
		t.Fatalf("created %+v and %+v, want two distinct pending requests", older, newer)
	}
	for _, row := range []struct {
		lifetime int
		want     string
	}{{60, older.RequestID}, {120, newer.RequestID}} {
		got := ts.askForGrant(t, enrollmentID, key, "DEEL_API_KEY", row.lifetime, false)
		if got.State != "pending" || !got.Coalesced || got.FreshGrant || got.RequestID != row.want {
			t.Errorf("ordinary request for %d seconds gave %+v, want to join %s", row.lifetime, got, row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRequestWithMaxGrantNeedsLifetime(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	limited := policytest.TypeSecret("LIMITED_KEY", testApprover, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	limited.Tags[policy.TagMaxGrant] = "1h"
	ts.Secrets.Put(limited)
	if status, body := ts.sessionReread(t, "LIMITED_KEY"); status != http.StatusOK {
		t.Fatalf("reread LIMITED_KEY = %d %s", status, body)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need limited login", "LIMITED_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusBadRequest {
		t.Fatalf("POST /v1/requests = %d, want 400: %s", status, body)
	}
	reply := decode[wireError](t, body)
	if reply.Code != "GRANT_REQUIRES_LIFETIME" || !strings.Contains(reply.Error, "LIMITED_KEY") || !strings.Contains(reply.Error, "1h") {
		t.Fatalf("POST /v1/requests = %+v, want GRANT_REQUIRES_LIFETIME naming LIMITED_KEY and 1h", reply)
	}
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAFailedMintIs502MintFailed(t *testing.T) {
	logged := policytest.CaptureLog(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.TypeMinter{
			policy.TypeGoogleLogin: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				return secrets.Minted{}, fmt.Errorf("%w: Google login needs a new sign-in: invalid_grant (invalid_rapt)", secrets.ErrMintRefused)
			}},
		}
	})
	const canary = "refresh-not-a-secret-canary-4e1d"
	stored := `{"type":"authorized_user","client_id":"client","client_secret":"secret","refresh_token":"` + canary + `"}`
	ts.Secrets.Put(policytest.TypeSecret("LAPSED_LOGIN", testApprover, policy.TierAgent, policy.TypeGoogleLogin, stored))
	if status, body := ts.sessionReread(t, "LAPSED_LOGIN"); status != http.StatusOK {
		t.Fatalf("reread LAPSED_LOGIN = %d %s", status, body)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "read login", "LAPSED_LOGIN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %s, want an automatic grant", body)
	}
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	reply := decode[wireError](t, body)
	if status != http.StatusBadGateway || reply.Code != "MINT_FAILED" || !strings.Contains(reply.Error, "invalid_rapt") || strings.Contains(reply.Error, canary) {
		t.Fatalf("POST values = %d %+v, want 502 MINT_FAILED naming invalid_rapt and not the stored refresh token", status, reply)
	}
	line := ""
	for l := range strings.Lines(logged.String()) {
		if strings.Contains(l, requests.MintFailedMessage) {
			line = l
		}
	}
	for _, want := range []string{"ERROR " + requests.MintFailedMessage, "name=LAPSED_LOGIN", "type=google-login", "class=refused", "invalid_rapt"} {
		if !strings.Contains(line, want) {
			t.Fatalf("mint failure log line %q does not hold %q (log: %q)", line, want, logged.String())
		}
	}
	if strings.Contains(logged.String(), canary) {
		t.Fatalf("the broker's log holds the stored refresh token: %q", logged.String())
	}
}

func TestAReleasedGoogleTokenRefusesAnotherGrantWithItsExpiry(t *testing.T) {
	for _, rejectBody := range []bool{false, true} {
		name := "normal_response"
		if rejectBody {
			name = "body_write_rejected"
		}
		t.Run(name, func(t *testing.T) { checkGoogleTokenHandoff(t, rejectBody) })
	}
}

type rejectingResponseBody struct {
	*httptest.ResponseRecorder
	writes int
}

func (w *rejectingResponseBody) Write([]byte) (int, error) {
	w.writes++
	return 0, io.ErrClosedPipe
}

func checkGoogleTokenHandoff(t *testing.T, rejectBody bool) {
	t.Helper()
	logged := policytest.CaptureLog(t)
	const account = "test-robot@example-project.iam.gserviceaccount.com"
	expiry := time.Now().UTC().Truncate(time.Second).Add(45 * time.Minute)
	var mints atomic.Int32
	ts := newBrokerTestServer(t, "", nil, nil, func(loader *policy.Loader) {
		loader.Configuration.ServiceAccounts = map[string]string{"GOOGLE_FIRST": account, "GOOGLE_SECOND": account}
		for name := range loader.Configuration.ServiceAccounts {
			source := policytest.TypeSecret(name, testApprover, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
			source.Tags[policy.TagOneLiveToken] = "true"
			loader.Store.(*memory.Store).Put(source)
		}
	}, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.TypeMinter{
			policy.TypeGoogleServiceAccount: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				mints.Add(1)
				return secrets.Minted{Value: "fixture-google-token", Expires: expiry}, nil
			}},
		}
	})
	first, key := ts.newSessionEnrollment(t, "google-first", testApprover)
	status, body := ts.session(t, key, first, http.MethodPost, "/v1/requests", map[string]any{
		"request": signAgentSecretRequest(t, key, ts.URL, "read both", "GOOGLE_FIRST", "GOOGLE_SECOND"),
	})
	if status != http.StatusBadRequest || decode[wireError](t, body).Code != "DUPLICATE_GOOGLE_ACCOUNT" {
		t.Fatalf("request for both names = %d %s; want DUPLICATE_GOOGLE_ACCOUNT", status, body)
	}
	approve := func(enrollment string, key *ecdsa.PrivateKey) string {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, "read the project", "GOOGLE_FIRST"),
		})
		created := decode[wireCreateRequestResponse](t, body)
		if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
			t.Fatalf("create = %d %s; want a pending approval", status, body)
		}
		ts.decide(t, testApprover, *created.RecordID, true)
		status, body = ts.session(t, key, enrollment, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
		granted := decode[wireRequestStatus](t, body)
		if status != http.StatusOK || granted.GrantID == nil {
			t.Fatalf("status after approval = %d %s; want a grant", status, body)
		}
		return *granted.GrantID
	}
	grant := approve(first, key)
	response := httptest.NewRecorder()
	failed := &rejectingResponseBody{ResponseRecorder: response}
	var writer http.ResponseWriter = response
	if rejectBody {
		writer = failed
	}
	ts.handler.ServeHTTP(writer, ts.sessionCall(t, key, first, http.MethodPost, "/v1/grants/"+grant+"/values", nil, nil))
	if response.Code != http.StatusOK {
		t.Fatalf("first release = %d %s; want status 200", response.Code, response.Body)
	}
	if rejectBody {
		if failed.writes != 1 || response.Body.Len() != 0 {
			t.Fatalf("first release tried %d writes and accepted %d bytes; want one write and zero accepted bytes", failed.writes, response.Body.Len())
		}
	} else if !strings.Contains(response.Body.String(), "fixture-google-token") {
		t.Fatalf("first release = %s; want the token", response.Body)
	}
	second, key := ts.newSessionEnrollment(t, "google-second", testApprover)
	path := "/v1/grants/" + approve(second, key) + "/values"
	status, body = ts.session(t, key, second, http.MethodPost, path, nil)
	reply := decode[wireError](t, body)
	if status != http.StatusConflict || reply.Code != "ACCOUNT_TOKEN_LIVE" || !strings.Contains(reply.Error, expiry.Format(time.RFC3339)) ||
		strings.Contains(string(body), "fixture-google-token") || mints.Load() != 1 {
		t.Fatalf("second release = %d %s, %d mints; want ACCOUNT_TOKEN_LIVE with the expiry and no second mint", status, body, mints.Load())
	}
	if status, body = ts.session(t, key, second, http.MethodPost, path, nil); status != http.StatusForbidden || decode[wireError](t, body).Code != "GRANT_NOT_LIVE" {
		t.Fatalf("retry of the refused grant = %d %s; want GRANT_NOT_LIVE", status, body)
	}
	var failures []string
	for line := range strings.Lines(logged.String()) {
		if strings.Contains(line, "grant values response write failed") {
			failures = append(failures, line)
		}
	}
	if !rejectBody {
		if len(failures) != 0 {
			t.Fatalf("normal response logged a write failure: %q", failures)
		}
		return
	}
	if len(failures) != 1 {
		t.Fatalf("zero accepted bytes, next approved release refused with the original expiry and one mint, but got %d response write failure logs; want one", len(failures))
	}
	line := failures[0]
	for _, want := range []string{"grant=" + grant, "account=" + account, "expires_at=" + expiry.Format(time.RFC3339), "held until the token expires"} {
		if !strings.Contains(line, want) {
			t.Errorf("response write failure log %q does not contain %q", line, want)
		}
	}
	if strings.Contains(line, "fixture-google-token") {
		t.Error("response write failure log contains the credential")
	}
	t.Log(strings.TrimSpace(line))
}

// TestAMintInProgressIs409AccountTokenPending: while one release of a one-live-token account waits
// on its mint, another session's approved release of the account is answered 409
// ACCOUNT_TOKEN_PENDING with the reservation's expiry, mints nothing and keeps its grant live: once
// the first mint hands its token out, the same grant's next release is 409 ACCOUNT_TOKEN_LIVE.
func TestAMintInProgressIs409AccountTokenPending(t *testing.T) {
	t.Parallel()
	const account = "test-robot@example-project.iam.gserviceaccount.com"
	expiry := time.Now().UTC().Truncate(time.Second).Add(45 * time.Minute)
	minting, finish := make(chan struct{}), make(chan struct{})
	var mints atomic.Int32
	ts := newBrokerTestServer(t, "", nil, nil, func(loader *policy.Loader) {
		loader.Configuration.ServiceAccounts = map[string]string{"GOOGLE_FIRST": account}
		source := policytest.TypeSecret("GOOGLE_FIRST", testApprover, policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+account+`"}`)
		source.Tags[policy.TagOneLiveToken] = "true"
		loader.Store.(*memory.Store).Put(source)
	}, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.TypeMinter{
			policy.TypeGoogleServiceAccount: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				if mints.Add(1) == 1 {
					close(minting)
					<-finish
				}
				return secrets.Minted{Value: "fixture-google-token", Expires: expiry}, nil
			}},
		}
	})
	released := false
	allowMint := func() {
		if !released {
			released = true
			close(finish)
		}
	}
	t.Cleanup(allowMint)
	approve := func(enrollment string, key *ecdsa.PrivateKey) string {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, "read the project", "GOOGLE_FIRST"),
		})
		created := decode[wireCreateRequestResponse](t, body)
		if status != http.StatusOK || created.State != "pending" || created.RecordID == nil {
			t.Fatalf("create = %d %s; want a pending approval", status, body)
		}
		ts.decide(t, testApprover, *created.RecordID, true)
		status, body = ts.session(t, key, enrollment, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
		granted := decode[wireRequestStatus](t, body)
		if status != http.StatusOK || granted.GrantID == nil {
			t.Fatalf("status after approval = %d %s; want a grant", status, body)
		}
		return *granted.GrantID
	}
	first, firstKey := ts.newSessionEnrollment(t, "google-first", testApprover)
	firstCall := ts.sessionCall(t, firstKey, first, http.MethodPost, "/v1/grants/"+approve(first, firstKey)+"/values", nil, nil)
	firstResponse := httptest.NewRecorder()
	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		ts.handler.ServeHTTP(firstResponse, firstCall)
	}()
	testwait.Receive(t, "the first release to reach its mint", minting)
	second, secondKey := ts.newSessionEnrollment(t, "google-second", testApprover)
	path := "/v1/grants/" + approve(second, secondKey) + "/values"
	status, body := ts.session(t, secondKey, second, http.MethodPost, path, nil)
	reply := decode[wireError](t, body)
	var reserved bool
	var expires time.Time
	if err := ts.Store.Pool.QueryRow(t.Context(), `select not released, expires_at from google_account_live_tokens where account = $1`, account).Scan(&reserved, &expires); err != nil {
		t.Fatalf("read the first release's reservation of %s: %v", account, err)
	}
	if want := expires.UTC().Format(time.RFC3339Nano); status != http.StatusConflict || reply.Code != "ACCOUNT_TOKEN_PENDING" || !reserved || !strings.HasSuffix(reply.Error, " "+want) ||
		strings.Contains(string(body), "fixture-google-token") || mints.Load() != 1 {
		t.Fatalf("release during the first mint = %d %s, %d mints, reservation row unreleased %t; want 409 ACCOUNT_TOKEN_PENDING ending with the reservation's expiry %s and no second mint", status, body, mints.Load(), reserved, want)
	}
	allowMint()
	testwait.Receive(t, "the first release to answer", firstDone)
	if firstResponse.Code != http.StatusOK || !strings.Contains(firstResponse.Body.String(), "fixture-google-token") {
		t.Fatalf("first release = %d %s; want the token", firstResponse.Code, firstResponse.Body)
	}
	status, body = ts.session(t, secondKey, second, http.MethodPost, path, nil)
	if reply := decode[wireError](t, body); status != http.StatusConflict || reply.Code != "ACCOUNT_TOKEN_LIVE" || mints.Load() != 1 {
		t.Fatalf("the pending grant's next release = %d %s, %d mints; want its grant live and refused 409 ACCOUNT_TOKEN_LIVE", status, body, mints.Load())
	}
}

func TestCreateRequestNeedingTwoApproversIs400MixedApprovers(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need both", "DEEL_API_KEY", "SHARED_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusBadRequest || decode[wireError](t, body).Code != "MIXED_APPROVERS" {
		t.Fatalf("POST /v1/requests (DEEL_API_KEY, SHARED_KEY) = %d %s, want 400 MIXED_APPROVERS", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestCreateRequestWithAnotherLifetimeWhilePendingIs409RequestPending(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	first := signAgentSecretRequestFor(t, sessionKey, ts.URL, "two minutes", 120, "DEEL_API_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": first, "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("first POST /v1/requests = %d %s", status, body)
	}
	firstReply := decode[wireCreateRequestResponse](t, body)
	if firstReply.RecordID == nil {
		t.Fatalf("first request = %+v, want pending record", firstReply)
	}
	second := signAgentSecretRequestFor(t, sessionKey, ts.URL, "five minutes", 300, "DEEL_API_KEY")
	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": second, "session_id": nil})
	err := decode[wireError](t, body)
	if status != http.StatusConflict || err.Code != "REQUEST_PENDING" || !strings.Contains(err.Error, firstReply.RequestID) {
		t.Fatalf("second POST /v1/requests = %d %+v, want 409 REQUEST_PENDING naming %s", status, err, firstReply.RequestID)
	}
}

func TestCreateRequestWithInvalidSessionIDIs400SessionIDInput(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it", "DEEL_API_KEY")
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": strings.Repeat("a", 129)})
	if status != http.StatusBadRequest {
		t.Fatalf("POST /v1/requests (session_id too long) = %d, want 400: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "SESSION_ID_INPUT" {
		t.Fatalf("code = %q, want SESSION_ID_INPUT", werr.Code)
	}
}

// If this test fails because it is brittle, delete it.
func TestAListedCallerDecidingASecretRequestGetsDecideOnBrokerPage(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "checking who may decide this request", "DEEL_API_KEY")
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	recordID := *created.RecordID
	page := ts.URL + "/approve/" + recordID
	written := func() []string {
		t.Helper()
		return ts.column(t, `select concat_ws(' ',
			(select count(*) from credential_request_events where record_id=$1),
			(select count(*) from grants), (select count(*) from audit))`, recordID)
	}
	before := written()

	for _, route := range []string{"approve", "deny"} {
		for name, decision := range map[string]any{
			"the approver":     map[string]any{"approver": testApprover},
			"another login":    map[string]any{"approver": "mallory"},
			"no approver":      map[string]any{},
			"a code":           map[string]any{"approver": testApprover, "code": "ABCD-EFGH"},
			"not a decision":   map[string]any{"approve": true},
			"the anyone token": map[string]any{"approver": record.AnyoneApprover},
		} {
			status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/"+route, decision)
			refusal := decode[wirePageRefusal](t, body)
			if status != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != page || !strings.Contains(refusal.Error, page) {
				t.Fatalf("%s naming %s = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", route, name, status, body, page)
			}
		}
		status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+strings.Repeat("0", 64)+"/"+route, map[string]any{"approver": testApprover})
		if status != http.StatusNotFound || decode[wireError](t, body).Code != "NOT_FOUND" {
			t.Fatalf("%s of an id no record has = %d %s, want 404 NOT_FOUND", route, status, body)
		}
	}
	if got := ts.record(t, recordID); got.State != "pending" || got.Decided != nil {
		t.Fatalf("record after the refused decisions = %+v, want still pending", got)
	}
	if after := written(); !slices.Equal(after, before) {
		t.Fatalf("events, grants and audit rows = %v after the refused decisions, want %v as before", after, before)
	}

	machineKey := newSigningKey(t)
	code := ts.openMachineLogin(t, machineKey, testApprover, "example-host-devbox")
	_, body = ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	login := decode[wireRecord](t, body).RecordID
	if status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+login+"/approve", map[string]any{"approver": testApprover}); status != http.StatusBadRequest || decode[wireError](t, body).Code != "CODE_REQUIRED" {
		t.Fatalf("approve a machine login without its code = %d %s, want 400 CODE_REQUIRED", status, body)
	}
	if status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+login+"/approve", map[string]any{"approver": testApprover, "code": code}); status != http.StatusOK {
		t.Fatalf("approve a machine login with its code = %d %s, want 200", status, body)
	}

	ts.decide(t, testApprover, recordID, false)
	if got := ts.record(t, recordID); got.State != "denied" || got.Decided == nil || got.Decided.Login != testApprover {
		t.Fatalf("record after its approver's deny on the page = %+v, want denied by %s", got, testApprover)
	}
	status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", map[string]any{"approver": testApprover})
	if status != http.StatusForbidden || decode[wirePageRefusal](t, body).Code != "DECIDE_ON_BROKER_PAGE" {
		t.Fatalf("approve the decided record = %d %s, want 403 DECIDE_ON_BROKER_PAGE", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestDecidingASecretRequestOnABrokerWithNoPageNamesTheSwitch(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) { d.Approval = nil })
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "a request an earlier run left", "DEEL_API_KEY")
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	recordID := *decode[wireCreateRequestResponse](t, body).RecordID
	for _, route := range []string{"approve", "deny"} {
		status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/"+route, map[string]any{"approver": testApprover})
		var refusal map[string]any
		if err := json.Unmarshal(body, &refusal); err != nil {
			t.Fatalf("%s = %d %s: %v", route, status, body, err)
		}
		msg, _ := refusal["error"].(string)
		_, named := refusal["approve_url"]
		if status != http.StatusForbidden || refusal["code"] != "DECIDE_ON_BROKER_PAGE" || named ||
			!strings.Contains(msg, "BROKER_SIGNIN=off") || strings.Contains(msg, "/approve/") {
			t.Fatalf("%s of a secret request with no page = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming BROKER_SIGNIN=off and no page", route, status, body)
		}
	}
	if got := ts.record(t, recordID); got.State != "pending" || got.Decided != nil {
		t.Fatalf("record after the refused decisions = %+v, want still pending", got)
	}
	machineKey := newSigningKey(t)
	code := ts.openMachineLogin(t, machineKey, testApprover, "example-host-devbox")
	_, body = ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	login := decode[wireRecord](t, body).RecordID
	if status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+login+"/approve", map[string]any{"approver": testApprover, "code": code}); status != http.StatusOK {
		t.Fatalf("approve a machine login with its code = %d %s, want 200", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryAnswerNamingAPendingSecretRequestLinksItsPage(t *testing.T) {
	t.Parallel()
	ts := newApproverTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	request := func(names ...string) wireCreateRequestResponse {
		t.Helper()
		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "checking which answers link the record's page", names...), "session_id": nil})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/requests %v = %d: %s", names, status, body)
		}
		return decode[wireCreateRequestResponse](t, body)
	}
	status := func(requestID string) wireRequestStatus {
		t.Helper()
		code, body := ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
		if code != http.StatusOK {
			t.Fatalf("GET /v1/requests/%s = %d: %s", requestID, code, body)
		}
		return decode[wireRequestStatus](t, body)
	}

	pending := request("DEEL_API_KEY")
	if pending.RecordID == nil || *pending.RecordID == "" {
		t.Fatalf("a pending request has no record ID: %+v", pending)
	}
	page := ts.URL + "/approve/" + *pending.RecordID
	if pending.State != "pending" || pending.ApproveURL == nil || *pending.ApproveURL != page {
		t.Fatalf("a pending request = %+v, want approve_url %s", pending, page)
	}
	if got := status(pending.RequestID); got.ApproveURL == nil || *got.ApproveURL != page {
		t.Fatalf("a pending request's status = %+v, want approve_url %s", got, page)
	}
	if again := request("DEEL_API_KEY"); !again.Coalesced || again.ApproveURL == nil || *again.ApproveURL != page {
		t.Fatalf("the same request again = %+v, want it coalesced with approve_url %s", again, page)
	}
	granted := request("WORKER_TOKEN")
	if granted.State != "granted" || granted.ApproveURL != nil {
		t.Fatalf("a request granted at once = %+v, want no approve_url", granted)
	}
	if got := status(granted.RequestID); got.ApproveURL != nil {
		t.Fatalf("a request granted at once's status has approve_url %q, want none", *got.ApproveURL)
	}
	if denied := request("SERVICE_KEY"); denied.State != "denied" || denied.RecordID != nil || denied.ApproveURL != nil {
		t.Fatalf("a request denied at once = %+v, want no record and no approve_url", denied)
	}

	code := ts.openMachineLogin(t, newSigningKey(t), testApprover, "example-host-devbox")
	codeStatus, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	if codeStatus != http.StatusOK {
		t.Fatalf("lookup the machine login = %d %s, want 200", codeStatus, body)
	}
	login := decode[wireRecord](t, body).RecordID
	if login == "" || login == *pending.RecordID {
		t.Fatalf("lookup the machine login = %q, want a record other than %q", login, *pending.RecordID)
	}
	codeStatus, body = ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if codeStatus != http.StatusOK {
		t.Fatalf("list pending records = %d %s, want 200", codeStatus, body)
	}
	rows := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending
	if len(rows) != 2 {
		t.Fatalf("GET /v1/pending = %s, want the secret request and the machine login", body)
	}
	var foundRequest, foundLogin bool
	for _, row := range rows {
		switch row.RecordID {
		case *pending.RecordID:
			foundRequest = true
			if row.ApproveURL == nil || *row.ApproveURL != page || row.DispatchScopes != nil {
				t.Errorf("the secret request's row = %+v, want approve_url %s and no dispatch_scopes", row, page)
			}
		case login:
			foundLogin = true
			if row.ApproveURL != nil || row.DispatchScopes != nil {
				t.Errorf("the machine login's row = %+v, want no approve_url and no dispatch_scopes", row)
			}
		}
	}
	if !foundRequest || !foundLogin {
		t.Fatalf("pending list = %s, want records %s and %s", body, *pending.RecordID, login)
	}

	ts.decide(t, testApprover, *pending.RecordID, true)
	if got := status(pending.RequestID); got.State != "granted" || got.ApproveURL != nil {
		t.Fatalf("the approved request's status = %+v, want granted with no approve_url", got)
	}
}

func TestABrokerWithNoPageLinksNoPageForAPendingRequest(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) { d.Approval = nil })
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)
	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "a request an earlier run left", "DEEL_API_KEY"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "pending" || created.RecordID == nil || created.ApproveURL != nil {
		t.Fatalf("POST /v1/requests on a broker with no page = %d %s, want pending on a record with no approve_url", status, body)
	}
	code, body := ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
	if got := decode[wireRequestStatus](t, body); code != http.StatusOK || got.State != "pending" || got.ApproveURL != nil {
		t.Fatalf("GET /v1/requests/%s on a broker with no page = %d %s, want pending with no approve_url", created.RequestID, code, body)
	}
	_, body = ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	rows := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending
	if len(rows) != 1 || rows[0].RecordID != *created.RecordID || rows[0].ApproveURL != nil {
		t.Fatalf("GET /v1/pending on a broker with no page = %s, want the request's row with no approve_url", body)
	}
}

func TestRecordCancelledWithNoEventLeavesThePendingList(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	create := func(reason string) wireCreateRequestResponse {
		t.Helper()
		_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, reason, "DEEL_API_KEY"), "session_id": nil})
		created := decode[wireCreateRequestResponse](t, body)
		if created.State != "pending" || created.RecordID == nil {
			t.Fatalf("create %q = %s, want a pending request with a record", reason, body)
		}
		return created
	}

	ended := create("asked before its session ended")
	cancelledAt := time.Now().Add(-time.Hour).UTC().Truncate(time.Microsecond)
	if _, err := ts.Store.Pool.Exec(context.Background(), `update requests set state='cancelled', decided_at=$2, decided_by='broker',
		decision_detail='the requesting enrollment ended: its lease lapsed' where id=$1`, ended.RequestID, cancelledAt); err != nil {
		t.Fatalf("cancel the request with no record event: %v", err)
	}
	pending := create("still waiting")
	machineLogin := func(host string) (recordID, code string) {
		t.Helper()
		code = ts.openMachineLogin(t, newSigningKey(t), testApprover, host)
		_, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
		return decode[wireRecord](t, body).RecordID, code
	}
	login, _ := machineLogin("example-host-devbox")
	denied, deniedCode := machineLogin("example-host-denied")
	if status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+denied+"/deny",
		map[string]any{"approver": testApprover, "code": deniedCode}); status != http.StatusOK {
		t.Fatalf("deny the second machine login = %d: %s", status, body)
	}

	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending = %d: %s", status, body)
	}
	var listed []string
	for _, entry := range decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending {
		listed = append(listed, entry.RecordID)
	}
	if want := []string{login, *pending.RecordID}; !slices.Equal(listed, want) {
		t.Fatalf("GET /v1/pending lists %v, want the machine login and the pending request's record, newest first: %v", listed, want)
	}

	if read := ts.record(t, *ended.RecordID); read.State != "cancelled" || read.Decided == nil || read.Decided.Event != "cancelled" || !read.Decided.At.Equal(cancelledAt) {
		t.Fatalf("record of the cancelled request = %+v, want state cancelled, decided cancelled at %s", read, cancelledAt)
	}
	if read := ts.record(t, *pending.RecordID); read.State != "pending" || read.Decided != nil {
		t.Fatalf("record of the pending request = %+v, want pending and undecided", read)
	}
}

func TestCancelRequestThenCancelAgainIsTerminal(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "checking a session cancels its own request once", "DEEL_API_KEY")
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests/"+created.RequestID+"/cancel", nil)
	if status != http.StatusOK {
		t.Fatalf("cancel = %d: %s", status, body)
	}
	cancelled := decode[stateBody](t, body)
	if cancelled.State != "cancelled" {
		t.Fatalf("cancel response = %+v, want state=cancelled", cancelled)
	}

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests/"+created.RequestID+"/cancel", nil)
	if status != http.StatusConflict {
		t.Fatalf("second cancel = %d, want 409: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "REQUEST_TERMINAL" {
		t.Fatalf("code = %q, want REQUEST_TERMINAL", werr.Code)
	}
}

// If this test fails because it is brittle, delete it.
func TestRevokeGrantBySession(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	compact := signAgentSecretRequest(t, sessionKey, ts.URL, "checking a session revokes its own grant", "DEEL_API_KEY")
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	grantID := ts.approveAs(t, created, testApprover)

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/revoke", nil)
	if status != http.StatusOK {
		t.Fatalf("session revoke = %d: %s", status, body)
	}
	revoked := decode[stateBody](t, body)
	if revoked.State != "revoked" {
		t.Fatalf("revoke response = %+v, want state=revoked", revoked)
	}

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusForbidden {
		t.Fatalf("values after session revoke = %d, want 403: %s", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestRenewAndReadSelf(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/enrollments/"+enrollmentID+"/renew", nil)
	if status != http.StatusOK {
		t.Fatalf("renew = %d: %s", status, body)
	}
	renewed := decode[struct {
		LeaseExpiresAt time.Time `json:"lease_expires_at"`
	}](t, body)
	var live bool
	if err := ts.Store.Pool.QueryRow(context.Background(), `select $1::timestamptz > now()`, renewed.LeaseExpiresAt).Scan(&live); err != nil {
		t.Fatalf("read the renewed lease against the database's clock: %v", err)
	}
	if !live {
		t.Fatalf("renewed lease %v is not in the future", renewed.LeaseExpiresAt)
	}

	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/enrollments/self", nil)
	if status != http.StatusOK {
		t.Fatalf("read self = %d: %s", status, body)
	}
	self := decode[struct {
		EnrollmentID string `json:"enrollment_id"`
		Kind         string `json:"kind"`
		Operator     string `json:"operator"`
	}](t, body)
	if self.EnrollmentID != enrollmentID || self.Kind != "session" || self.Operator != "sjawhar" {
		t.Fatalf("self = %+v, want id=%s kind=session operator=sjawhar", self, enrollmentID)
	}
}

func TestPathValidation(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)

	status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/not-a-valid-record-id/approve", map[string]any{"approver": testApprover})
	if status != http.StatusBadRequest {
		t.Fatalf("approve with a bad record id = %d, want 400: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "RECORD_ID_INPUT" {
		t.Fatalf("code = %q, want RECORD_ID_INPUT", werr.Code)
	}

	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	status, body = ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/not-a-uuid/values", nil)
	if status != http.StatusBadRequest {
		t.Fatalf("POST values with a bad grant id = %d, want 400: %s", status, body)
	}
	werr = decode[wireError](t, body)
	if werr.Code != "GRANT_ID_INPUT" {
		t.Fatalf("code = %q, want GRANT_ID_INPUT", werr.Code)
	}
}

func TestEachPersonsMachineLoginSpendsTheirOwnBucket(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
			PerAccount: ratelimit.Limit{Every: time.Hour, Burst: 100},
		}
	})
	login := func(loginHint, service string) int {
		t.Helper()
		status, _ := ts.deviceLogin(t, newSigningKey(t), loginHint, "example-host-cluster", service)
		return status
	}
	for _, c := range []struct {
		name, loginHint, service string
		want                     int
	}{
		{"a service's device-code login naming a person", testApprover, "legion-daemon", http.StatusBadRequest},
		{"a person's machine login naming the word service", "service", "", http.StatusOK},
		{"a person's machine login naming a service's bare name", "other-service", "", http.StatusOK},
		{"the person the service's login named", testApprover, "", http.StatusOK},
		{"a second login naming that person", testApprover, "", http.StatusTooManyRequests},
	} {
		if got := login(c.loginHint, c.service); got != c.want {
			t.Fatalf("%s = %d, want %d", c.name, got, c.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestAPersonsMachineLoginNamingNoOneIsRefused(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	for _, hint := range []string{"", record.AnyoneApprover} {
		status, body := ts.deviceLogin(t, newSigningKey(t), hint, "example-host-devbox", "")
		if desc, _ := body["error_description"].(string); status != http.StatusBadRequest || body["error"] != "invalid_request" || !strings.HasPrefix(desc, "REQUEST_INVALID: ") {
			t.Fatalf("a person's machine login with login_hint %q = %d %v, want 400 invalid_request REQUEST_INVALID", hint, status, body)
		}
	}
	if got := ts.column(t, `select count(*)::text from credential_requests`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("credential-request records = %v, want none", got)
	}
}

func TestOneEnrollmentGivesEachRequestingSessionItsOwnCard(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollment, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	ask := func(session, reason string) wireCreateRequestResponse {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, reason, "DEEL_API_KEY"), "session_id": session,
		})
		if status != http.StatusOK {
			t.Fatalf("%s: create = %d %s, want 200", session, status, body)
		}
		r := decode[wireCreateRequestResponse](t, body)
		if r.State != "pending" || r.RecordID == nil || r.ApproveURL == nil {
			t.Fatalf("%s: create = %+v, want a pending request with an approval card", session, r)
		}
		return r
	}
	a := ask("session-a", "read the invoice")
	if again := ask("session-a", "read the invoice"); again.RequestID != a.RequestID {
		t.Fatalf("same session got request %s, want original %s", again.RequestID, a.RequestID)
	}
	b := ask("session-b", "review the invoice")
	if b.RequestID == a.RequestID || *b.RecordID == *a.RecordID || *b.ApproveURL == *a.ApproveURL {
		t.Fatalf("session B got session A's request or approval card: A = %+v, B = %+v", a, b)
	}
}

func TestCancelNamesTheSessionThatMadeTheRequest(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollment, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set session_id='' where id=$1`, enrollment); err != nil {
		t.Fatal(err)
	}
	ask := func() string {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, "read the invoice", "DEEL_API_KEY"), "session_id": "session-a",
		})
		if status != http.StatusOK {
			t.Fatalf("create = %d %s, want 200", status, body)
		}
		r := decode[wireCreateRequestResponse](t, body)
		if r.State != "pending" {
			t.Fatalf("create state = %q, want pending", r.State)
		}
		return "/v1/requests/" + r.RequestID + "/cancel"
	}
	path := ask()
	status, body := ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "session-b"})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_YOURS" || !strings.Contains(string(body), "another session") {
		t.Fatalf("session B's cancel = %d %s, want 403 NOT_YOURS", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "invalid session"})
	if refusal := decode[wireError](t, body); status != http.StatusBadRequest || refusal.Code != "SESSION_ID_INPUT" ||
		!strings.Contains(string(body), "no whitespace or control character") || strings.Contains(string(body), "pod/") {
		t.Fatalf("invalid session on shared enrollment: cancel = %d %s, want 400 SESSION_ID_INPUT describing the action rule", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "session-a"})
	if status != http.StatusOK || decode[stateBody](t, body).State != "cancelled" {
		t.Fatalf("session A's cancel = %d %s, want 200 cancelled", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, ask(), nil)
	if status != http.StatusOK || decode[stateBody](t, body).State != "cancelled" {
		t.Fatalf("a bodyless cancel = %d %s, want 200 cancelled", status, body)
	}
}

func TestSelfAndPendingListNameTheRequestSessionsAndReasons(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollment, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set session_id='' where id=$1`, enrollment); err != nil {
		t.Fatal(err)
	}
	ask := func(name, session, reason string) wireCreateRequestResponse {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, reason, name), "session_id": session,
		})
		if status != http.StatusOK {
			t.Fatalf("create %s = %d %s, want 200", name, status, body)
		}
		return decode[wireCreateRequestResponse](t, body)
	}
	pending := ask("DEEL_API_KEY", "session-a", "read the invoice")
	granted := ask("WORKER_TOKEN", "session-b", "read the worker token")
	if pending.State != "pending" || pending.RecordID == nil || granted.State != "granted" || granted.GrantID == nil {
		t.Fatalf("want a pending request with a record and a grant; got %+v and %+v", pending, granted)
	}
	status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	if status != http.StatusOK {
		t.Fatalf("pending list = %d %s, want 200", status, body)
	}
	list := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body)
	if len(list.Pending) != 1 || list.Pending[0].RecordID != *pending.RecordID ||
		list.Pending[0].Session.Request == nil || *list.Pending[0].Session.Request != "session-a" ||
		list.Pending[0].Reason != "read the invoice" {
		t.Errorf("pending list = %+v, want session-a's invoice request", list.Pending)
	}
	status, body = ts.session(t, key, enrollment, http.MethodGet, "/v1/enrollments/self", nil)
	if status != http.StatusOK {
		t.Fatalf("self = %d %s, want 200", status, body)
	}
	type row struct {
		RequestID string `json:"request_id"`
		SessionID string `json:"session_id"`
		Reason    string `json:"reason"`
	}
	self := decode[struct {
		Grants  []row `json:"grants"`
		Pending []row `json:"pending_requests"`
	}](t, body)
	if want := (row{pending.RequestID, "session-a", "read the invoice"}); len(self.Pending) != 1 || self.Pending[0] != want {
		t.Errorf("self pending requests = %+v, want %+v", self.Pending, want)
	}
	if want := (row{granted.RequestID, "session-b", "read the worker token"}); len(self.Grants) != 1 || self.Grants[0] != want {
		t.Errorf("self grants = %+v, want %+v", self.Grants, want)
	}
}

func TestTheEnrollmentPendingCapDoesNotNameAJoinableRequest(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollment, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	var oldest string
	for i := 1; i <= 17; i++ {
		session := fmt.Sprintf("session-%d", i)
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, "read the invoice", "DEEL_API_KEY"), "session_id": session,
		})
		if i == 17 {
			if status != http.StatusConflict || decode[wireError](t, body).Code != "PENDING_REQUEST_LIMIT" ||
				!strings.Contains(string(body), oldest) || strings.Contains(string(body), "request "+oldest+" is still pending") {
				t.Fatalf("session 17: create = %d %s, want 409 PENDING_REQUEST_LIMIT naming %s without a joinable request", status, body, oldest)
			}
			return
		}
		if status != http.StatusOK {
			t.Fatalf("session %d: create = %d %s, want 200", i, status, body)
		}
		r := decode[wireCreateRequestResponse](t, body)
		if i == 1 {
			oldest = r.RequestID
		}
		if r.State != "pending" || r.RecordID == nil || (i > 1 && r.RequestID == oldest) {
			t.Fatalf("session %d: create = %+v, want its own pending request", i, r)
		}
	}
}

func TestGrantRevokeNamesTheSessionThatRequestedIt(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollment, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
	if _, err := ts.Store.Pool.Exec(t.Context(), `update enrollments set session_id='' where id=$1`, enrollment); err != nil {
		t.Fatal(err)
	}
	ask := func() string {
		t.Helper()
		status, body := ts.session(t, key, enrollment, http.MethodPost, "/v1/requests", map[string]any{
			"request": signAgentSecretRequest(t, key, ts.URL, "read the worker token", "WORKER_TOKEN"), "session_id": "session-a",
		})
		if status != http.StatusOK {
			t.Fatalf("create = %d %s, want 200", status, body)
		}
		r := decode[wireCreateRequestResponse](t, body)
		if r.GrantID == nil {
			t.Fatalf("create = %+v, want a grant", r)
		}
		return "/v1/grants/" + *r.GrantID + "/revoke"
	}
	path := ask()
	status, body := ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "session-b"})
	if status != http.StatusForbidden || decode[wireError](t, body).Code != "NOT_YOURS" || !strings.Contains(string(body), "another session") {
		t.Fatalf("session B's revoke = %d %s, want 403 NOT_YOURS", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "invalid session"})
	if refusal := decode[wireError](t, body); status != http.StatusBadRequest || refusal.Code != "SESSION_ID_INPUT" ||
		!strings.Contains(string(body), "no whitespace or control character") || strings.Contains(string(body), "pod/") {
		t.Fatalf("invalid session on shared enrollment: revoke = %d %s, want 400 SESSION_ID_INPUT describing the action rule", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, path, map[string]string{"session_id": "session-a"})
	if status != http.StatusOK {
		t.Fatalf("session A's revoke = %d %s, want 200", status, body)
	}
	status, body = ts.session(t, key, enrollment, http.MethodPost, ask(), nil)
	if status != http.StatusOK {
		t.Fatalf("bodyless revoke = %d %s, want 200", status, body)
	}
}

func TestCreateLocksTheCanonicalEnrollmentID(t *testing.T) {
	t.Parallel()
	for _, spelling := range []string{"canonical", "upper-case"} {
		t.Run(spelling, func(t *testing.T) {
			ts := newTestServer(t)
			id, key := ts.newSessionEnrollment(t, t.Name(), testApprover)
			caller := id
			if spelling == "upper-case" {
				caller = strings.ToUpper(id)
				if caller == id {
					t.Fatal("the canonical UUID needs at least one lower-case digit")
				}
			}
			tx, err := ts.Store.Pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(t.Context())
			if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(hashtextextended($1, 0))`,
				`["`+id+`","DEEL_API_KEY"]`); err != nil {
				t.Fatal(err)
			}
			type reply struct {
				status int
				body   []byte
			}
			request := signAgentSecretRequest(t, key, ts.URL, "read the invoice", "DEEL_API_KEY")
			answered := make(chan reply, 1)
			go func() {
				status, body := ts.session(t, key, caller, http.MethodPost, "/v1/requests",
					map[string]string{"request": request, "session_id": "session-a"})
				answered <- reply{status, body}
			}()
			early := testwait.Until(t, "a reply or a waiter on the canonical enrollment lock", func() (*reply, bool) {
				select {
				case got := <-answered:
					return &got, true
				default:
				}
				var waiting bool
				const waitingForThisLock = `select exists(select 1 from pg_locks h join pg_locks w
					using (locktype,database,classid,objid,objsubid)
					where h.pid=pg_backend_pid() and h.granted and not w.granted and h.locktype='advisory')`
				if err := tx.QueryRow(t.Context(), waitingForThisLock).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				return nil, waiting
			})
			if early != nil {
				t.Fatalf("request returned HTTP %d %s while its canonical enrollment lock was held", early.status, early.body)
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-answered:
				if got.status != http.StatusOK || decode[wireCreateRequestResponse](t, got.body).State != "pending" {
					t.Fatalf("request after lock release = HTTP %d %s, want pending", got.status, got.body)
				}
			case <-testwait.Context(t).Done():
				t.Fatal("request did not resume after lock release")
			}
		})
	}
}
