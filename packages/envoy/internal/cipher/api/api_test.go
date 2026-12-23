// api_test.go mounts the real broker handlers (api.Register) on a real Postgres test store — no
// fakes: every dependency (enroll.Service, requests.Machine, machine.Service, the approval page) is
// the genuine article, wired exactly as cmd/cipherd/main.go wires it, with real signed
// request/proof JWS objects. A machine login's decision is a call from a listed service account,
// presenting its own projected token, naming the approver's login in the body — the request
// Dispatch's server sends. A secret request's decision is made on the broker's own approval page,
// by the person signed in at the test's provider (decide). It rebuilds route-level coverage for
// every row of routes_table.go's table.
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

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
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
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/testwait"
)

// testApprover owns DEEL_API_KEY, a human-tier secret, so every request for it is an approval
// request to them; they are also every machine login's login_hint below.
const (
	testApprover = "sami@example.com"
	// dispatchAccount is the ServiceAccount BROKER_API_ACCOUNTS names as the caller "dispatch",
	// the one that reaches the routes Dispatch's server calls; unlistedAccount is a real account
	// of the same cluster that it does not name.
	dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	dispatchCaller  = "dispatch"
	unlistedAccount = "system:serviceaccount:example-ns:example-stranger"
)

// testServer is a live broker HTTP server (real handlers, real Postgres) plus a direct handle to
// its store — needed to seed fixtures (an enrollment, a launcher credential) the API itself has
// no route to create directly — the memory.Store standing in for Secrets Manager, which a test
// writes to as a person would, and the local OIDC issuer its pod verifier trusts, which mints the
// projected service-account tokens a pod enrollment presents.
type testServer struct {
	URL       string
	Store     *store.Store
	Secrets   *memory.Store
	podIssuer *oidctest.Issuer
	podKey    *oidctest.Key
	// machine is the broker's requests.Machine, which reads a record as the approval page does.
	machine *requests.Machine
	// uiToken is dispatchAccount's own projected token, the credential the routes Dispatch's
	// server calls take; minted once per server so a test may send it from a goroutine too.
	uiToken string
	// ServiceLogins is the broker's live BROKER_SERVICE_LOGINS, daemonAccount and
	// otherDaemonAccount each logging in as legion-daemon; a test removes an entry to take an
	// account off it.
	ServiceLogins map[string]enroll.ServiceLogin
	// registry is the server's own metrics, the answer recorder's broker_answers_total among them.
	registry *metrics.Registry
	// sessions is the store the enrollment route binds session names through
	// (enroll.Service.Sessions). A test pairs two accounts on it (SetSessionPairs) before the
	// server serves an enrollment, as cmd/cipherd reads BROKER_SESSION_ACCOUNT_PAIRS into it before
	// the broker serves.
	sessions *oauthstore.Store
	// handler is what the server serves, behind the answer recorder: a row that must end a
	// request's context at a moment of its own serves the request through it directly.
	handler http.Handler
}

// podAudience is the audience the test server's pod verifier checks and podToken mints for.
const podAudience = "legion-broker-pod"

// registrationAudience is the test server's BROKER_POD_REGISTRATION_AUDIENCE: the second audience
// POST /v1/oauth/exchange/pod-sessions accepts a pod token at, of the same issuer as podAudience.
const registrationAudience = "legion-broker-pod-registration"

// daemonAccount and otherDaemonAccount are the ServiceAccounts the test server's
// BROKER_SERVICE_LOGINS lets log in as legion-daemon with their tokens, as two Legion daemons' own
// accounts do.
const (
	daemonAccount      = "system:serviceaccount:legion-system:legion-daemon-test"
	otherDaemonAccount = "system:serviceaccount:legion-system:legion-daemon-other"
)

// newTestServer holds three secrets: DEEL_API_KEY, human-tier, which testApprover owns and so
// approves for every requester; WORKER_TOKEN, shared and agent-tier, which every session and pod
// gets at once; and SHARED_KEY, shared and human-tier, which anyone signed in approves. It wires a
// real pod verifier against a local OIDC issuer, as cmd/cipherd/main.go does when
// BROKER_K8S_OIDC_ISSUER is set, and a second at registrationAudience, as it does when
// BROKER_POD_REGISTRATION_AUDIENCE is set, and mounts api.Register on an httptest.Server so every
// proof's htu and every request object's aud have one real, consistent PublicURL to check against.
func newTestServer(t *testing.T) *testServer {
	t.Helper()
	return newTestServerWith(t, func(*api.Deps) {})
}

// newTestServerWith is newTestServer with adjust applied to the api.Deps it registers, for a test
// that needs one dependency wired otherwise, such as a tighter rate limit.
func newTestServerWith(t *testing.T, adjust func(*api.Deps)) *testServer {
	t.Helper()
	return newProfiledTestServer(t, "", adjust)
}

// newProfiledTestServer is newTestServerWith whose deployment's profiles file is file, or that has
// none for "", as the broker's BROKER_PROFILES_FILE is set or not. providerOptions configure the
// OAuth provider it builds (ciphertest.NewOAuthProvider), for a test that needs one wired
// otherwise, such as one whose token exchange has a Google issuer. Its server clock is the clock
// adapter clocktest.TimeoutsAtGiveUp over clock.Real(), whose WithTimeout ends at the test's
// give-up, and its arm is testwait.BoundArm: newTestServerOf says what each reaches.
func newProfiledTestServer(t *testing.T, file string, adjust func(*api.Deps), providerOptions ...ciphertest.ProviderOption) *testServer {
	t.Helper()
	return newTestServerOf(t, file, clocktest.TimeoutsAtGiveUp(t, clock.Real()), testwait.BoundArm(t), adjust, providerOptions...)
}

// newTestServerOf is newProfiledTestServer on clk and arm in place of its clock adapter and arm.
// clk is the clock the answer recorder reads each request's arrival on (answer.MiddlewareOn) and
// the server's (api.Deps.Clock), which counts a held read's wait and arms each route's bound
// (WithTimeout); nil is clock.Real(). A test of the hold hands it a clocktest.Fake
// (newHoldServer). The policy and the request machine keep the real clock, so the 600-second
// fence (requests.PolicyAgeLimit) reads the policy's validation on the clock its loads stamp it
// with, and the policy's reload ticker is no timer of clk's, whose armed timers a hold or a
// route-bound test reads as the server's own. arm reaches the exchange's keys deadline and the
// issuer reads of this server's Kubernetes provider and of its OAuth provider's registry
// (kubernetes.Config.WaitArm, ciphertest.WithKeysWaitArm); nil keeps their production bounds.
// Tests of those bounds pass a nil arm and an unwrapped clk (nil for clock.Real()), so production
// deadlines and clock operations remain intact. providerOptions configure its OAuth provider,
// after the arm.
func newTestServerOf(t *testing.T, file string, clk clock.Clock, arm oidc.WaitArm, adjust func(*api.Deps), providerOptions ...ciphertest.ProviderOption) *testServer {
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
	cur := policytest.Bound(t, loader, st, nil)

	mux := http.NewServeMux()
	// Behind the answer recorder (answer.Middleware), which cmd/cipherd wraps the mux in, inside
	// withRequestDeadline, counting on a registry of the server's own, so every answer a test reads
	// is the one a deployment sends.
	registry := metrics.New()
	handler := answer.MiddlewareOn(mux, answer.NewAnswers(registry), clk)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	issuer := oidctest.New(t)
	podKey := issuer.PublishKey(t, "signing-key")
	// The kubernetes identity provider over the issuer's IssuerSet, as cmd/cipherd's registry
	// holds it: its pod verifiers at the enrolment and the registration audiences and its API
	// caller verifier. Its reads of the issuer wait on arm (oidc.WithWaitArm).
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
	// Wired as cmd/cipherd/main.go wires the enrollment route, so the route refuses a name another
	// principal holds, unless a test pairs that principal's account with the enrolling pod's
	// (testServer.sessions), when the enrollment takes it. It is a store of its own and not the
	// provider's (ciphertest.NewOAuthProvider builds that one), so it holds none of the names the
	// provider's policy fixes (oauthstore.Store.Reserved, which oauth.New sets on the provider's
	// store alone): a pair here would take a name such as ciphertest.ExchangeSession, which the
	// broker, whose one store serves both routes, refuses.
	sessions := oauthstore.New(st.Pool)
	enr.Sessions = sessions

	// BROKER_POD_REGISTRARS: both daemon accounts listed for every pod account this package's
	// tests register — the worker's and the other pods', the rig exchange's two accounts, an
	// account no exchange entry lists, and the first daemon's own account, whose sibling pod a
	// rollout registers — so every test of the route reaches the refusal it asserts. A test of the
	// list itself narrows it with adjust.
	podRegistrars := api.PodRegistrars{}
	for _, registrar := range []string{daemonAccount, otherDaemonAccount} {
		for _, pod := range []string{workerAccount, otherAccount, ciphertest.ExchangeAccount, ciphertest.ExchangeRolesAccount, unlistedAccount, daemonAccount} {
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
		// The page signs people in at the same local issuer, which stands in for every provider.
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, podKey), srv.URL, st, reqMachine),
		// The recorder above reads each arrival on the same clock.
		Clock: clk,
	}
	adjust(&deps)
	api.Register(mux, deps)

	ts := &testServer{URL: srv.URL, Store: st, Secrets: local, podIssuer: issuer, podKey: podKey, machine: reqMachine, ServiceLogins: serviceLogins, registry: registry, sessions: sessions, handler: handler}
	ts.uiToken = ts.accountToken(t, dispatchAccount, "", time.Hour)
	return ts
}

// newSessionEnrollment inserts a live session enrollment (and its backing launcher_credentials
// row) directly, mirroring requests/machine_test.go's own newEnrollment: enroll.Service.Create is
// exercised end to end by the launcher-proof enrollment routes themselves (see
// TestMachineLoginApprovalMintsAKeyBoundLauncherCredentialForEnrollment), so session-route tests
// need only a live row to authenticate a session proof against.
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

// newSigningKey is ciphertest.NewSigningKey, under the name every test file of this package
// calls it by: one P-256 key helper for the whole repository, kept in the package that already
// owns the broker's test rig. It is a variable rather than a wrapper function so that a failure
// inside it is still reported against the caller's line, as that helper's own t.Helper makes it.
var newSigningKey = ciphertest.NewSigningKey

// --- HTTP helpers ---

// req issues method against path with an optional body (marshaled to JSON) and headers, returning
// the decoded status and body bytes. It never follows the caller into asserting a status: every
// test does that itself so a mismatch names the actual body.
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

// ui is req as the listed caller of the routes Dispatch's server calls, presenting that
// account's own projected ServiceAccount token.
func (ts *testServer) ui(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return ts.req(t, method, path, map[string]string{"Authorization": "Bearer " + ts.uiToken}, body)
}

// decide decides the secret request recordID as login on the broker's own approval page, as that
// person does: signed in at the test's provider, from the record's page (ciphertest.Decide).
func (ts *testServer) decide(t *testing.T, login, recordID string, approve bool) {
	t.Helper()
	ciphertest.Decide(t, ts.URL, ts.podIssuer, login, recordID, approve)
}

// record reads recordID as the approval page prints it (requests.Machine.ReadRecord).
func (ts *testServer) record(t *testing.T, recordID string) requests.RecordDetail {
	t.Helper()
	detail, err := ts.machine.ReadRecord(context.Background(), recordID)
	if err != nil {
		t.Fatalf("ReadRecord(%s): %v", recordID, err)
	}
	return detail
}

// session calls method path as the session enrollmentID, with a proof signed by key over the path
// without its query, as agent-secrets signs it: the broker checks a proof's htu against
// BROKER_PUBLIC_URL and the request's path, never its query.
func (ts *testServer) session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	signed, _, _ := strings.Cut(path, "?")
	p, err := proof.Sign(key, enrollmentID, method, ts.URL+signed, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return ts.req(t, method, path, map[string]string{"Proof": p}, body)
}

// sessionReread asks the broker to reread name as a session of its own, freshly enrolled: the
// caller the route answers once the reread is done, with whether the broker serves the name, why
// not and as which type, rather than the 202 it answers at once to a caller with no proof. A row
// that reads what the broker now serves, or that goes on to ask for the secret, rereads this way.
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

// --- wire-shape mirrors of the shared broker contract, for decoding response bodies ---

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

// wireSession is a record's or a pending entry's "session" field (LEGION-587): the request's own
// override and its requesting enrollment's id, read independently.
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
	RecordID    string      `json:"record_id"`
	Kind        string      `json:"kind"`
	Identifiers []string    `json:"identifiers"`
	RequestedAt time.Time   `json:"requested_at"`
	Session     wireSession `json:"session"`
	ApproveURL  *string     `json:"approve_url"`
	State       string      `json:"state"`
	// ExpiresAt is nil for a row that carries no expires_at.
	ExpiresAt *time.Time `json:"expires_at"`
	// DispatchScopes is what a Dispatch sign-in asks for, nil for every other row.
	DispatchScopes *[]string `json:"dispatch_scopes"`
	// Reason is the reason the record's request object signed.
	Reason string `json:"reason"`
}

// wirePageRefusal is a refusal naming the record's approval page.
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

// --- signing helpers ---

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

// signMachineLoginRequest signs a machine login's request object for one launcher_credential
// detail on host, naming service ("" for a person's machine) and carrying loginHint ("" for none).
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

// --- tests ---

// TestHealthzIsPublic also pins what a broker with no Deps.Draining answers, the nil every test
// and every in-process rig leaves it: a process that never stops is never draining, so the ping
// alone decides.
func TestHealthzIsPublic(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	status, _ := ts.req(t, http.MethodGet, "/healthz", nil, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /healthz = %d, want 200", status)
	}
}

// TestHealthzFailsWhileDrainingAndNothingElseDoes pins the drain a stopping pod answers with. The
// code in the body is what is asserted, not the status alone, which a broker that cannot reach
// Postgres answers too. A terminating pod leaves its Service's EndpointSlice concurrently with
// the kubelet beginning termination, so the whole point of failing the health check is that the
// pod goes on serving the requests still being routed to it: GET /v1/settings, a public route of
// the same mux, must answer exactly as it always does while /healthz is refusing.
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

// TestHealthzFailsWhileTheProxyHoldsNoIntermediate: a pod whose proxy has nothing to sign a
// bound host's leaf with answers 503 NO_INTERMEDIATE, so a readiness probe keeps traffic away and
// a roll keeps the old pods, while every other route answers as it always does; once the proxy
// is ready again so is the pod. The reason the proxy gives is in the body.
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

// TestHealthzFailsWhileTheHeadIsBeyondThisProcess: a pod whose profile generation, profile file or
// configuration cannot reach the committed policy head answers GET /healthz 503 POLICY_STALE with
// the reason Deps.PolicyReady gives, so readiness takes it out of its Services, while every other
// route answers as it always does; a pod that can reach the head is ready.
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

// TestARouteDispatchCallsRefusesAnyOtherCredential pins accountAuth's own contract: no bearer, a
// bearer that is not a ServiceAccount token, and a sound token of an account BROKER_API_ACCOUNTS
// does not name are each refused — never silently open. An expired token and one that lives
// longer than an hour from its issue are refused too, each by its own code.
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
	// The listed account's own token reaches the route.
	if status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil); status != http.StatusOK {
		t.Fatalf("GET /v1/pending as the listed caller = %d: %s", status, body)
	}
}

// TestEnrollmentRouteWithOldBearerHeaderIsLauncherInvalid pins that the v8 bearer credential no
// longer authenticates the enrollment routes at all: only a launcher proof (Proof header, "lid"
// claim) does now.
func TestEnrollmentRouteWithOldBearerHeaderIsLauncherInvalid(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	status, body := ts.req(t, http.MethodPost, "/v1/enrollments",
		map[string]string{"Authorization": "Bearer " + "some-v8-style-launcher-token", "Content-Type": "application/json"},
		map[string]any{"kind": "session", "runtime_id": "session-1", "operator": "sjawhar", "thumbprint": "irrelevant"})
	if status != http.StatusUnauthorized {
		t.Fatalf("POST /v1/enrollments (bearer) = %d, want 401: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "LAUNCHER_INVALID" {
		t.Fatalf("code = %q, want LAUNCHER_INVALID", werr.Code)
	}
}

// deviceLogin asks POST /v1/oauth/device_authorization for a machine login signed by key, naming
// loginHint, host and service, with dpop_jkt key's thumbprint, as the helper does. It answers the
// status and the decoded body: the device code and user code, or OAuth's error.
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

// openMachineLogin opens a person's machine login for key on host through the device grant and
// answers its user code, the confirmation code the person types into Dispatch.
func (ts *testServer) openMachineLogin(t *testing.T, key *ecdsa.PrivateKey, loginHint, host string) string {
	t.Helper()
	status, body := ts.deviceLogin(t, key, loginHint, host, "")
	code, _ := body["user_code"].(string)
	if status != http.StatusOK || code == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %v, want 200 and a user code", status, body)
	}
	return code
}

// mintLauncherCredential drives a full typed-code machine login through the HTTP API — the device
// authorization, Dispatch's lookup by code and the approver's approval — and returns the resulting
// launcher credential's id and the machine's own signing key, for tests that just need a live
// launcher credential to sign proofs with.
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

// TestSessionProofRejectedOnLauncherAuthRoute pins authenticate()'s authLauncher guard: a VALID
// session proof (an "eid" claim, signed by a live enrollment's own key) is refused with
// 401 LAUNCHER_INVALID exactly as an unsigned bearer is — it must never be treated as a launcher
// proof merely because it verifies. Without this guard the handler would receive an empty
// enroll.Credential and either fail differently downstream or, worse, succeed with the zero value.
func TestSessionProofRejectedOnLauncherAuthRoute(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")

	status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/enrollments", map[string]any{
		"kind": "session", "runtime_id": "session-other", "operator": "sjawhar", "thumbprint": "irrelevant",
	})
	if status != http.StatusUnauthorized {
		t.Fatalf("POST /v1/enrollments (valid session proof) = %d, want 401: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "LAUNCHER_INVALID" {
		t.Fatalf("code = %q, want LAUNCHER_INVALID", werr.Code)
	}
}

// TestLauncherProofRejectedOnSessionAuthRoute pins the mirror guard on authProof: a VALID
// launcher proof (an "lid" claim, signed by a live launcher credential's own key) is refused with
// 401 PROOF_INVALID — it must never be treated as a session proof merely because it verifies.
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

// TestMachineLoginApprovalMintsAKeyBoundLauncherCredentialForEnrollment drives the whole typed-code
// machine-login flow through the HTTP API end to end, then uses the resulting launcher credential
// to exercise both launcher-proof enrollment routes: deviceAuthorization, lookupMachineLogin,
// approveRecord dispatching to the machine kind (refusing any login but the record's approver),
// createEnrollment, and deleteEnrollment.
func TestMachineLoginApprovalMintsAKeyBoundLauncherCredentialForEnrollment(t *testing.T) {
	t.Parallel()
	// The approval stamps the credential's expiry from the machine-login service's clock, a fake
	// standing at a moment Postgres keeps whole (microseconds), so the expiry is read exactly.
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

	// The code selects the login, but only its approver (the login_hint) decides it.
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

	// The minted launcher credential now authenticates POST /v1/enrollments and DELETE
	// /v1/enrollments/{id} via a launcher proof signed by the machine's own key.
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

// TestTheHandBuiltMachineLoginRoutesAreGone pins the removal of the login helpers before the
// device grant used: POST /v1/launcher-credentials answers the router's 405 (Dispatch's GET on the
// same path remains) and GET /v1/launcher-credentials/{pending} its 404, neither opening a record,
// while the routes Dispatch and the Legion daemon call under the same prefix still answer as they
// did.
func TestTheHandBuiltMachineLoginRoutesAreGone(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	request := signMachineLoginRequest(t, newSigningKey(t), ts.URL, testApprover, "example-host-devbox", "")
	if status, body := ts.req(t, http.MethodPost, "/v1/launcher-credentials", nil, map[string]any{"request": request}); status != http.StatusMethodNotAllowed {
		t.Fatalf("POST /v1/launcher-credentials = %d %s, want 405", status, body)
	}
	for _, pending := range []string{"some-pending-id", uuid.NewString()} {
		if status, body := ts.req(t, http.MethodGet, "/v1/launcher-credentials/"+pending, nil, nil); status != http.StatusNotFound {
			t.Fatalf("GET /v1/launcher-credentials/%s = %d %s, want 404", pending, status, body)
		}
	}
	if got := ts.column(t, `select count(*)::text from credential_requests`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("credential-request records after the removed routes = %v, want none", got)
	}
	if status, body := ts.ui(t, http.MethodGet, "/v1/launcher-credentials?approver="+testApprover, nil); status != http.StatusOK {
		t.Fatalf("Dispatch's GET /v1/launcher-credentials = %d %s, want 200", status, body)
	}
	if status, body := ts.ui(t, http.MethodPost, "/v1/launcher-credentials/"+uuid.NewString()+"/revoke-by-approver", map[string]any{"approver": testApprover}); status != http.StatusNotFound || decode[wireError](t, body).Code != "NOT_FOUND" {
		t.Fatalf("Dispatch's revoke of an unknown login = %d %s, want its own 404 NOT_FOUND", status, body)
	}
	if status, body := ts.tokenLogin(t, "not-a-token", ts.daemonRequest(t, newSigningKey(t))); status != http.StatusUnauthorized {
		t.Fatalf("the daemon's POST /v1/launcher-credentials/token = %d %s, want its own 401", status, body)
	}
}

// TestMachineLoginLookupUnknownCodeIsNoSuchCode pins the 404 NO_SUCH_CODE contract for a code that
// names no pending machine login.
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

// TestApproveMachineRecordWithoutCodeIsCodeRequired pins the 400 CODE_REQUIRED contract: a machine
// record cannot be decided without the confirmation code, even by its own approver.
func TestApproveMachineRecordWithoutCodeIsCodeRequired(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	login := struct{ Code string }{ts.openMachineLogin(t, newSigningKey(t), testApprover, "example-host-devbox")}

	_, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": login.Code})
	looked := decode[wireRecord](t, body)

	status, body := ts.ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": testApprover})
	if status != http.StatusBadRequest {
		t.Fatalf("approve without code = %d, want 400: %s", status, body)
	}
	werr := decode[wireError](t, body)
	if werr.Code != "CODE_REQUIRED" {
		t.Fatalf("code = %q, want CODE_REQUIRED", werr.Code)
	}
}

// TestAgentSecretRequestLifecycle drives an approval-needing agent_secret request end to end:
// creation (session proof, naming an explicit session_id override) answering the record's page,
// the UI's pending list linking that page, the record the page prints (with an enrollment, its
// session, and no code required), approval by the record's approver on the broker's own page, the
// session's own status/values reads, the UI's grant list, and human revocation, refused for any
// login but the approver's.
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
	// Who decided it travels beside whose grant it is. They are one person here and two for a
	// grant the model judge approved, which records the record's own approver and names the
	// judge as its decider; Dispatch's Live grants row reads this field to say who approved it.
	if listed.DecidedBy == nil || *listed.DecidedBy != testApprover {
		t.Fatalf("listed grant decided_by = %v, want %s, who approved it", listed.DecidedBy, testApprover)
	}
	// Judged on the clock that stamped it: the grant's created_at and expires_at come from one
	// now() of the transaction that wrote it (requests' insertGrant), and the listing carries both.
	if listed.ExpiresAt == nil || !listed.ExpiresAt.Equal(listed.CreatedAt.Add(15*time.Minute)) {
		t.Fatalf("listed grant expires_at = %v, want 15 minutes after the grant was made at %s, the default for a human-tier request naming no lifetime", listed.ExpiresAt, listed.CreatedAt)
	}

	// Revoking by approver takes the grant's approver or its enrollment's operator (both
	// testApprover here); any other login is refused.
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

// TestCreateRequestWithProofTypJWSIs400 pins that a proof (not a request object) in the "request"
// field is refused: the two are disjoint JWS typ values by design.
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

// TestCreateRequestWithUnknownSecretNameIs400UnknownSecret pins, over real HTTP, that a request
// naming a secret the policy does not serve is 400 UNKNOWN_SECRET at record time, not folded into
// an ordinary deny decision, and that the request route answers a dotted name that breaks the
// rules of one, by a label that holds an underscore, the same.
func TestCreateRequestWithUnknownSecretNameIs400UnknownSecret(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	for _, name := range []string{"NOT_A_REAL_SECRET", "github.leg_ion"} {
		compact := signAgentSecretRequest(t, sessionKey, ts.URL, "need it", name)
		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": compact, "session_id": nil})
		if status != http.StatusBadRequest {
			t.Fatalf("POST /v1/requests (%s) = %d, want 400: %s", name, status, body)
		}
		werr := decode[wireError](t, body)
		if werr.Code != "UNKNOWN_SECRET" {
			t.Fatalf("POST /v1/requests (%s): code = %q, want UNKNOWN_SECRET", name, werr.Code)
		}
	}
}

// TestCreateRequestForASourceOrARefusedProfileIs403 pins, over real HTTP, the two refusals the
// profiles file gives a name the policy does not serve, each 403 and neither UNKNOWN_SECRET: a
// source asked for by its own name while a profile of another name uses it is
// SERVED_ONLY_AS_PROFILES, naming that profile; and a profile that fails against its source, or a
// github-app secret no profile names, is PROFILE_REFUSED, giving the reason and its detail.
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

// TestCreateRequestForASecretWaitingForItsValueIs400PendingValue pins, over real HTTP, that a
// request naming a secret `agent-secrets secret create` made and has not yet filled is refused 400
// PENDING_VALUE, whose message names the secret and says to ask again once its owner stores the
// value, never UNKNOWN_SECRET, which an agent reads as final.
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
	setExpiry(first, "-1 second") // The first grant crosses its expiry between the two requests.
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

// TestAFailedMintIs502MintFailed: a type secret whose minter fails, such as a Google login that
// needs a new sign-in, answers the session 502 MINT_FAILED with the minter's words, so it can tell
// its person what to fix, rather than an opaque 500; and the broker logs it at ERROR for its
// operator, naming the secret and the error's class, never the stored value: the refresh token
// it holds, a canary no JSON or log quoting changes, is in neither.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAFailedMintIs502MintFailed(t *testing.T) {
	logged := policytest.CaptureLog(t)
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.Machine.Minters = map[string]requests.Minter{
			policy.TypeGoogleLogin: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
				return secrets.Minted{}, fmt.Errorf("%w: Google login needs a new sign-in: invalid_grant (invalid_rapt)", secrets.ErrMintRefused)
			},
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

// TestCreateRequestNeedingTwoApproversIs400MixedApprovers pins, over real HTTP, that a request for
// testApprover's human-tier secret beside a shared human-tier one, whose approver is anyone, is
// refused 400 MIXED_APPROVERS rather than recorded as one decision.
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

// TestCreateRequestWithAnotherLifetimeWhilePendingIs409RequestPending pins one pending request
// per session and secret: changing --ttl cannot create another approver Inbox card.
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

// TestCreateRequestWithInvalidSessionIDIs400SessionIDInput pins, over real HTTP, that a
// session_id override that is too long is refused 400 SESSION_ID_INPUT at record time
// (LEGION-587's hardening). requests.TestCreateRefusesAnInvalidSessionID (machine_test.go)
// already exercises Machine.Create's ValidSessionID bound directly (too-long, whitespace,
// control-character, and the exact-128 boundary); this pins the same bound at the HTTP handler
// boundary, the way UNKNOWN_SECRET and MIXED_APPROVERS are already covered above.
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

// TestAListedCallerDecidingASecretRequestGetsDecideOnBrokerPage pins that the two decide routes
// refuse a secret request to the listed caller that relays a person's decisions: approve and deny
// of an agent_secret record — naming the record's own approver, another login or none, with a
// code or a body that is not one — each answer 403 DECIDE_ON_BROKER_PAGE carrying the record's
// page as approve_url and in the message, and write nothing: the record stays pending, with no
// event, no grant and no audit row. An id no record has is 404 NOT_FOUND to that caller. (A
// caller the broker does not authenticate is refused before any record is read, alike for every
// id: TestTheDecideRoutesAnswerACallerTheyDoNotAuthenticateTheSameForEveryRecordID.) The same
// routes still decide a machine login with its code, and the secret request is decided on the
// broker's page, after which the routes still refuse it.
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

// TestDecidingASecretRequestOnABrokerWithNoPageNamesTheSwitch: a broker with BROKER_SIGNIN=off
// builds no approval page (Deps.Approval nil), so the decide routes' refusal of a secret request
// names no page, since every /approve path is a 404 there, and says why nobody can decide it. The
// record here is one a run with sign-in on left pending, the one kind such a broker can hold
// until its sweep denies it. The code is still DECIDE_ON_BROKER_PAGE, which Dispatch relays, the
// record stays pending, and a machine login is still decided with its code.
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

// TestEveryAnswerNamingAPendingSecretRequestLinksItsPage pins approve_url: GET /v1/pending carries
// it on each agent_secret row and on no machine login's; POST /v1/requests and GET
// /v1/requests/{id} carry it while the request is pending with a record, and neither does for a
// request granted at once, one denied at once, or one no longer pending.
func TestEveryAnswerNamingAPendingSecretRequestLinksItsPage(t *testing.T) {
	t.Parallel()
	// SERVICE_KEY is a service's own secret, which a person's session is denied at once.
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
	_, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	login := decode[wireRecord](t, body).RecordID
	_, body = ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
	rows := decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending
	if len(rows) != 2 {
		t.Fatalf("GET /v1/pending = %s, want the secret request and the machine login", body)
	}
	for _, row := range rows {
		switch row.RecordID {
		case *pending.RecordID:
			if row.ApproveURL == nil || *row.ApproveURL != page || row.DispatchScopes != nil {
				t.Errorf("the secret request's row = %+v, want approve_url %s and no dispatch_scopes", row, page)
			}
		case login:
			if row.ApproveURL != nil || row.DispatchScopes != nil {
				t.Errorf("the machine login's row = %+v, want no approve_url and no dispatch_scopes", row)
			}
		}
	}

	ts.decide(t, testApprover, *pending.RecordID, true)
	if got := status(pending.RequestID); got.State != "granted" || got.ApproveURL != nil {
		t.Fatalf("the approved request's status = %+v, want granted with no approve_url", got)
	}
}

// TestABrokerWithNoPageLinksNoPageForAPendingRequest: a broker with BROKER_SIGNIN=off builds no
// approval page (Deps.Approval nil), so every /approve path is a 404 there, and no answer naming a
// pending secret request links one. The request here is one a run with sign-in on would have left
// pending, the one kind such a broker can hold until its sweep ends it: POST /v1/requests, GET
// /v1/requests/{id} and its row in GET /v1/pending all leave approve_url out while it is still
// pending and listed. TestEveryAnswerNamingAPendingSecretRequestLinksItsPage is the control: the
// same answers with a page carry the link.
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

// TestTheRecordReadRouteIsGone pins that the broker answers no GET /v1/credential-requests/{record}
// at all: that route existed only so Dispatch's record page could read a record while the broker
// had no approval page of its own, and the broker now decides a secret request on its own page.
// The record this test reads back is one the store holds and the old route answered 200 for, so
// what the 404 says is that the mux has no such route, not that the record is missing.
func TestTheRecordReadRouteIsGone(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), "sjawhar")
	_, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "checking the record read route is gone", "DEEL_API_KEY"), "session_id": nil})
	recordID := *decode[wireCreateRequestResponse](t, body).RecordID

	status, body := ts.ui(t, http.MethodGet, "/v1/credential-requests/"+recordID, nil)
	if status != http.StatusNotFound {
		t.Fatalf("GET /v1/credential-requests/{record} = %d %s, want 404: the route is gone", status, body)
	}
}

// TestRecordCancelledWithNoEventLeavesThePendingList pins GET /v1/pending and the record the
// approval page prints against the record of a request cancelled with no terminal event on the
// record, which an enrollment that ended before the broker wrote that event left behind: the list
// leaves it out and the record says cancelled, at the time its request was, while a pending
// request's record and a pending machine login are both still listed and a denied machine login
// is not.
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

// TestCancelRequestThenCancelAgainIsTerminal covers POST /v1/requests/{id}/cancel's happy path and
// its own terminal guard.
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

// TestRevokeGrantBySession covers session-authenticated POST /v1/grants/{id}/revoke — a session
// ending its own grant, distinct from the UI's human revoke-by-approver route.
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

// TestRenewAndReadSelf covers the two remaining session routes: renewing the caller's own lease
// and reading its own enrollment plus live grants.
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
	// Judged by the clock that decides whether a lease is live, which is the database's own
	// now() and never this process's.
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

// TestPathValidation pins that a record id must be a lowercase-hex sha256 hash (never a UUID) and
// a grant id must be a UUID, each refused before any store read.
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

// TestEachPersonsMachineLoginSpendsTheirOwnBucket pins the per-login bucket's key space: a
// person's device login spends that person's bucket, even one whose login_hint is a word or a
// service's name, and a service's device-code login is refused 400 before it spends any bucket.
// With one login per bucket, each person's first login is accepted and only a second login naming
// the same person is refused.
func TestEachPersonsMachineLoginSpendsTheirOwnBucket(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, func(d *api.Deps) {
		d.LauncherLimits = &api.LauncherLimits{
			PerAddress: ratelimit.Limit{Every: time.Hour, Burst: 100},
			PerLogin:   ratelimit.Limit{Every: time.Hour, Burst: 1},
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

// TestAPersonsMachineLoginNamingNoOneIsRefused pins that a person's machine login must name the
// person who decides it: one with no login_hint, or one naming the sentinel, is refused 400
// invalid_request REQUEST_INVALID before any record opens.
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
