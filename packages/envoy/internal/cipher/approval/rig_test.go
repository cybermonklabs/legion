package approval_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/answer"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/approval"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/hold"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/projectaccess"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

// clientID is the broker's own client at the test's provider, and domain the Workspace domain
// a person must belong to (BROKER_SIGNIN_DOMAIN).
const (
	// clientID is the broker's own client at the test's provider, and domain the Workspace domain
	// a person must belong to (BROKER_SIGNIN_DOMAIN).
	clientID = ciphertest.SignInClientID
	domain   = ciphertest.SignInDomain
	// ada owns every secret but the shared one, so she approves their requests.
	ada = "ada@example.com"
	// ben operates the machine every secret request comes from.
	ben = "ben@example.com"
	// carol is another person of the domain, who may decide only a shared secret's request.
	carol = "carol@example.com"
	// dispatchAccount and dispatchAudience are the listed caller of the account routes, which a
	// test uses only to approve a person's machine login, as Dispatch's server relays one.
	dispatchAccount  = "system:serviceaccount:example-ns:example-dispatch"
	dispatchAudience = "agent-secrets"
)

// rig is a live broker on a TLS test server, so the page's Secure cookies travel as they do in a
// browser, with every route of the real route table, its approval page signing people in at an
// oidctest provider with code flow, on a real Postgres schema of its own.
type rig struct {
	url     string
	srv     *httptest.Server
	st      *store.Store
	issuer  *oidctest.Issuer
	machine *requests.Machine
	sweeper *requests.Sweeper
	// page is the approval page the broker's routes serve, for a test that hands one of its
	// methods a session read at a moment of the test's choosing.
	page *approval.Page
	// enrollments is the broker's enrollment service, for a test that revokes a replaced account
	// (RevokePersonSubject) at a moment of the test's choosing, beside a decision of the page's.
	enrollments *enroll.Service
	// accountToken is dispatchAccount's projected token, for the machine-login approval and the
	// subject revoke, the two routes of Dispatch's a test calls.
	accountToken string
}

// rigSetup is what a test changes of the broker newRig wires: secrets served beside the four
// every rig serves, the client of Dispatch's project access the request machine and the
// enrollment ask (nil for none, as on a broker with no BROKER_PROJECT_ACCESS_URL), a profiles
// file ("" for none), whose kinds the request machine reads from the live policy as cmd/cipherd's
// does (requests.Machine.AirlockRules), the group reader every decision site asks (nil for none),
// and the hold gate (withHold). A rig holding a client serves a secret tagged with a project, as
// cmd/cipherd's does (Loader.ProjectChecks).
type rigSetup struct {
	secrets  []memory.Secret
	projects projectaccess.Access
	profiles string
	groups   record.Directory
	// hold builds, on the rig's own store, the hold gate the broker's approval page and its routes
	// ask; nil is a broker with no gate, which holds nobody.
	hold func(*store.Store) *hold.Gate
	// pageClock is the approval page's clock (approval.Config.Clock): what its sign-in spaces its
	// failed discovery reads on, and what it bounds its member-kind read of Dispatch on
	// (projectaccess.RelayedReadBound); nil is the wall clock.
	pageClock clock.Clock
}

// withPageClock gives the approval page c as its clock: its sign-in spaces its failed discovery
// reads on c, and it bounds its member-kind read of Dispatch on c.
func withPageClock(c clock.Clock) func(*rigSetup) {
	return func(s *rigSetup) { s.pageClock = c }
}

// withHold gives the broker the hold gate build makes on the rig's store, as cmd/cipherd gives one
// where BROKER_PROJECT_ACCESS_URL is set: to the approval page and to the API's routes.
func withHold(build func(*store.Store) *hold.Gate) func(*rigSetup) {
	return func(s *rigSetup) { s.hold = build }
}

// newRig wires the broker as cmd/cipherd does, its approval page signed in at a provider of the
// test's own, changed by each of setups.
func newRig(t *testing.T, setups ...func(*rigSetup)) *rig {
	t.Helper()
	var setup rigSetup
	for _, change := range setups {
		change(&setup)
	}
	st := storetest.Open(t)
	var gate *hold.Gate
	if setup.hold != nil {
		gate = setup.hold(st)
	}
	local := memory.New(append([]memory.Secret{
		policytest.Secret("TEST_SECRET", ada, policy.TierHuman, "test-v1"),
		policytest.Secret("SECOND_SECRET", ada, policy.TierHuman, "second-v1"),
		policytest.Secret("THIRD_SECRET", ada, policy.TierHuman, "third-v1"),
		policytest.Secret("SHARED_SECRET", policy.OwnerShared, policy.TierHuman, "shared-v1"),
	}, setup.secrets...)...)
	loader := policytest.Loader(local)
	loader.ProjectChecks = setup.projects != nil
	if setup.profiles != "" {
		loader.Profiles = policytest.Profiles(t, setup.profiles)
	}
	loader.Groups = setup.groups
	current, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatalf("policy.NewCurrent: %v", err)
	}

	mux := http.NewServeMux()
	// Behind the answer recorder (answer.Middleware), which cmd/cipherd wraps the mux in, inside
	// withRequestDeadline, so every answer of the page a test reads is the one a deployment sends,
	// its answer id included.
	srv := httptest.NewTLSServer(answer.Middleware(mux, nil))
	t.Cleanup(srv.Close)

	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "signing-key")
	signInConfig := ciphertest.SignIn(issuer, key)

	enr := &enroll.Service{Store: st, Lease: time.Hour, Projects: setup.projects}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)
	reqMachine := &requests.Machine{
		Store: st, Policy: current, Secrets: local, PendingTTL: 12 * time.Hour,
		Audience: srv.URL, Skew: time.Minute, Replay: enr.Replay, Projects: setup.projects,
		Groups: setup.groups,
	}
	// As cmd/cipherd builds it: the verifier holds a judge's approvals to the judge tags of the
	// live policy the machine holds (requests.NewChainVerifier).
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	reqMachine.Chain.Groups = setup.groups
	provider := ciphertest.NewOAuthProvider(t, st, issuer)
	mach := &machine.Service{
		Store: st, Enroll: enr, Policy: current,
		Audience: srv.URL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
	}
	page := ciphertest.NewApprovalPage(t, signInConfig, srv.URL, st, reqMachine, ciphertest.WithApprovalHold(gate), ciphertest.WithApprovalClock(setup.pageClock))
	api.Register(mux, api.Deps{
		PublicURL:   srv.URL,
		APIAccounts: map[identity.Account]api.Account{ciphertest.ClusterAccount(t, dispatchAccount): ciphertest.Caller(t, "dispatch")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), dispatchAudience),
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: current, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		Approval: page,
		Hold:     gate,
	})

	claims := issuer.Claims(dispatchAccount, dispatchAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return &rig{
		url: srv.URL, srv: srv, st: st, issuer: issuer, machine: reqMachine, page: page, enrollments: enr,
		sweeper:      &requests.Sweeper{Enrollments: enr, Machine: reqMachine, MachineLogins: mach, OAuth: oauthstore.New(st.Pool)},
		accountToken: issuer.Mint(t, key, claims),
	}
}

// --- the broker's machine and session side, which makes the records a person decides ---

// retag puts changed into the rig's secret store, replacing each secret of the same name, and
// reloads the policy, as the broker's next refresh does after someone edits a secret in Secrets
// Manager. It is how a test moves the policy under a request that is already pending.
func (r *rig) retag(t *testing.T, changed ...memory.Secret) {
	t.Helper()
	local := r.machine.Secrets.(*memory.Store)
	for _, s := range changed {
		local.Put(s)
	}
	if err := r.machine.Policy.Refresh(t.Context()); err != nil {
		t.Fatalf("policy refresh: %v", err)
	}
}

// call sends a JSON request to the broker with headers and answers its status and body.
func (r *rig) call(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal: %v", err)
		}
		reader = strings.NewReader(string(b))
	}
	req, err := http.NewRequest(method, r.url+path, reader)
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := r.srv.Client().Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	out, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatalf("read %s %s: %v", method, path, err)
	}
	return res.StatusCode, out
}

func (r *rig) session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, r.url+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return r.call(t, method, path, map[string]string{"Proof": p}, body)
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	return v
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

// machineLogin asks for a device login of person's machine on host and answers the record it
// opened and its code: a launcher_credential record, decided on Dispatch's machine-login page.
func (r *rig) machineLogin(t *testing.T, key *ecdsa.PrivateKey, person, host string) (recordID, code string) {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	request, err := record.Sign(key, r.url, []record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", person, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	cfg := &oauth2.Config{
		ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.Scope},
		Endpoint: oauth2.Endpoint{DeviceAuthURL: r.url + "/v1/oauth/device_authorization", TokenURL: r.url + "/v1/oauth/token", AuthStyle: oauth2.AuthStyleInParams},
	}
	ctx := context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: cipherclient.NewDPoPTransport(key, r.srv.Client().Transport)})
	da, err := cfg.DeviceAuth(ctx, oauth2.SetAuthURLParam("request", request), oauth2.SetAuthURLParam("dpop_jkt", jkt))
	if err != nil {
		t.Fatalf("device authorization for %s: %v", person, err)
	}
	status, body := r.call(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]string{"Authorization": "Bearer " + r.accountToken}, map[string]any{"code": da.UserCode})
	if status != http.StatusOK {
		t.Fatalf("lookup = %d: %s", status, body)
	}
	return decode[struct {
		RecordID string `json:"record_id"`
	}](t, body).RecordID, da.UserCode
}

// revokeSubject posts POST /v1/person-subjects/revoke as Dispatch's server does when another
// Google account takes person's address: subject is the `sub` of the account it replaced and
// holder that of the one that holds it now, both of the rig's provider, at session generation 1.
// It fails t unless the broker answered 200 revoked, and answers how many approval-page sessions
// the revoke ended.
func (r *rig) revokeSubject(t *testing.T, person, subject, holder string) int {
	t.Helper()
	status, body := r.call(t, http.MethodPost, "/v1/person-subjects/revoke", map[string]string{"Authorization": "Bearer " + r.accountToken},
		map[string]any{"person": person, "issuer": r.issuer.URL(), "subject": subject, "holder_subject": holder, "session_generation": 1})
	revoked := decode[struct {
		State            string `json:"state"`
		ApprovalSessions int    `json:"approval_sessions"`
	}](t, body)
	if status != http.StatusOK || revoked.State != "revoked" {
		t.Fatalf("POST /v1/person-subjects/revoke (%s replaced by %s) = %d %s, want 200 revoked", subject, holder, status, body)
	}
	return revoked.ApprovalSessions
}

// enroll logs a machine of ben's on host in, approved by ben as Dispatch relays a machine login,
// and enrolls a session under it stating sessionID (none when empty) with runtimeID.
func (r *rig) enroll(t *testing.T, host, runtimeID, sessionID string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	machineKey := newKey(t)
	recordID, code := r.machineLogin(t, machineKey, ben, host)
	status, body := r.call(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve",
		map[string]string{"Authorization": "Bearer " + r.accountToken}, map[string]any{"approver": ben, "code": code})
	if status != http.StatusOK {
		t.Fatalf("approve ben's machine login = %d: %s", status, body)
	}
	credentialID := *decode[struct {
		CredentialID *string `json:"credential_id"`
	}](t, body).CredentialID
	sessionKey := newKey(t)
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	enrollment := map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint}
	if sessionID != "" {
		enrollment["session_id"] = sessionID
	}
	p, err := proof.SignLauncher(machineKey, credentialID, http.MethodPost, r.url+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	status, body = r.call(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p}, enrollment)
	if status != http.StatusCreated {
		t.Fatalf("enroll ben's session = %d: %s", status, body)
	}
	return decode[struct {
		EnrollmentID string `json:"enrollment_id"`
	}](t, body).EnrollmentID, sessionKey
}

// pending is one pending agent_secret request and its record.
type pending struct{ requestID, recordID string }

// ask has the session POST a signed agent_secret request for names with reason, lifetime (nil
// until the session ends) and the request's own session claim (none when empty), and answers the
// broker's response body.
func (r *rig) ask(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, reason string, lifetime *int, sessionClaim string, names ...string) []byte {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, n := range names {
		details[i] = record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: n, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(key, r.url, details, reason, "", lifetime, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	body := map[string]any{"request": compact, "session_id": nil}
	if sessionClaim != "" {
		body["session_id"] = sessionClaim
	}
	status, out := r.session(t, key, enrollmentID, http.MethodPost, "/v1/requests", body)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests %v = %d: %s", names, status, out)
	}
	return out
}

// request has the session ask for names with reason, lifetime (nil until the session ends) and
// the request's own session claim (none when empty), and answers the pending request it opened.
func (r *rig) request(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, reason string, lifetime *int, sessionClaim string, names ...string) pending {
	t.Helper()
	out := r.ask(t, enrollmentID, key, reason, lifetime, sessionClaim, names...)
	created := decode[struct {
		RequestID string  `json:"request_id"`
		State     string  `json:"state"`
		RecordID  *string `json:"record_id"`
	}](t, out)
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("POST /v1/requests %v = %s, want a pending request with a record", names, out)
	}
	return pending{requestID: created.RequestID, recordID: *created.RecordID}
}

// requestDenied has the session ask for names with reason, which the request machine is expected
// to deny outright, and answers the broker's own one sentence about why. It fails when the
// broker let the request through, since a denial that opened a record would still have a page.
func (r *rig) requestDenied(t *testing.T, enrollmentID string, key *ecdsa.PrivateKey, reason string, names ...string) string {
	t.Helper()
	out := r.ask(t, enrollmentID, key, reason, nil, "", names...)
	created := decode[struct {
		State    string  `json:"state"`
		RecordID *string `json:"record_id"`
		Detail   *string `json:"detail"`
	}](t, out)
	if created.State != "denied" || created.RecordID != nil || created.Detail == nil {
		t.Fatalf("POST /v1/requests %v = %s, want it denied with no record and a detail", names, out)
	}
	return *created.Detail
}

// benSession is a session of ben's machine on host, stating no session id.
func (r *rig) benSession(t *testing.T, host string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	return r.enroll(t, host, host+"-session", "")
}

// --- reading the broker's own state ---

// state is the record's state as the broker reads it.
func (r *rig) state(t *testing.T, recordID string) string {
	t.Helper()
	detail, err := r.machine.ReadRecord(context.Background(), recordID)
	if err != nil {
		t.Fatalf("ReadRecord(%s): %v", recordID, err)
	}
	return detail.State
}

// count answers a count(*) query.
func (r *rig) count(t *testing.T, query string, args ...any) int {
	t.Helper()
	var n int
	if err := r.st.Pool.QueryRow(context.Background(), query, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
	return n
}

func (r *rig) sessions(t *testing.T) int {
	t.Helper()
	return r.count(t, `select count(*) from browser_sessions`)
}

func (r *rig) grants(t *testing.T, recordID string) int {
	t.Helper()
	return r.count(t, `select count(*) from grants g join requests q on q.id = g.request_id where q.record_id = $1`, recordID)
}

func (r *rig) terminalEvents(t *testing.T, recordID string) int {
	t.Helper()
	return r.count(t, `select count(*) from credential_request_events where record_id = $1 and event in ('approved','denied','expired','cancelled')`, recordID)
}

// requirePending fails t unless the record is still pending with no grant.
func (r *rig) requirePending(t *testing.T, recordID string) {
	t.Helper()
	if state, grants := r.state(t, recordID), r.grants(t, recordID); state != "pending" || grants != 0 {
		t.Fatalf("record %s is %s with %d grants, want still pending with none", recordID, state, grants)
	}
}

// --- reading what the broker logged, through a logtest.Recorder the test made the default ---

// logFields is a logged record's attributes by key.
func logFields(line slog.Record) map[string]any {
	fields := map[string]any{}
	line.Attrs(func(a slog.Attr) bool { fields[a.Key] = a.Value.Any(); return true })
	return fields
}

// requireNoErrorLine fails t for each of lines, what what logged, that is an error line: an
// outcome the broker counts as ordinary, such as a refusal or a dependency that cannot answer,
// writes none, since a broker ERROR line reports a failure a person must read.
func requireNoErrorLine(t *testing.T, what string, lines []slog.Record) {
	t.Helper()
	for _, line := range lines {
		if line.Level >= slog.LevelError {
			t.Errorf("%s wrote an error line %q: %v", what, line.Message, logFields(line))
		}
	}
}

// --- the browser: ciphertest.Browser, every answer of the broker held to the page's headers ---

// browser is a person's browser on the rig's broker, trusting its TLS test server.
func (r *rig) browser(t *testing.T) *ciphertest.Browser {
	t.Helper()
	b := ciphertest.NewBrowser(t, r.url, r.srv.Client().Transport, r.issuer)
	b.Check = checkPageHeaders
	return b
}

// pageHeaders are the headers every answer of the approval page must carry.
var pageHeaders = map[string]string{
	"Content-Security-Policy": approval.ContentSecurityPolicy,
	"X-Frame-Options":         "DENY",
	"Referrer-Policy":         "same-origin",
	"Cache-Control":           "no-store",
	"X-Content-Type-Options":  "nosniff",
}

// checkPageHeaders checks an answer of the broker carries the page's headers and no CORS header.
func checkPageHeaders(t *testing.T, req *http.Request, res ciphertest.Response) {
	t.Helper()
	for name, want := range pageHeaders {
		if got := res.Header.Get(name); got != want {
			t.Errorf("%s %s answered %d with %s %q, want %q", req.Method, req.URL.Path, res.Status, name, got, want)
		}
	}
	for name := range res.Header {
		if strings.HasPrefix(name, "Access-Control-") {
			t.Errorf("%s %s answered the CORS header %s", req.Method, req.URL.Path, name)
		}
	}
}

// requireSignInLink fails t unless res is what a POST whose session has lapsed answers: 200
// saying nothing was decided, linking recordID's own page, where the person signs in again. It
// is a page rather than a redirect to the provider because the page's Content-Security-Policy
// has form-action 'self'.
func requireSignInLink(t *testing.T, res ciphertest.Response, recordID string) {
	t.Helper()
	if res.Status != http.StatusOK || !strings.Contains(ciphertest.PageText(t, res.Body), "nothing was decided") ||
		!strings.Contains(res.Body, `href="/approve/`+recordID+`"`) {
		t.Errorf("a POST with no live session = %d, want 200 saying nothing was decided and linking /approve/%s:\n%s",
			res.Status, recordID, res.Body)
	}
}

// --- reading the page ---

var (
	person       = ciphertest.Person
	pageText     = ciphertest.PageText
	decisionForm = ciphertest.DecisionForm
	decision     = ciphertest.Decision
	recordBlock  = ciphertest.RecordBlock
)

// approveAll is the page's "Approve all N shown" form and its button's label, nil when it offers
// none.
func approveAll(t *testing.T, body string) (url.Values, string) {
	t.Helper()
	for _, f := range ciphertest.Forms(t, body) {
		for _, b := range f.Buttons {
			if strings.HasPrefix(b.Text, "Approve all") {
				return f.Fields, b.Text
			}
		}
	}
	return nil, ""
}

// pendingCookie decodes a sign-in in progress from the browser's cookie, for a test that forges
// one of its fields.
func pendingCookie(t *testing.T, value string) map[string]string {
	t.Helper()
	raw, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		t.Fatalf("decode the sign-in cookie: %v", err)
	}
	var fields map[string]string
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode the sign-in cookie: %v", err)
	}
	return fields
}

func encodePending(t *testing.T, fields map[string]string) string {
	t.Helper()
	raw, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}

// getWith GETs target with exactly the cookies given, from a browser holding none.
func (r *rig) getWith(t *testing.T, target string, cookies ...*http.Cookie) ciphertest.Response {
	t.Helper()
	return r.browser(t).Get(t, target, cookies...)
}
