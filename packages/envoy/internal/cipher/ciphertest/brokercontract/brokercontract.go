// Package brokercontract assembles the real broker, on a test database of its own, for the tests of
// a product that calls it (Dispatch's contract tests) and for those of the broker's own judge. A
// product reaches the broker through its URL and plain values, never through its store or services.
package brokercontract

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/judge"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauth"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// Config names the people and accounts a broker serves. Approver owns DEEL_API_KEY (human tier)
// and AUTO_TOKEN (agent tier); SHARED_KEY is shared, human tier.
type Config struct {
	Approver        string
	DispatchAccount string
	DaemonAccount   string
	TokenAudience   string
	Lease           time.Duration
	DispatchSignIn  bool
}

type Broker struct {
	URL           string
	DispatchToken string
	IssuerURL     string

	cfg       Config
	store     *store.Store
	issuer    *oidctest.Issuer
	issuerKey *oidctest.Key
	requests  *requests.Machine
	logins    *machine.Service
	clock     *clocktest.Fake
}

const requestPendingTTL = 12 * time.Hour

var (
	issuerKeyOnce   sync.Once
	sharedIssuerKey *oidctest.Key
)

// issuerKey is one key for every broker of the test binary: generating one costs more than a
// contract test's own work.
func issuerKey(t *testing.T) *oidctest.Key {
	t.Helper()
	issuerKeyOnce.Do(func() { sharedIssuerKey = oidctest.NewKey(t, "signing-key") })
	if sharedIssuerKey == nil {
		t.Fatalf("the brokers' shared issuer signing key: its generation failed in an earlier test")
	}
	return sharedIssuerKey
}

func New(t *testing.T, cfg Config) *Broker {
	t.Helper()
	brokerStore := storetest.Open(t)
	var now time.Time
	if err := brokerStore.Pool.QueryRow(context.Background(), `select now()`).Scan(&now); err != nil {
		t.Fatalf("read the broker database's now(): %v", err)
	}
	stamps := clocktest.New(now.Truncate(time.Second).Add(-time.Second))

	local := memory.New(
		policytest.Secret("DEEL_API_KEY", cfg.Approver, policy.TierHuman, "deel-v1"),
		policytest.Secret("AUTO_TOKEN", cfg.Approver, policy.TierAgent, "auto-v1"),
		policytest.Secret("SHARED_KEY", policy.OwnerShared, policy.TierHuman, "shared-v1"),
	)
	cur := policytest.Bound(t, policytest.Loader(local), brokerStore, stamps)

	brokerMux := http.NewServeMux()
	brokerServer := httptest.NewServer(brokerMux)
	testcleanup.Add(t, brokerServer.Close)

	issuer := oidctest.New(t)
	key := issuerKey(t)
	issuer.Publish(key)
	subjects := ciphertest.Identities(t)
	enr, err := enroll.New(&enroll.Service{
		Store: brokerStore, Lease: cfg.Lease, Skew: time.Minute, Pod: ciphertest.ClusterPods(t, issuer.URL(), cfg.TokenAudience),
		Issuers:       []oidc.NamedIssuer{{URL: issuer.URL()}},
		ServiceLogins: map[string]enroll.ServiceLogin{cfg.DaemonAccount: {Service: "legion-daemon"}},
		Subjects:      subjects, Policy: subjects.Policy(),
	}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(brokerStore, brokerServer.URL, time.Minute)
	reqMachine := &requests.Machine{
		Store: brokerStore, Policy: cur, Secrets: local,
		PendingTTL: requestPendingTTL,
		Audience:   brokerServer.URL, Skew: time.Minute, Replay: enr.Replay, Clock: stamps,
		Subjects: enr.Subjects, Issuers: enr.Issuers,
	}
	reqMachine.Chain = requests.NewChainVerifier(brokerStore, brokerServer.URL, time.Minute, reqMachine.Policy)
	provider := ciphertest.NewOAuthProvider(t, brokerStore, issuer)
	if cfg.DispatchSignIn {
		oauthStore := oauthstore.New(brokerStore.Pool)
		if _, err := oauthStore.Secret(t.Context()); err != nil {
			t.Fatal(err)
		}
		provider, err = oauth.New(oauth.Config{
			DeviceLifetime: ciphertest.DeviceLifetime, AccessLifetime: 15 * time.Minute,
			RefreshLifetime: 7 * 24 * time.Hour, VerificationURL: ciphertest.MachineLoginURL,
			ProofSkew: time.Minute, DispatchSignIn: true,
		}, oauthStore)
		if err != nil {
			t.Fatal(err)
		}
	}
	mach, err := machine.New(machine.Service{
		Store: brokerStore, Enroll: enr, Policy: cur,
		Audience: brokerServer.URL, Skew: time.Minute, PendingTTL: cfg.Lease, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay, Clock: stamps,
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}
	dispatchClaims := issuer.Claims(cfg.DispatchAccount, cfg.TokenAudience)
	dispatchClaims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	dispatchToken := issuer.Mint(t, key, dispatchClaims)
	api.Register(brokerMux, api.Deps{
		PublicURL:   brokerServer.URL,
		APIAccounts: map[identity.Account]api.Account{ciphertest.ClusterAccount(t, cfg.DispatchAccount): ciphertest.Caller(t, "dispatch")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), cfg.TokenAudience),
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: cur, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, key), brokerServer.URL, brokerStore, reqMachine),
		Clock:    clocktest.TimeoutsAtGiveUp(t, clock.Real()),
	})
	return &Broker{
		URL: brokerServer.URL, DispatchToken: dispatchToken, IssuerURL: issuer.URL(),
		cfg: cfg, store: brokerStore, issuer: issuer, issuerKey: key,
		requests: reqMachine, logins: mach, clock: stamps,
	}
}

func (b *Broker) Now() time.Time { return b.clock.Now() }

// EndService ends the pod of the uid pod, or the tokens of the Google account where pod is empty, as the
// operator does.
func (b *Broker) EndService(t *testing.T, pod, account string) {
	t.Helper()
	end := serviceends.End{Kind: serviceends.KindPod, Record: pod, Reason: "a test ends it", By: "operator@example.com"}
	if pod == "" {
		end.Kind, end.Record = serviceends.KindAccount, account
	}
	if _, err := serviceends.StoreEnd(context.Background(), b.store.Pool, end); err != nil {
		t.Fatal(err)
	}
}

func (b *Broker) RequestPendingTTL() time.Duration { return b.requests.PendingTTL }

func (b *Broker) MachineLoginPendingTTL() time.Duration { return b.logins.PendingTTL }

// NewSessionEnrollment writes a session enrollment of operator under a launcher credential of its
// own, live past the run, and gives its id and its key.
func (b *Broker) NewSessionEnrollment(t *testing.T, operator string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key, thumbprint := newKey(t)
	credentialID := uuid.New()
	if _, err := b.store.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'test-host',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, thumbprint); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	enrollmentID := uuid.NewString()
	if _, err := b.store.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + make_interval(secs => $6))`, enrollmentID, "session-"+t.Name(), operator, thumbprint, credentialID, b.cfg.Lease.Seconds()); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return enrollmentID, key
}

// NewPodEnrollment writes a pod's enrollment holding claim, under a launcher credential with no
// operator, each live for an hour, and gives its id and its key.
func (b *Broker) NewPodEnrollment(t *testing.T, claim string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	ctx := t.Context()
	key, thumbprint := newKey(t)
	enrollment, credential := uuid.NewString(), uuid.NewString()
	if _, err := b.store.Pool.Exec(ctx, `insert into launcher_credentials
		(id, host, key_thumbprint, public_jwk, expires_at) values ($1, 'test-host', $2, '{}', now() + interval '1 hour')`,
		credential, thumbprint); err != nil {
		t.Fatal(err)
	}
	if _, err := b.store.Pool.Exec(ctx, `insert into enrollments
		(id, kind, runtime_id, claim, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1, 'pod', 'test-pod', $2, $3, $4, now() + interval '1 hour')`, enrollment, claim, thumbprint, credential); err != nil {
		t.Fatal(err)
	}
	return enrollment, key
}

func newKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key, err := proof.NewKey()
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	return key, thumbprint
}

func (b *Broker) Approve(t *testing.T, login, recordID string) {
	t.Helper()
	ciphertest.Decide(t, b.URL, b.issuer, login, recordID, true)
}

// ApproveRefused approves recordID on the broker's own page as login, and requires the page to
// refuse it with code.
func (b *Broker) ApproveRefused(t *testing.T, login, recordID, code string) {
	t.Helper()
	ciphertest.DecideRefused(t, b.URL, b.issuer, login, recordID, true, code)
}

func (b *Broker) DecisionEvents(t *testing.T, recordID string) int {
	t.Helper()
	var n int
	if err := b.store.Pool.QueryRow(context.Background(),
		`select count(*) from credential_request_events where record_id=$1 and event in ('approved', 'denied')`, recordID).Scan(&n); err != nil {
		t.Fatalf("count %s's decisions: %v", recordID, err)
	}
	return n
}

func (b *Broker) ApprovedBy(recordID string) (string, error) {
	var login string
	err := b.store.Pool.QueryRow(context.Background(),
		`select login from credential_request_events where record_id=$1 and event='approved'`, recordID).Scan(&login)
	return login, err
}

func (b *Broker) ExpiredEvents(recordID string) (int, error) {
	var n int
	err := b.store.Pool.QueryRow(context.Background(),
		`select count(*) from credential_request_events where record_id=$1 and event='expired'`, recordID).Scan(&n)
	return n, err
}

// Overdue moves the pending request requestID an hour past its deadline, with no sweep run, and
// gives the deadline it now holds. The broker writes one deadline to a request and to its record, and
// reads either, so both move. A record refuses every update, so its trigger is off for this one.
func (b *Broker) Overdue(t *testing.T, requestID string) time.Time {
	t.Helper()
	ctx := t.Context()
	tx, err := b.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `alter table credential_requests disable trigger credential_requests_no_update`); err != nil {
		t.Fatalf("let the record of request %s change: %v", requestID, err)
	}
	var deadline time.Time
	if err := tx.QueryRow(ctx, `with late as (
			update requests set pending_expires_at = now() - interval '1 hour' where id = $1 returning record_id, pending_expires_at)
		update credential_requests set expires_at = late.pending_expires_at from late where id = late.record_id returning expires_at`,
		requestID).Scan(&deadline); err != nil {
		t.Fatalf("move request %s past its deadline: %v", requestID, err)
	}
	if _, err := tx.Exec(ctx, `alter table credential_requests enable trigger credential_requests_no_update`); err != nil {
		t.Fatalf("hold the records again: %v", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return deadline
}

func (b *Broker) ExpirePendingRequests(ctx context.Context, now time.Time) (int, error) {
	return b.requests.ExpirePending(ctx, now)
}

func (b *Broker) ExpirePendingMachineLogins(ctx context.Context, now time.Time) error {
	return b.logins.ExpirePending(ctx, now)
}

// ExpiredMachineLogin writes a machine login of host for the configured approver, holding code,
// whose deadline passed an hour before the broker's clock, and gives its record and deadline.
func (b *Broker) ExpiredMachineLogin(t *testing.T, host, code string) (string, time.Time) {
	t.Helper()
	key, _ := newKey(t)
	compact, err := record.Sign(key, b.URL,
		[]record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", b.cfg.Approver, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	body := record.Body{
		Request:         compact,
		Approver:        b.cfg.Approver,
		Enrollment:      record.Enrollment{Kind: "-", RuntimeID: "-"},
		LifetimeSeconds: new(3600),
		RulesVersion:    "rules-v1",
		ExpiresAt:       b.clock.Now().Add(-time.Hour).UTC().Truncate(time.Second),
		Code:            code,
	}
	if _, err := b.store.Pool.Exec(context.Background(), `insert into credential_requests (id, body, kind, approver, code, expires_at)
		values ($1,$2,'launcher_credential',$3,$4,$5)`, body.ID(), body.Canonical(), body.Approver, body.Code, body.ExpiresAt); err != nil {
		t.Fatalf("insert the expired machine login for %s: %v", host, err)
	}
	return body.ID(), body.ExpiresAt
}

// OpenBoxApprove records person's flagged sign-in from a box under machineAccount, as the broker
// does, and gives the approve request it opens (its record and its code) and the box's key.
func (b *Broker) OpenBoxApprove(t *testing.T, person, machineAccount string) (recordID, code, thumbprint string) {
	t.Helper()
	_, thumbprint = newKey(t)
	tx, err := b.store.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	state, err := store.RecordPersonSignIn(t.Context(), tx, store.SignInTrade{
		Person: person, Thumbprint: thumbprint, MachineAccount: machineAccount,
		Account:    store.IssuerSubject{Issuer: b.issuer.URL(), Subject: "box-owner"},
		AskApprove: true, NewCode: oauth.NewUserCode,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if state.Request == nil || state.Request.Code == "" || state.Approve {
		t.Fatalf("recording a new flagged sign-in gave %+v, want a pending approve request", state)
	}
	return state.Request.ID, state.Request.Code, thumbprint
}

// StoredApprove reads whether the broker holds person's sign-in from the box of thumbprint as
// approving.
func (b *Broker) StoredApprove(ctx context.Context, person, thumbprint string) (bool, error) {
	var approve bool
	err := b.store.Pool.QueryRow(ctx, `select approve from person_signins where person=$1 and thumbprint=$2`,
		person, thumbprint).Scan(&approve)
	return approve, err
}

// MintAccountToken mints the identity token of a cluster ServiceAccount, for the broker's
// audience, live for an hour.
func (b *Broker) MintAccountToken(t *testing.T, account string) string {
	t.Helper()
	claims := b.issuer.Claims(account, b.cfg.TokenAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(time.Hour).Unix()
	return b.issuer.Mint(t, b.issuerKey, claims)
}

// ReadAssigneesFrom has the broker read an issue's assignee through dispatch, and gives what the
// broker logs from then on.
func (b *Broker) ReadAssigneesFrom(dispatch *judge.Dispatch) func() string {
	log := &logtest.Buffer{}
	b.requests.Assignees = dispatch
	b.requests.Log = slog.New(slog.NewTextHandler(log, nil))
	return log.String
}

// ReadProjectsFrom has the broker read whether a project is private from Dispatch at baseURL, with
// account's token.
func (b *Broker) ReadProjectsFrom(baseURL string, account ciphertoken.Account) {
	b.requests.Projects = projectaccess.New(baseURL, account, nil)
}

type JudgeRun struct {
	Dispatch     judge.Dispatch
	ModelURL     string
	EnrollmentID string
	Secret       string
	Approver     string
}

type JudgeRead struct {
	Path   string
	Status int
}

// JudgeRunner runs the broker's judge on one pending request of Secret, which the judge keys,
// against this broker's requests and the model at ModelURL. Handoffs carries each row the judge
// hands to the broker, and Reads each read it makes of Dispatch.
type JudgeRunner struct {
	Handoffs <-chan map[string]any
	Reads    <-chan JudgeRead

	runner  *judge.Runner
	pending requests.PendingRequest
}

func (b *Broker) NewJudgeRunner(t *testing.T, run JudgeRun) *JudgeRunner {
	t.Helper()
	current := policytest.Current(t, memory.New(policytest.Judged(
		policytest.Secret(run.Secret, policy.OwnerShared, policy.TierHuman, "fixture-value"), 900, "Read the cited decision.")))
	handoffs := make(chan map[string]any, 1)
	probe := handoffProbe{Machine: b.requests, set: current.Get(), handoffs: handoffs}
	read := run.Dispatch
	client := *read.HTTP
	reads := make(chan JudgeRead, 8)
	client.Transport = readProbe{RoundTripper: client.Transport, reads: reads}
	read.HTTP = &client
	runner := judge.New(t.Context(), judge.Options{
		Policy: current, Dispatch: read, Requests: probe,
		Model: judge.Model{ID: "test-model", Endpoint: agentloop.Endpoint{
			Kind: agentloop.OpenAIChat, BaseURL: run.ModelURL,
			Token: func(context.Context) (string, error) { return "fixture-model-token", nil },
		}},
	})
	return &JudgeRunner{
		Handoffs: handoffs, Reads: reads, runner: runner,
		pending: requests.PendingRequest{RecordID: "fixture-request", EnrollmentID: run.EnrollmentID,
			Secrets: []string{run.Secret}, Decided: []string{run.Secret}, LifetimeSeconds: new(600), Approver: run.Approver},
	}
}

func (r *JudgeRunner) Consider(reason string) {
	pending := r.pending
	pending.Reason = reason
	r.runner.Consider(pending)
}

type readProbe struct {
	http.RoundTripper
	reads chan JudgeRead
}

func (p readProbe) RoundTrip(r *http.Request) (*http.Response, error) {
	response, err := p.RoundTripper.RoundTrip(r)
	read := JudgeRead{Path: r.URL.Path}
	if response != nil {
		read.Status = response.StatusCode
	}
	p.reads <- read
	return response, err
}

type handoffProbe struct {
	*requests.Machine
	set      *policy.Set
	handoffs chan map[string]any
}

func (p handoffProbe) JudgeRequestState(context.Context, string) (string, error) {
	return "pending", nil
}

func (p handoffProbe) RecordScope(context.Context, string) (*policy.Set, string, error) {
	return p.set, "fixture-scope", nil
}

func (p handoffProbe) LogJudged(_ context.Context, _, _ string, row map[string]any) (requests.JudgedLog, error) {
	p.handoffs <- row
	return requests.JudgedLog{Write: requests.JudgedWritten}, nil
}

type ExchangeRead struct {
	Account, Service, Session string
}

// ExchangeConfig names the issuer whose ServiceAccount tokens the broker trades, the audience they
// carry, the accounts it lets read, and the account each introspection answers for.
type ExchangeConfig struct {
	IssuerURL    string
	Audience     string
	Reads        []ExchangeRead
	IntrospectAs string
}

// NewExchangeBroker serves the broker's token exchange and introspection on a test database of its
// own, and gives its URL.
func NewExchangeBroker(t *testing.T, cfg ExchangeConfig) string {
	t.Helper()
	issuers := []oidc.NamedIssuer{{URL: cfg.IssuerURL}}
	reads := make([]kubernetes.ReadEntry, len(cfg.Reads))
	for i, read := range cfg.Reads {
		reads[i] = kubernetes.ReadEntry{Account: read.Account, Service: read.Service, Session: read.Session}
	}
	pods, err := kubernetes.New(kubernetes.Config{
		Issuers: issuers, ExchangeIssuers: issuers, ExchangeAudience: cfg.Audience, Reads: reads,
	})
	if err != nil {
		t.Fatal(err)
	}
	registry, err := identity.NewRegistry([]identity.Provider{pods}, nil)
	if err != nil {
		t.Fatal(err)
	}
	tokens := oauthstore.New(storetest.Open(t).Pool)
	if _, err := tokens.Secret(t.Context()); err != nil {
		t.Fatal(err)
	}
	provider, err := oauth.New(oauth.Config{
		DeviceLifetime: time.Minute, RefreshLifetime: time.Hour, AccessLifetime: time.Minute, ProofSkew: time.Minute,
		Exchange: oauth.ExchangeConfig{Registry: registry},
	}, tokens)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		provider.Token(w, r, oauth.TokenHooks{})
	})
	mux.HandleFunc("POST "+ciphertoken.IntrospectPath, func(w http.ResponseWriter, r *http.Request) {
		answer, err := provider.IntrospectAs(r.Context(), r.FormValue("token"), identity.Account{Kind: kubernetes.Kind, Address: cfg.IntrospectAs})
		if err != nil {
			http.Error(w, "introspection failed", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	})
	server := httptest.NewServer(mux)
	testcleanup.Add(t, server.Close)
	return server.URL
}
