// e2e_test.go is the acceptance proof for the secrets broker: the whole credential-request story
// driven as real HTTP against the mux built by api.Register, on a real Postgres store and a fake
// Secrets Manager. Every step below drives HTTP; none calls a service method directly
// (Machine.ApplyPageDecision and friends are exercised only through the routes that wrap them). A
// machine login's decision is a UI-route call naming the approver's login with the login's code,
// the body Dispatch's server sends on the person's behalf; a secret request's decision is made on
// the broker's own approval page, by a browser signed in to the broker at the test's provider.
//
// Unlike internal/cipher/api/api_test.go's per-route unit coverage, this test's wiring mirrors
// cmd/cipherd/main.go exactly: policy.NewCurrent runs a real policy.Loader over the memory store
// and reloads it on a real ticker, so step 8 edits a secret's tags in that store and waits
// for the live ticker to pick the edit up rather than standing up a second policy.Current to fake
// "a reload happened".
//
// Step-to-subtest map:
//
//  1. machine login -> code -> lookup -> approve by the operator's login -> credential id;
//     enrollment routes accept lid proofs by the machine key            -> "1_..."
//  2. box enrollment, session request -> pending in GET /v1/pending     -> "2_..."
//  3. the approver's broker page -> approve -> grant -> values releases  -> "3_..."
//  4. deny path on a second request                                    -> "4_..."
//  5. revoke-by-approver kills the grant                                -> "5_..."
//  6. forged grant row releases nothing                                -> "6_..."
//  7. the account routes, another person's page, or no caller token
//     decide nothing                                                    -> "7_..."
//  8. a secret whose owner tag is edited to no person is refused by the
//     live reload, logged by name, and served again once fixed          -> "8_..."
//  9. anyone signed in approves a shared human-tier secret              -> "9_..."
//  10. another person's session asking for the operator's agent-tier
//     secret waits for the operator's approval                          -> "10_..."
//  11. a human-tier secret owned by one person who is neither the asking
//     session's operator nor "shared" is pending for that one owner
//     alone, and only their approval releases it                        -> "11_..."
package e2e

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/groups"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// dispatchAccount is the ServiceAccount this broker's BROKER_API_ACCOUNTS names as the caller
// "dispatch": the identity that reaches the routes Dispatch's server calls.
const (
	// dispatchAccount is the ServiceAccount this broker's BROKER_API_ACCOUNTS names as the caller
	// "dispatch": the identity that reaches the routes Dispatch's server calls.
	dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	// dispatchAudience is the audience its projected token carries, the one the broker's verifier
	// checks.
	dispatchAudience = "agent-secrets"
	// testApprover operates the box every request below comes from, and owns every secret but the
	// shared one and otherPerson's own, so is every approval's approver but those two's; and the
	// machine login's login_hint.
	testApprover = "sami@example.com"
	// otherPerson signs in to Dispatch too: they approve the shared secret, their own machine
	// asks for testApprover's agent-tier secret, and they alone own the human-tier secret of
	// step 11.
	otherPerson = "ben@example.com"

	// reloadInterval is the policy's reload period for this test, as a deployment's: its ticker
	// runs on the broker's reload clock, a fake that step 8 moves just past each next tick
	// (awaitStatus), so the real reload path runs at the moments the test chooses and no real
	// time passes for it.
	reloadInterval = 5 * time.Minute
)

// --- harness ---

// e2eServer is a live broker HTTP server (real handlers, real Postgres) wired exactly like
// cmd/cipherd/main.go: a real policy.Loader over Secrets, reloading on a real ticker. Log holds
// everything the broker logged.
type e2eServer struct {
	URL     string
	Store   *store.Store
	Secrets *memory.Store
	Log     fmt.Stringer
	// Groups is the broker's one group reader, which the policy, the request machine, its chain
	// check and the approval page all ask who is a member of a group.
	Groups *groups.Reader
	// uiToken is dispatchAccount's own projected token, the credential the routes Dispatch's
	// server calls take.
	uiToken string
	// issuer is the provider people sign in to the broker's approval page at.
	issuer *oidctest.Issuer
	// issuerKey is the key that issuer signs every caller's token with.
	issuerKey *oidctest.Key
	// reloads is the clock the policy's reload ticker and each reload's bound run on
	// (policy.NewCurrentOn), which only the test moves.
	reloads *clocktest.Fake
	// Enroll is the broker's enrollment service, which the entitlement view ends a leaver's
	// credentials through.
	Enroll *enroll.Service
}

// e2eOptions are what a test points the broker's upstreams at, each what main.go reads from a
// setting: the namespace's secrets; the profiles file (BROKER_PROFILES_FILE), "" for none; the
// Directory API (BROKER_DIRECTORY_URL) and the reader account (BROKER_DIRECTORY_ACCOUNT); IAM
// Service Account Credentials, Google's in production; Anthropic's token exchange; the bindings
// of BROKER_SERVICE_ACCOUNT_SECRETS; the clock the group reader dates its reads by, time.Now
// when nil; and the entitlement view (BROKER_ENTITLEMENT_GROUPS), built by entitlement from the
// broker's enrollment service and public URL and handed to the hold gate and the routes as
// cmd/cipherd's newEntitlement and newHoldGate hand it, nil for none, with its callers
// (BROKER_ENTITLEMENT_CALLERS).
type e2eOptions struct {
	secrets                                []memory.Secret
	profiles                               string
	directoryURL, directoryAccount, iamURL string
	anthropicURL                           string
	serviceAccounts                        map[string]string
	now                                    func() time.Time
	entitlement                            func(enr *enroll.Service, publicURL string) *entitlement.View
	entitlementCallers                     map[identity.Account]api.EntitlementCaller
}

// The airlock's proxy URL and certificate every e2e broker's releases carry
// (BROKER_AIRLOCK_PROXY_URL, BROKER_AIRLOCK_CA_CERT_FILE): strings the release hands over unread,
// since no e2e test dials the proxy. Only a name its profiles file puts behind a kind is
// released with them.
const (
	e2eProxyURL      = "http://127.0.0.1:13381"
	e2eCACertificate = "-----BEGIN CERTIFICATE-----\ne2e-airlock-ca\n-----END CERTIFICATE-----\n"
)

// newE2EServer is newE2EServerWith over e2eSecrets, with no group reader account, as a
// deployment that names none.
func newE2EServer(t *testing.T) *e2eServer {
	t.Helper()
	return newE2EServerWith(t, e2eOptions{secrets: e2eSecrets})
}

// newE2EServerWith holds o's secrets in the memory store and wires the full service graph —
// enroll.Service (+ ChainVerifier), the group reader, requests.Machine, machine.Service,
// policy.NewCurrent — the same way main.go does, minus the HTTP listener and signal handling
// (api.Register mounts on an httptest.Server instead of a real net/http.Server, as api_test.go's
// newTestServer does). The broker logs through slog's default handler, as main.go's does, here
// into Log.
func newE2EServerWith(t *testing.T, o e2eOptions) *e2eServer {
	t.Helper()
	st := storetest.Open(t)
	logged := policytest.CaptureLog(t)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	enr := &enroll.Service{Store: st, Lease: time.Hour}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)

	local := memory.New(o.secrets...)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	// The group reader as main.go's newGroupReader builds it, started on the serving context.
	// The pod's own credential is a fixed one, which only the IAM stand-in reads.
	reader := &groups.Reader{
		BaseURL: o.directoryURL, Now: o.now,
		Source: groups.NewTokenSource(groups.TokenOptions{
			Account: o.directoryAccount, IAMCredentialsURL: o.iamURL,
			Default: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: podOwnBearer}),
		}),
	}
	reader.Start(ctx)
	loader := policytest.Loader(local)
	loader.Groups = reader
	if o.profiles != "" {
		loader.Profiles = policytest.Profiles(t, o.profiles)
	}
	reloads := clocktest.New(time.Now())
	current, err := policy.NewCurrentOn(ctx, loader, reloadInterval, reloads)
	if err != nil {
		t.Fatalf("policy.NewCurrentOn: %v", err)
	}

	reqMachine := &requests.Machine{
		Store: st, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour,
		Audience:   srv.URL, Skew: time.Minute, Replay: enr.Replay,
		Groups:          reader,
		AirlockProxyURL: e2eProxyURL,
		ProxyRoots:      func() string { return e2eCACertificate },
		Minters: map[string]requests.Minter{
			policy.TypeAnthropicFederation: (&secrets.AnthropicFederation{
				Accounts:      o.serviceAccounts,
				IdentityToken: (&ciphertoken.GoogleAccounts{Audience: secrets.AnthropicAudience, IAMCredentialsURL: o.iamURL}).Read,
				TokenURL:      o.anthropicURL, Now: o.now,
			}).Mint,
		},
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	reqMachine.Chain.Groups = reader
	// The caller of the routes Dispatch's server calls presents its own projected ServiceAccount
	// token, verified against a local OIDC issuer standing in for the cluster's, as the broker
	// verifies one in production.
	issuer := oidctest.New(t)
	issuerKey := issuer.PublishKey(t, "signing-key")
	provider := ciphertest.NewOAuthProvider(t, st, issuer)
	mach := &machine.Service{
		Store: st, Enroll: enr, Policy: current,
		Audience: srv.URL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
	}

	deps := api.Deps{
		PublicURL:   srv.URL,
		APIAccounts: map[identity.Account]api.Account{ciphertest.ClusterAccount(t, dispatchAccount): ciphertest.Caller(t, "dispatch")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), dispatchAudience),
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: current, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		// People sign in to the page at the same local issuer, which stands in for every provider.
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, issuerKey), srv.URL, st, reqMachine),
	}
	if o.entitlement != nil {
		view := o.entitlement(enr, srv.URL)
		deps.Hold = hold.New(hold.Config{Entitlement: view})
		deps.Entitlement, deps.EntitlementCallers = view, o.entitlementCallers
	}
	api.Register(mux, deps)

	// The caller's token lives well inside the hour one may, as a projected token does.
	callerClaims := issuer.Claims(dispatchAccount, dispatchAudience)
	callerClaims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return &e2eServer{
		URL: srv.URL, Store: st, Secrets: local, Log: logged, Groups: reader,
		uiToken: issuer.Mint(t, issuerKey, callerClaims), issuer: issuer, issuerKey: issuerKey, reloads: reloads,
		Enroll: enr,
	}
}

// accountToken is account's own projected ServiceAccount token, as a caller of the API presents
// it, living well inside the hour one may.
func (s *e2eServer) accountToken(t *testing.T, account string) string {
	t.Helper()
	claims := s.issuer.Claims(account, dispatchAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return s.issuer.Mint(t, s.issuerKey, claims)
}

// e2eSecrets are the memory store's secrets. Every one testApprover owns is human-tier but
// AUTO_READ_TOKEN, so it needs their approval, and each approval-needing secret used across the
// steps gets its own distinct name: requests.Machine.Create's reuseLiveGrant check reuses any
// still-live grant for an exact name-set match against the same enrollment before ever evaluating
// the policy, so two steps sharing one secret name would make a later "fresh pending request"
// silently resolve to an earlier step's already-decided grant instead of creating the new record
// the step means to test.
var e2eSecrets = []memory.Secret{
	policytest.Secret("DEEL_API_KEY", testApprover, policy.TierHuman, "deel-v1"),
	policytest.Secret("SLACK_MCP_XOXP_TOKEN", testApprover, policy.TierHuman, "slack-v1"),
	policytest.Secret("GITHUB_TOKEN", testApprover, policy.TierHuman, "github-v1"),
	policytest.Secret("NOTION_API_KEY", testApprover, policy.TierHuman, "notion-v1"),
	policytest.Secret("LINEAR_API_KEY", testApprover, policy.TierHuman, "linear-v1"),
	policytest.Secret("SHARED_DEPLOY_KEY", policy.OwnerShared, policy.TierHuman, "shared-deploy-v1"),
	// PAGERDUTY_API_KEY is owned by one person who is neither the step-1 session's operator nor
	// policy.OwnerShared: step 11's card is on that one owner's page and nobody else's.
	policytest.Secret("PAGERDUTY_API_KEY", otherPerson, policy.TierHuman, "pagerduty-v1"),
	policytest.Secret("AUTO_READ_TOKEN", testApprover, policy.TierAgent, "read-v1"),
}

// --- HTTP helpers ---

func (s *e2eServer) req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		reader = strings.NewReader(string(b))
	}
	request, err := http.NewRequest(method, s.URL+path, reader)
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
func (s *e2eServer) ui(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return s.req(t, method, path, map[string]string{"Authorization": "Bearer " + s.uiToken}, body)
}

func (s *e2eServer) session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, s.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return s.req(t, method, path, map[string]string{"Proof": p}, body)
}

func (s *e2eServer) launcher(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, s.URL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return s.req(t, method, path, map[string]string{"Proof": p}, body)
}

// createPending opens a pending agent_secret request for name from the step-1 enrollment and
// returns its request and record ids.
func (s *e2eServer) createPending(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, reason, name string) (requestID, recordID string) {
	t.Helper()
	compact := signAgentSecretRequest(t, key, s.URL, reason, name)
	status, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests (%s) = %d, want 200: %s", name, status, body)
	}
	created := decode[wireCreateRequestResponse](t, body)
	if created.State != "pending" || created.RecordID == nil || *created.RecordID == "" {
		t.Fatalf("create response (%s) = %+v, want state=pending with a record_id", name, created)
	}
	return created.RequestID, *created.RecordID
}

// signedIn is a browser signed in to the broker as person, through recordID's page as a person
// arrives from Dispatch's Inbox.
func (s *e2eServer) signedIn(t *testing.T, person, recordID string) *ciphertest.Browser {
	t.Helper()
	b := ciphertest.NewBrowser(t, s.URL, http.DefaultTransport, s.issuer)
	b.SignIn(t, recordID, ciphertest.Person(person))
	return b
}

// status reads the session's own request requestID.
func (s *e2eServer) status(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, requestID string) wireRequestStatus {
	t.Helper()
	status, body := s.session(t, key, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/requests/%s = %d: %s", requestID, status, body)
	}
	return decode[wireRequestStatus](t, body)
}

// grantOf is the grant the session's request requestID was granted, failing t unless it was.
func (s *e2eServer) grantOf(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, requestID string) string {
	t.Helper()
	read := s.status(t, key, enrollmentID, requestID)
	if read.State != "granted" || read.GrantID == nil || *read.GrantID == "" {
		t.Fatalf("request %s = %+v, want granted with a grant_id", requestID, read)
	}
	return *read.GrantID
}

func decode[T any](t *testing.T, body []byte) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(body, &v); err != nil {
		t.Fatalf("decode response: %v (body: %s)", err, body)
	}
	return v
}

// --- wire-shape mirrors of the shared broker contract, the fields this test actually reads ---

type wireError struct {
	Code  string `json:"code"`
	Error string `json:"error"`
}

type wireRecord struct {
	RecordID string `json:"record_id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
	Approver string `json:"approver"`
}

type wireCreateRequestResponse struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	RecordID  *string `json:"record_id"`
}

type wireRequestStatus struct {
	State    string  `json:"state"`
	GrantID  *string `json:"grant_id"`
	Approver *string `json:"approver"`
}

type wirePendingEntry struct {
	RecordID    string   `json:"record_id"`
	Kind        string   `json:"kind"`
	Identifiers []string `json:"identifiers"`
	ApproveURL  string   `json:"approve_url"`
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

func signMachineLoginRequest(t *testing.T, key *ecdsa.PrivateKey, audience, loginHint, host string) string {
	t.Helper()
	compact, err := record.Sign(key, audience, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: host},
	}, "", loginHint, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

// deviceClient is the OAuth client a machine logs in with: the broker's device authorization and
// token endpoints, its requests carrying DPoP proofs signed by key, as the helper's are.
func (s *e2eServer) deviceClient(key *ecdsa.PrivateKey) (*oauth2.Config, context.Context) {
	return &oauth2.Config{
			ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.Scope},
			Endpoint: oauth2.Endpoint{
				DeviceAuthURL: s.URL + "/v1/oauth/device_authorization",
				TokenURL:      s.URL + "/v1/oauth/token",
				AuthStyle:     oauth2.AuthStyleInParams,
			},
		},
		context.WithValue(context.Background(), oauth2.HTTPClient, &http.Client{Transport: cipherclient.NewDPoPTransport(key, http.DefaultTransport)})
}

// deviceLogin asks for a device code for a machine of person on host, signed by key, as the
// helper's `machine login` does, and answers the device authorization.
func (s *e2eServer) deviceLogin(t *testing.T, key *ecdsa.PrivateKey, person, host string) *oauth2.DeviceAuthResponse {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	config, ctx := s.deviceClient(key)
	da, err := config.DeviceAuth(ctx, oauth2.SetAuthURLParam("request", signMachineLoginRequest(t, key, s.URL, person, host)), oauth2.SetAuthURLParam("dpop_jkt", jkt))
	if err != nil {
		t.Fatalf("POST /v1/oauth/device_authorization (%s): %v", person, err)
	}
	return da
}

// deviceToken is one token request for da's device code (RFC 8628 section 3.4), sent and read by
// x/oauth2 itself: clientcredentials' token source posts the device-code grant (its grant_type
// overridden through EndpointParams, which that package allows), the scope and, as
// AuthStyleInParams puts it, the client_id, through the DPoP client ctx carries, and reads the
// answer with the reader each tick of DeviceAccessToken's poll uses. A status outside 200-299, a
// body naming an error, or one with no access_token fails t, and the token keeps the body's fields
// as its extras and dates its expiry from expires_in.
// It exists because the step approves the code before it asks for the token, so
// DeviceAccessToken's poll would only wait out its first interval, a real second on a ticker no
// clock of Envoy's reaches; what the step proves is the broker's answer to a real device-code
// grant, which this request still asks for.
func deviceToken(ctx context.Context, t *testing.T, config *oauth2.Config, da *oauth2.DeviceAuthResponse) *oauth2.Token {
	t.Helper()
	tok, err := (&clientcredentials.Config{
		ClientID:  config.ClientID,
		TokenURL:  config.Endpoint.TokenURL,
		Scopes:    config.Scopes,
		AuthStyle: config.Endpoint.AuthStyle,
		EndpointParams: url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {da.DeviceCode},
		},
	}).Token(ctx)
	if err != nil {
		t.Fatalf("POST /v1/oauth/token (device code): %v", err)
	}
	return tok
}

// --- the test ---

func TestEndToEnd(t *testing.T) {
	ts := newE2EServer(t)

	// Shared across steps: the box enrollment and its session key (step 1), and the step-3 grant
	// later revoked in step 5.
	var (
		enrollmentID string
		sessionKey   *ecdsa.PrivateKey
		grantID      string
	)

	// Step 1: machine login through the device grant (device authorization -> user code -> UI
	// lookup by code -> approve by the operator's login with the code -> credential id -> the
	// machine's device-code token request and a refresh, each naming that credential), then prove
	// the enrollment routes accept a launcher proof ("lid") signed by the machine's own key by
	// creating the box enrollment the later steps reuse.
	t.Run("1_MachineLoginMintsCredentialAcceptedByEnrollmentRoutes", func(t *testing.T) {
		machineKey := ciphertest.NewSigningKey(t)
		da := ts.deviceLogin(t, machineKey, testApprover, "e2e-agents")
		login := struct{ Code string }{da.UserCode}

		status, body := ts.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": login.Code})
		if status != http.StatusOK {
			t.Fatalf("POST /v1/machine-logins/lookup = %d: %s", status, body)
		}
		looked := decode[wireRecord](t, body)
		if looked.Kind != "launcher_credential" || looked.State != "pending" || looked.Approver != testApprover {
			t.Fatalf("lookup = %+v, want kind=launcher_credential state=pending approver=%s", looked, testApprover)
		}

		status, body = ts.ui(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
			map[string]any{"approver": testApprover, "code": login.Code})
		if status != http.StatusOK {
			t.Fatalf("approve machine login = %d: %s", status, body)
		}
		approved := decode[struct {
			State        string  `json:"state"`
			CredentialID *string `json:"credential_id"`
		}](t, body)
		if approved.State != "approved" || approved.CredentialID == nil || *approved.CredentialID == "" {
			t.Fatalf("approve response = %+v, want state=approved with a credential_id", approved)
		}
		launcherCredentialID := *approved.CredentialID

		config, ctx := ts.deviceClient(machineKey)
		tok := deviceToken(ctx, t, config, da)
		if got, _ := tok.Extra("credential_id").(string); got != launcherCredentialID || tok.RefreshToken == "" {
			t.Fatalf("token = credential_id %v, refresh token %t; want %s and a refresh token", tok.Extra("credential_id"), tok.RefreshToken != "", launcherCredentialID)
		}
		stale := *tok
		stale.Expiry = time.Now().Add(-time.Minute)
		refreshed, err := config.TokenSource(ctx, &stale).Token()
		if err != nil {
			t.Fatalf("POST /v1/oauth/token (refresh): %v", err)
		}
		if got, _ := refreshed.Extra("credential_id").(string); got != launcherCredentialID || refreshed.RefreshToken == tok.RefreshToken {
			t.Fatalf("refresh = credential_id %v, rotated %t; want %s and a new refresh token", refreshed.Extra("credential_id"), refreshed.RefreshToken != tok.RefreshToken, launcherCredentialID)
		}

		sessionKey = ciphertest.NewSigningKey(t)
		sessionThumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
		if err != nil {
			t.Fatalf("thumbprint: %v", err)
		}
		status, body = ts.launcher(t, machineKey, launcherCredentialID, http.MethodPost, "/v1/enrollments", map[string]any{
			"kind": "session", "runtime_id": "e2e-session", "operator": testApprover, "thumbprint": sessionThumbprint,
		})
		if status != http.StatusCreated {
			t.Fatalf("POST /v1/enrollments (launcher proof by the machine's own key) = %d, want 201: %s", status, body)
		}
		created := decode[struct {
			EnrollmentID string `json:"enrollment_id"`
		}](t, body)
		if created.EnrollmentID == "" {
			t.Fatalf("created enrollment has no id: %s", body)
		}
		enrollmentID = created.EnrollmentID
	})

	var pendingRequestID, pendingRecordID string

	// Step 2: box enrollment (from step 1), session request with a request object -> pending
	// record listed in GET /v1/pending?approver=sjawhar, linking the record's page on the broker.
	t.Run("2_SessionRequestGoesPendingAndListsForApprover", func(t *testing.T) {
		pendingRequestID, pendingRecordID = ts.createPending(t, sessionKey, enrollmentID, "e2e needs it for the demo", "DEEL_API_KEY")

		status, body := ts.ui(t, http.MethodGet, "/v1/pending?approver="+testApprover, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /v1/pending = %d: %s", status, body)
		}
		pending := decode[struct {
			Pending []wirePendingEntry `json:"pending"`
		}](t, body)
		found := false
		for _, p := range pending.Pending {
			if p.RecordID == pendingRecordID {
				found = true
				if p.Kind != "agent_secret" || len(p.Identifiers) != 1 || p.Identifiers[0] != "DEEL_API_KEY" || p.ApproveURL != ts.URL+"/approve/"+pendingRecordID {
					t.Fatalf("pending entry = %+v, want kind=agent_secret identifiers=[DEEL_API_KEY] linking %s/approve/%s", p, ts.URL, pendingRecordID)
				}
			}
		}
		if !found {
			t.Fatalf("GET /v1/pending = %+v, want record %s listed", pending, pendingRecordID)
		}
	})

	// Step 3: the record's approver opens its page on the broker, signs in to the broker, and
	// approves it there -> grant -> the session's own POST .../values releases the fake secret's
	// exact configured value.
	t.Run("3_ApproverApprovesOnTheBrokersPageAndValuesRelease", func(t *testing.T) {
		b := ts.signedIn(t, testApprover, pendingRecordID)
		page := b.Page(t, pendingRecordID)
		if text := ciphertest.PageText(t, page.Body); !strings.Contains(text, "DEEL_API_KEY") || !strings.Contains(text, "e2e needs it for the demo") {
			t.Fatalf("the record's page does not print its secret and reason:\n%s", text)
		}
		b.Decide(t, pendingRecordID, true)
		grantID = ts.grantOf(t, sessionKey, enrollmentID, pendingRequestID)

		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
		if status != http.StatusOK {
			t.Fatalf("POST /v1/grants/{id}/values = %d: %s", status, body)
		}
		values := decode[struct {
			Values map[string]string `json:"values"`
		}](t, body)
		if values.Values["DEEL_API_KEY"] != "deel-v1" {
			t.Fatalf("values = %+v, want DEEL_API_KEY=deel-v1", values.Values)
		}
	})

	// Step 4: deny path on a second request — a fresh request from the same enrollment, denied by
	// its approver, ends denied with no grant.
	t.Run("4_SecondRequestDeniedHasNoGrant", func(t *testing.T) {
		requestID, recordID := ts.createPending(t, sessionKey, enrollmentID, "e2e second ask", "SLACK_MCP_XOXP_TOKEN")

		ts.signedIn(t, testApprover, recordID).Decide(t, recordID, false)

		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
		if status != http.StatusOK {
			t.Fatalf("GET /v1/requests/{id} (denied) = %d: %s", status, body)
		}
		statusResp := decode[wireRequestStatus](t, body)
		if statusResp.State != "denied" || statusResp.GrantID != nil {
			t.Fatalf("denied request status = %+v, want state=denied grant_id=nil", statusResp)
		}
	})

	// Step 5: revoke-by-approver kills the step-3 grant — a subsequent values call refuses it.
	t.Run("5_RevokeByApproverKillsTheGrant", func(t *testing.T) {
		status, body := ts.ui(t, http.MethodPost, "/v1/grants/"+grantID+"/revoke-by-approver",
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
	})

	// Step 6: a forged grant row — inserted straight into Postgres, bypassing every handler,
	// pointing at a request whose record was never decided (no approved event exists at all) —
	// releases nothing: VerifyChain's re-verification finds no approval event and refuses with
	// GRANT_CHAIN_INVALID.
	t.Run("6_ForgedGrantRowReleasesNothing", func(t *testing.T) {
		requestID, _ := ts.createPending(t, sessionKey, enrollmentID, "e2e forged-grant target", "GITHUB_TOKEN")

		forgedGrantID := uuid.NewString()
		if _, err := ts.Store.Pool.Exec(context.Background(),
			`insert into grants (id, request_id, enrollment_id, approver, expires_at) values ($1,$2,$3,$4, now() + interval '1 hour')`,
			forgedGrantID, requestID, enrollmentID, testApprover); err != nil {
			t.Fatalf("insert forged grants row: %v", err)
		}

		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/grants/"+forgedGrantID+"/values", nil)
		if status != http.StatusForbidden {
			t.Fatalf("values on forged grant = %d, want 403: %s", status, body)
		}
		werr := decode[wireError](t, body)
		if werr.Code != "GRANT_CHAIN_INVALID" {
			t.Fatalf("code = %q, want GRANT_CHAIN_INVALID", werr.Code)
		}
	})

	// Step 7: a secret request is decided only on the broker's own page, by its approver signed in
	// to the broker: the account route answers a caller with no ServiceAccount token 401 before it
	// reads the record, naming nothing of it, and answers 403 DECIDE_ON_BROKER_PAGE naming that page
	// to a listed caller giving the approver's own login; another person signed in to the page is
	// offered no decision; the request is still pending, and its approver's approval on the page
	// then releases the value.
	t.Run("7_TheAccountRoutesOrAnotherPersonDecideNothing", func(t *testing.T) {
		requestID, recordID := ts.createPending(t, sessionKey, enrollmentID, "e2e wrong login", "NOTION_API_KEY")

		status, body := ts.req(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve", nil,
			map[string]any{"approver": testApprover})
		if status != http.StatusUnauthorized || decode[wireError](t, body).Code != "ACCOUNT_TOKEN_INVALID" || strings.Contains(string(body), recordID) {
			t.Fatalf("approve with no ServiceAccount token = %d %s, want 401 ACCOUNT_TOKEN_INVALID naming nothing of the record", status, body)
		}
		status, body = ts.ui(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve",
			map[string]any{"approver": testApprover})
		refusal := decode[struct {
			Code       string `json:"code"`
			ApproveURL string `json:"approve_url"`
		}](t, body)
		if status != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != ts.URL+"/approve/"+recordID {
			t.Fatalf("approve through the account route = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming the record's page", status, body)
		}
		if form := ciphertest.DecisionForm(t, ts.signedIn(t, otherPerson, recordID).Page(t, recordID).Body, recordID); form != nil {
			t.Fatalf("%s's page offers a decision on %s's request", otherPerson, testApprover)
		}
		if read := ts.status(t, sessionKey, enrollmentID, requestID); read.State != "pending" {
			t.Fatalf("request after the refused decisions = %+v, want pending", read)
		}

		ts.signedIn(t, testApprover, recordID).Decide(t, recordID, true)
		ts.awaitValue(t, sessionKey, enrollmentID, ts.grantOf(t, sessionKey, enrollmentID, requestID), "NOTION_API_KEY", "notion-v1")
	})

	// Step 8: an owner edits LINEAR_API_KEY's owner tag to a GitHub login, which names no person.
	// The live reload refuses that one secret, writing its name, why and the owner it lacks in one
	// line for the change however many reloads find it refused, and a fresh request for it answers
	// 400 UNKNOWN_SECRET while every other secret is still served; once the tag names a person
	// again the next reload serves it again, writing the one line that says it is servable.
	t.Run("8_MalformedOwnerTagIsRefusedByTheLiveReload", func(t *testing.T) {
		linear := policytest.Secret("LINEAR_API_KEY", "sjawhar", policy.TierHuman, "linear-v1")
		ts.Secrets.Put(linear)
		refused := "ERROR " + policy.RefusedMessage + " name=" + policytest.ID("LINEAR_API_KEY") + " reason=owner-tag-malformed owner=\"\" first_load=false\n"
		ts.awaitStatus(t, "LINEAR_API_KEY", http.StatusBadRequest, "UNKNOWN_SECRET")
		ts.createPending(t, sessionKey, enrollmentID, "e2e other secrets still served", "SLACK_MCP_XOXP_TOKEN")

		ts.Secrets.Put(policytest.Secret("LINEAR_API_KEY", testApprover, policy.TierHuman, "linear-v1"))
		ts.awaitStatus(t, "LINEAR_API_KEY", http.StatusOK, "")
		// Every reload since the edit, a reloadInterval apart, found the secret as the one before
		// did, but the two that changed its state.
		servable := "INFO " + policy.ServableMessage + " name=" + policytest.ID("LINEAR_API_KEY") + " reason=owner-tag-malformed owner=\"\" now=servable\n"
		if log := ts.Log.String(); strings.Count(log, refused) != 1 || strings.Count(log, servable) != 1 || strings.Index(log, refused) > strings.Index(log, servable) {
			t.Fatalf("broker log holds %d of the line %q and %d of %q, want one of each in that order:\n%s",
				strings.Count(log, refused), refused, strings.Count(log, servable), servable, log)
		}
	})

	// Step 9: a shared human-tier secret's request names "anyone" as its approver and is listed for
	// the person responsible for the session that asked, its operator, and for nobody else; a
	// person who is neither its requester's operator nor anyone the policy names still approves it
	// on the broker's page, and that approval releases its value.
	t.Run("9_AnyoneSignedInApprovesASharedHumanTierSecret", func(t *testing.T) {
		requestID, recordID := ts.createPending(t, sessionKey, enrollmentID, "e2e shared deploy", "SHARED_DEPLOY_KEY")
		if read := ts.status(t, sessionKey, enrollmentID, requestID); read.Approver == nil || *read.Approver != record.AnyoneApprover {
			t.Fatalf("shared request = %+v, want approver %q", read, record.AnyoneApprover)
		}
		ts.awaitPendingFor(t, testApprover, recordID)
		ts.refutePendingFor(t, otherPerson, recordID)

		ts.signedIn(t, otherPerson, recordID).Decide(t, recordID, true)
		ts.awaitValue(t, sessionKey, enrollmentID, ts.grantOf(t, sessionKey, enrollmentID, requestID), "SHARED_DEPLOY_KEY", "shared-deploy-v1")
	})

	// Step 10: otherPerson logs their own machine in and its session asks for testApprover's
	// agent-tier AUTO_READ_TOKEN, which testApprover's own session gets at once: the request is an
	// approval request to testApprover, the owner, never to otherPerson, and the owner's approval
	// releases it.
	t.Run("10_AnotherPersonsSessionAsksTheOwnerOfAnAgentTierSecret", func(t *testing.T) {
		status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, sessionKey, ts.URL, "mine", "AUTO_READ_TOKEN"), "session_id": nil})
		if status != http.StatusOK || decode[wireCreateRequestResponse](t, body).State != "granted" {
			t.Fatalf("the owner's own session asking for AUTO_READ_TOKEN = %d %s, want granted at once", status, body)
		}

		otherEnrollment, otherKey := ts.loginAndEnroll(t, otherPerson, "e2e-ben")
		requestID, recordID := ts.createPending(t, otherKey, otherEnrollment, "ben's agent needs it", "AUTO_READ_TOKEN")
		if read := ts.status(t, otherKey, otherEnrollment, requestID); read.Approver == nil || *read.Approver != testApprover {
			t.Fatalf("ben's request = %+v, want its approver to be the owner %s", read, testApprover)
		}
		ts.awaitPendingFor(t, testApprover, recordID)
		if form := ciphertest.DecisionForm(t, ts.signedIn(t, otherPerson, recordID).Page(t, recordID).Body, recordID); form != nil {
			t.Fatalf("the requester's own operator %s is offered a decision on the owner's request", otherPerson)
		}
		ts.signedIn(t, testApprover, recordID).Decide(t, recordID, true)
		ts.awaitValue(t, otherKey, otherEnrollment, ts.grantOf(t, otherKey, otherEnrollment, requestID), "AUTO_READ_TOKEN", "read-v1")
	})

	// Step 11: a human-tier secret owned by one identity that is neither the asking session's
	// operator nor policy.OwnerShared. Step 9 is this step's control: there a shared-owner
	// human-tier secret's card waits on record.AnyoneApprover, so a person whose page does not
	// list it may still release it. Here the card is on exactly one
	// person's page — the owner's — and on nobody else's: not the requesting session's own
	// operator's, and not the shared approver's pending list. Only that one owner, signed in to
	// the broker, decides it on the broker's own page, as step 3's approver does, and only then
	// does the value reach the asking session.
	t.Run("11_OnlyTheSoleOwnerOfAHumanTierSecretApprovesIt", func(t *testing.T) {
		requestID, recordID := ts.createPending(t, sessionKey, enrollmentID, "e2e needs the pager", "PAGERDUTY_API_KEY")
		if read := ts.status(t, sessionKey, enrollmentID, requestID); read.State != "pending" || read.Approver == nil || *read.Approver != otherPerson {
			t.Fatalf("request for the sole owner's secret = %+v, want pending with approver %s", read, otherPerson)
		}
		ts.awaitPendingFor(t, otherPerson, recordID)
		// Nobody else has a pending row for it: neither the requesting session's own operator,
		// who owns every other human-tier secret here, nor the shared approver step 9 relies on.
		ts.refutePendingFor(t, testApprover, recordID)
		ts.refutePendingFor(t, record.AnyoneApprover, recordID)
		var approver string
		if err := ts.Store.Pool.QueryRow(context.Background(),
			`select approver from credential_requests where id = $1`, recordID).Scan(&approver); err != nil {
			t.Fatalf("read credential_requests.approver of %s: %v", recordID, err)
		}
		if approver != otherPerson {
			t.Fatalf("credential_requests.approver = %q, want the sole owner %q", approver, otherPerson)
		}
		if form := ciphertest.DecisionForm(t, ts.signedIn(t, testApprover, recordID).Page(t, recordID).Body, recordID); form != nil {
			t.Fatalf("the requesting session's own operator %s is offered a decision on %s's secret", testApprover, otherPerson)
		}

		ts.signedIn(t, otherPerson, recordID).Decide(t, recordID, true)
		ts.awaitValue(t, sessionKey, enrollmentID, ts.grantOf(t, sessionKey, enrollmentID, requestID), "PAGERDUTY_API_KEY", "pagerduty-v1")
	})
}

// awaitStatus moves the policy's reload clock a second past its next tick, which reloads the
// policy and so applies a tag edit, and asks for name from a fresh session until the create route
// answers status (and, for an error, code). It returns only once that reload has returned, so the
// next call's move fires the next tick and never the bound of a reload still running.
//
// The reload loop (policy.NewCurrentOn) is the one code that arms on the reload clock, and each
// reload arms it twice: its bound (reloadInterval, a deadline context), then, once it has
// cancelled that bound, the next tick (clock.Ticker.Next). A wait for a timer at the next tick
// alone does not tell the two apart: the reload arms its bound when it reads the fake, which may
// still stand at the tick (clocktest's package doc), and the bound then falls due with the next
// tick. So awaitStatus waits until the clock has seen both arms and holds one timer: once Next has
// armed, the bound is cancelled, so that one timer is the next tick and the reload has returned.
// It reads no deadline into that timer: Next reads the fake for its wait and arms it with Reset
// under a second hold of the fake's lock, so a reload whose Next read the fake inside the move's
// gap, and whose Reset came after the move went on, arms the next tick from the move's target, a
// second after the grid's moment. The next call reads the tick wherever Next put it.
func (s *e2eServer) awaitStatus(t *testing.T, name string, status int, code string) {
	t.Helper()
	enrollmentID, key := s.loginAndEnroll(t, testApprover, "e2e-reload-"+uuid.NewString()[:8])
	tick := s.reloads.AwaitArmed(t, "the policy's next reload tick", 1)
	// The loop waits on the tick, so it arms nothing between this reading and the move.
	armed := s.reloads.Arms()
	s.reloads.Set(tick[0].Add(time.Second))
	testwait.Until(t, fmt.Sprintf("POST /v1/requests (%s) to answer %d %s once the reload has run", name, status, code), func() (string, bool) {
		got, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
			map[string]any{"request": signAgentSecretRequest(t, key, s.URL, "reload", name), "session_id": nil})
		return fmt.Sprintf("%d %s", got, body), got == status && (code == "" || decode[wireError](t, body).Code == code)
	})
	what := fmt.Sprintf("the reload to arm its bound and then the next tick (the reload clock's arm count at %d or more, from %d before the move), and to hold the tick alone", armed+2, armed)
	s.reloads.AwaitArmedWhere(t, what, func(pending []time.Time) bool {
		return s.reloads.Arms() >= armed+2 && len(pending) == 1
	})
}

// pendingListsFor answers whether GET /v1/pending?approver=<person> lists recordID, with the
// body it read.
func (s *e2eServer) pendingListsFor(t *testing.T, person, recordID string) (bool, []byte) {
	t.Helper()
	status, body := s.ui(t, http.MethodGet, "/v1/pending?approver="+person, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/pending?approver=%s = %d: %s", person, status, body)
	}
	for _, p := range decode[struct {
		Pending []wirePendingEntry `json:"pending"`
	}](t, body).Pending {
		if p.RecordID == recordID {
			return true, body
		}
	}
	return false, body
}

// awaitPendingFor fails t unless GET /v1/pending?approver=<person> lists recordID.
func (s *e2eServer) awaitPendingFor(t *testing.T, person, recordID string) {
	t.Helper()
	if listed, body := s.pendingListsFor(t, person, recordID); !listed {
		t.Fatalf("GET /v1/pending?approver=%s = %s, want record %s listed", person, body, recordID)
	}
}

// refutePendingFor fails t if GET /v1/pending?approver=<person> lists recordID: the card is on
// that person's page when it must not be.
func (s *e2eServer) refutePendingFor(t *testing.T, person, recordID string) {
	t.Helper()
	if listed, _ := s.pendingListsFor(t, person, recordID); listed {
		t.Fatalf("GET /v1/pending?approver=%s lists record %s, want it on no page but its owner's", person, recordID)
	}
}

// awaitValue fails t unless the session's grant releases name's value.
func (s *e2eServer) awaitValue(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID, name, value string) {
	t.Helper()
	status, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK || decode[struct {
		Values map[string]string `json:"values"`
	}](t, body).Values[name] != value {
		t.Fatalf("values of grant %s = %d %s, want %s=%s", grantID, status, body, name, value)
	}
}

// loginAndEnroll logs a machine of person in (their own approval of their own machine login) and
// enrolls a box session under it, as step 1 does for testApprover.
func (s *e2eServer) loginAndEnroll(t *testing.T, person, host string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	machineKey := ciphertest.NewSigningKey(t)
	code := s.deviceLogin(t, machineKey, person, host).UserCode
	_, body := s.ui(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": code})
	recordID := decode[wireRecord](t, body).RecordID
	status, body := s.ui(t, http.MethodPost, "/v1/credential-requests/"+recordID+"/approve",
		map[string]any{"approver": person, "code": code})
	if status != http.StatusOK {
		t.Fatalf("approve %s's machine login = %d: %s", person, status, body)
	}
	credentialID := *decode[struct {
		CredentialID *string `json:"credential_id"`
	}](t, body).CredentialID
	sessionKey := ciphertest.NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	status, body = s.launcher(t, machineKey, credentialID, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": host + "-session", "thumbprint": thumbprint})
	if status != http.StatusCreated {
		t.Fatalf("enroll %s's session = %d: %s", person, status, body)
	}
	return decode[struct {
		EnrollmentID string `json:"enrollment_id"`
	}](t, body).EnrollmentID, sessionKey
}
