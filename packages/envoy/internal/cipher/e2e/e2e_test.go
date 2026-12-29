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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/enroll"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/groups"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/aws"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	dispatchAccount  = "system:serviceaccount:example-ns:example-dispatch"
	dispatchAudience = "agent-secrets"
	testApprover     = "sami@example.com"
	otherPerson      = "ben@example.com"

	reloadInterval = 5 * time.Minute
)

type e2eServer struct {
	URL     string
	Store   *store.Store
	Secrets *memory.Store
	Log     fmt.Stringer
	Groups  *groups.Reader
	uiToken string
	issuer  *oidctest.Issuer
	reloads *clocktest.Fake
}

type e2eOptions struct {
	secrets                                []memory.Secret
	profiles                               string
	directoryURL, directoryAccount, iamURL string
	anthropicURL                           string
	serviceAccounts                        map[string]string
	now                                    func() time.Time
}

const (
	e2eProxyURL      = "http://127.0.0.1:13381"
	e2eCACertificate = "-----BEGIN CERTIFICATE-----\ne2e-airlock-ca\n-----END CERTIFICATE-----\n"
)

func newE2EServer(t *testing.T) *e2eServer {
	t.Helper()
	return newE2EServerWith(t, e2eOptions{secrets: e2eSecrets})
}

func newE2EServerWith(t *testing.T, o e2eOptions) *e2eServer {
	t.Helper()
	st := storetest.Open(t)
	logged := policytest.CaptureLog(t)

	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	enr, err := enroll.New(&enroll.Service{Store: st, Lease: time.Hour}, requests.PendingEnder{})
	if err != nil {
		t.Fatalf("enroll.New: %v", err)
	}
	enr.Chain = enroll.NewChainVerifier(st, srv.URL, time.Minute)

	local := memory.New(o.secrets...)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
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
	loader = policytest.Bind(loader, st)
	reloads := clocktest.New(time.Now())
	current, err := policy.NewCurrentOn(ctx, loader, reloadInterval, reloads)
	if err != nil {
		t.Fatalf("policy.NewCurrentOn: %v", err)
	}

	federation := &secrets.AnthropicFederation{
		Accounts:      o.serviceAccounts,
		IdentityToken: (&ciphertoken.GoogleAccounts{Audience: secrets.AnthropicAudience, IAMCredentialsURL: o.iamURL}).Read,
		TokenURL:      o.anthropicURL, Now: o.now,
	}
	reqMachine := &requests.Machine{
		Store: st, Policy: current, Secrets: local,
		PendingTTL: 12 * time.Hour,
		Clock:      reloads,
		Audience:   srv.URL, Skew: time.Minute, Replay: enr.Replay,
		Groups:          reader,
		AirlockProxyURL: e2eProxyURL,
		ProxyRoots:      func() string { return e2eCACertificate },
		Minters: map[string]requests.TypeMinter{
			policy.TypeAnthropicFederation: {Mint: federation.Mint, Metadata: federation.Metadata},
		},
	}
	reqMachine.Chain = requests.NewChainVerifier(st, srv.URL, time.Minute, reqMachine.Policy)
	reqMachine.Chain.Groups = reader
	issuer := oidctest.New(t)
	issuerKey := issuer.PublishKey(t, "signing-key")
	provider := ciphertest.NewOAuthProvider(t, st, issuer)
	mach, err := machine.New(machine.Service{
		Store: st, Enroll: enr, Policy: current,
		Audience: srv.URL, Skew: time.Minute, PendingTTL: 15 * time.Minute, CredentialLifetime: 7 * 24 * time.Hour,
		OAuth: provider, Replay: enr.Replay,
	}, requests.RecordWriter{})
	if err != nil {
		t.Fatalf("machine.New: %v", err)
	}

	api.Register(mux, api.Deps{
		PublicURL:   srv.URL,
		APIAccounts: map[identity.Account]api.Account{ciphertest.ClusterAccount(t, dispatchAccount): ciphertest.Caller(t, "dispatch")},
		Callers:     ciphertest.ClusterCallers(t, issuer.URL(), dispatchAudience),
		Enroll:      enr, Machine: reqMachine, MachineLogin: mach,
		OAuth: provider, DeviceLogin: mach.LoginDevice, TokenHooks: mach.TokenHooks(),
		Proof:  &proof.Verifier{Skew: time.Minute, Lookup: enr.Lookup, LookupLauncher: enr.AuthenticateLauncher, Replay: enr.Replay},
		Policy: current, SecretsStore: aws.Name, SecretsPrefix: policytest.Prefix,
		Approval: ciphertest.NewApprovalPage(t, ciphertest.SignIn(issuer, issuerKey), srv.URL, st, reqMachine),
	})

	callerClaims := issuer.Claims(dispatchAccount, dispatchAudience)
	callerClaims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	return &e2eServer{
		URL: srv.URL, Store: st, Secrets: local, Log: logged, Groups: reader,
		uiToken: issuer.Mint(t, issuerKey, callerClaims), issuer: issuer, reloads: reloads,
	}
}

var e2eSecrets = []memory.Secret{
	policytest.Secret("DEEL_API_KEY", testApprover, policy.TierHuman, "deel-v1"),
	policytest.Secret("SLACK_MCP_XOXP_TOKEN", testApprover, policy.TierHuman, "slack-v1"),
	policytest.Secret("GITHUB_TOKEN", testApprover, policy.TierHuman, "github-v1"),
	policytest.Secret("NOTION_API_KEY", testApprover, policy.TierHuman, "notion-v1"),
	policytest.Secret("LINEAR_API_KEY", testApprover, policy.TierHuman, "linear-v1"),
	policytest.Secret("SHARED_DEPLOY_KEY", policy.OwnerShared, policy.TierHuman, "shared-deploy-v1"),
	policytest.Secret("PAGERDUTY_API_KEY", otherPerson, policy.TierHuman, "pagerduty-v1"),
	policytest.Secret("AUTO_READ_TOKEN", testApprover, policy.TierAgent, "read-v1"),
}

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

func (s *e2eServer) signedIn(t *testing.T, person, recordID string) *ciphertest.Browser {
	t.Helper()
	b := ciphertest.NewBrowser(t, s.URL, http.DefaultTransport, s.issuer)
	b.SignIn(t, recordID, ciphertest.Person(person))
	return b
}

func (s *e2eServer) status(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, requestID string) wireRequestStatus {
	t.Helper()
	status, body := s.session(t, key, enrollmentID, http.MethodGet, "/v1/requests/"+requestID, nil)
	if status != http.StatusOK {
		t.Fatalf("GET /v1/requests/%s = %d: %s", requestID, status, body)
	}
	return decode[wireRequestStatus](t, body)
}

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

// If this test fails because it is brittle, delete it.
func TestEndToEnd(t *testing.T) {
	ts := newE2EServer(t)

	var (
		enrollmentID string
		sessionKey   *ecdsa.PrivateKey
		grantID      string
	)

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

	t.Run("8_MalformedOwnerTagIsRefusedByTheLiveReload", func(t *testing.T) {
		linear := policytest.Secret("LINEAR_API_KEY", "sjawhar", policy.TierHuman, "linear-v1")
		ts.Secrets.Put(linear)
		refused := "ERROR " + policy.RefusedMessage + " name=" + policytest.ID("LINEAR_API_KEY") + " reason=owner-tag-malformed owner=\"\" first_load=false\n"
		ts.awaitStatus(t, "LINEAR_API_KEY", http.StatusBadRequest, "UNKNOWN_SECRET")
		ts.createPending(t, sessionKey, enrollmentID, "e2e other secrets still served", "SLACK_MCP_XOXP_TOKEN")

		ts.Secrets.Put(policytest.Secret("LINEAR_API_KEY", testApprover, policy.TierHuman, "linear-v1"))
		ts.awaitStatus(t, "LINEAR_API_KEY", http.StatusOK, "")
		servable := "INFO " + policy.ServableMessage + " name=" + policytest.ID("LINEAR_API_KEY") + " reason=owner-tag-malformed owner=\"\" now=servable\n"
		if log := ts.Log.String(); strings.Count(log, refused) != 1 || strings.Count(log, servable) != 1 || strings.Index(log, refused) > strings.Index(log, servable) {
			t.Fatalf("broker log holds %d of the line %q and %d of %q, want one of each in that order:\n%s",
				strings.Count(log, refused), refused, strings.Count(log, servable), servable, log)
		}
	})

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

	t.Run("11_OnlyTheSoleOwnerOfAHumanTierSecretApprovesIt", func(t *testing.T) {
		requestID, recordID := ts.createPending(t, sessionKey, enrollmentID, "e2e needs the pager", "PAGERDUTY_API_KEY")
		if read := ts.status(t, sessionKey, enrollmentID, requestID); read.State != "pending" || read.Approver == nil || *read.Approver != otherPerson {
			t.Fatalf("request for the sole owner's secret = %+v, want pending with approver %s", read, otherPerson)
		}
		ts.awaitPendingFor(t, otherPerson, recordID)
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

func (s *e2eServer) awaitStatus(t *testing.T, name string, status int, code string) {
	t.Helper()
	enrollmentID, key := s.loginAndEnroll(t, testApprover, "e2e-reload-"+uuid.NewString()[:8])
	tick := s.reloads.AwaitArmed(t, "the policy's next reload tick", 1)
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

func (s *e2eServer) awaitPendingFor(t *testing.T, person, recordID string) {
	t.Helper()
	if listed, body := s.pendingListsFor(t, person, recordID); !listed {
		t.Fatalf("GET /v1/pending?approver=%s = %s, want record %s listed", person, body, recordID)
	}
}

func (s *e2eServer) refutePendingFor(t *testing.T, person, recordID string) {
	t.Helper()
	if listed, _ := s.pendingListsFor(t, person, recordID); listed {
		t.Fatalf("GET /v1/pending?approver=%s lists record %s, want it on no page but its owner's", person, recordID)
	}
}

func (s *e2eServer) awaitValue(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID, name, value string) {
	t.Helper()
	status, body := s.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK || decode[struct {
		Values map[string]string `json:"values"`
	}](t, body).Values[name] != value {
		t.Fatalf("values of grant %s = %d %s, want %s=%s", grantID, status, body, name, value)
	}
}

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
