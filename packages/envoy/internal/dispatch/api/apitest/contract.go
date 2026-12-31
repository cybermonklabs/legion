//go:build testhooks

package apitest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/machine"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/requests"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	dispatchstore "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	ContractApprover = "sami@example.com"

	ContractOther           = "mallory@example.com"
	ContractDispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	ContractDaemonAccount   = "system:serviceaccount:legion-system:legion-daemon-contract"
	ContractTokenAudience   = "agent-secrets"
)

type ContractRig struct {
	Dispatch       http.Handler
	BrokerURL      string
	BrokerStore    *store.Store         `json:"-"`
	DispatchStore  *dispatchstore.Store `json:"-"`
	DispatchToken  string               `json:"-"`
	Issuer         *oidctest.Issuer     `json:"-"`
	IssuerKey      *oidctest.Key        `json:"-"`
	RequestMachine *requests.Machine    `json:"-"`
	MachineLogins  *machine.Service     `json:"-"`
	Clock          *clocktest.Fake      `json:"-"`
}

var (
	contractIssuerKeyOnce   sync.Once
	contractSharedIssuerKey *oidctest.Key
)

func ContractIssuerKey(t *testing.T) *oidctest.Key {
	t.Helper()
	contractIssuerKeyOnce.Do(func() { contractSharedIssuerKey = oidctest.NewKey(t, "signing-key") })
	if contractSharedIssuerKey == nil {
		t.Fatalf("the contract rigs' shared issuer signing key: its generation failed in an earlier test")
	}
	return contractSharedIssuerKey
}

func ContractSigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func (rig *ContractRig) newSessionEnrollment(t *testing.T, operator string) (enrollmentID string, key *ecdsa.PrivateKey) {
	t.Helper()
	ctx := context.Background()
	key = ContractSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	credentialID := uuid.New()
	if _, err := rig.BrokerStore.Pool.Exec(ctx, `insert into launcher_credentials (id, operator, host, key_thumbprint, public_jwk, expires_at)
		values ($1,$2,'test-host',$3,'{}'::jsonb, now() + interval '30 days')`, credentialID, operator, thumbprint); err != nil {
		t.Fatalf("insert launcher_credentials: %v", err)
	}
	enrollmentID = uuid.NewString()
	if _, err := rig.BrokerStore.Pool.Exec(ctx, `insert into enrollments (id, kind, runtime_id, operator, thumbprint, launcher_credential_id, lease_expires_at)
		values ($1,'session',$2,$3,$4,$5, now() + make_interval(secs => $6))`, enrollmentID, "session-"+t.Name(), operator, thumbprint, credentialID, PastTheRun.Seconds()); err != nil {
		t.Fatalf("insert enrollments: %v", err)
	}
	return enrollmentID, key
}

func (rig *ContractRig) BrokerReq(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	request, err := http.NewRequest(method, rig.BrokerURL+path, nil)
	if body != nil {
		encoded, marshalErr := json.Marshal(body)
		if marshalErr != nil {
			t.Fatalf("marshal request body: %v", marshalErr)
		}
		request, err = http.NewRequest(method, rig.BrokerURL+path, strings.NewReader(string(encoded)))
		if err == nil {
			request.Header.Set("Content-Type", "application/json")
		}
	}
	if err != nil {
		t.Fatalf("build request: %v", err)
	}
	for k, v := range headers {
		request.Header.Set(k, v)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	respBody, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s %s response: %v", method, path, err)
	}
	return response.StatusCode, respBody
}

type ContractSession struct {
	RequestID    string
	RecordID     string
	EnrollmentID string
	Key          *ecdsa.PrivateKey
}

type contractRequested struct {
	RequestID string  `json:"request_id"`
	State     string  `json:"state"`
	GrantID   *string `json:"grant_id"`
	RecordID  *string `json:"record_id"`
}

func (rig *ContractRig) NewSession(t *testing.T, operator string) ContractSession {
	t.Helper()
	enrollmentID, key := rig.newSessionEnrollment(t, operator)
	return ContractSession{EnrollmentID: enrollmentID, Key: key}
}

func (rig *ContractRig) Request(t *testing.T, session ContractSession, reason string, names ...string) contractRequested {
	t.Helper()
	details := make([]record.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = record.AuthorizationDetail{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}
	}
	compact, err := record.Sign(session.Key, rig.BrokerURL, details, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	p, err := proof.Sign(session.Key, session.EnrollmentID, http.MethodPost, rig.BrokerURL+"/v1/requests", time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	status, body := rig.BrokerReq(t, http.MethodPost, "/v1/requests", map[string]string{"Proof": p},
		map[string]any{"request": compact, "session_id": nil})
	if status != http.StatusOK {
		t.Fatalf("POST /v1/requests = %d: %s", status, body)
	}
	var created contractRequested
	if err := json.Unmarshal(body, &created); err != nil {
		t.Fatalf("decode create-request response: %v (body: %s)", err, body)
	}
	return created
}

func (rig *ContractRig) CreatePendingAgentSecretRecord(t *testing.T, reason string, names ...string) ContractSession {
	t.Helper()
	session := rig.NewSession(t, ContractApprover)
	created := rig.Request(t, session, reason, names...)
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("create-request = %+v, want pending with a record", created)
	}
	session.RequestID, session.RecordID = created.RequestID, *created.RecordID
	return session
}

func (rig *ContractRig) ApproveOnBrokerPage(t *testing.T, login, recordID string) {
	t.Helper()
	ciphertest.Decide(t, rig.BrokerURL, rig.Issuer, login, recordID, true)
}

func (rig *ContractRig) ApproveOnBrokerPageRefused(t *testing.T, login, recordID, code string) {
	t.Helper()
	ciphertest.DecideRefused(t, rig.BrokerURL, rig.Issuer, login, recordID, true, code)
}

func (rig *ContractRig) GrantOf(t *testing.T, session ContractSession, requestID string) string {
	t.Helper()
	path := "/v1/requests/" + requestID
	p, err := proof.Sign(session.Key, session.EnrollmentID, http.MethodGet, rig.BrokerURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	status, body := rig.BrokerReq(t, http.MethodGet, path, map[string]string{"Proof": p}, nil)
	var read contractRequested
	if err := json.Unmarshal(body, &read); status != http.StatusOK || err != nil || read.State != "granted" || read.GrantID == nil {
		t.Fatalf("GET %s = %d %s (%v), want a granted request with a grant_id", path, status, body, err)
	}
	return *read.GrantID
}

func (rig *ContractRig) Values(t *testing.T, pending ContractSession, grantID string) (int, map[string]string) {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := proof.Sign(pending.Key, pending.EnrollmentID, http.MethodPost, rig.BrokerURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	status, body := rig.BrokerReq(t, http.MethodPost, path, map[string]string{"Proof": p}, nil)
	var released struct {
		Values map[string]string `json:"values"`
	}
	_ = json.Unmarshal(body, &released)
	return status, released.Values
}

type ContractRecord struct {
	RecordID string `json:"record_id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
}

type ContractError struct {
	Code       string `json:"code"`
	ApproveURL string `json:"approve_url"`
}

func (rig *ContractRig) DecisionEvents(t *testing.T, recordID string) int {
	t.Helper()
	var n int
	if err := rig.BrokerStore.Pool.QueryRow(context.Background(),
		`select count(*) from credential_request_events where record_id=$1 and event in ('approved', 'denied')`, recordID).Scan(&n); err != nil {
		t.Fatalf("count %s's decisions: %v", recordID, err)
	}
	return n
}

type contractPending struct {
	RecordID    string    `json:"record_id"`
	Kind        string    `json:"kind"`
	Identifiers []string  `json:"identifiers"`
	ApproveURL  string    `json:"approve_url"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (rig *ContractRig) PendingFor(t *testing.T, login string) []contractPending {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET pending as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return DecodeBody[struct {
		Pending []contractPending `json:"pending"`
	}](t, resp).Pending
}

type contractGrant struct {
	GrantID  string   `json:"grant_id"`
	Granted  string   `json:"granted"`
	RecordID *string  `json:"record_id"`
	Approver *string  `json:"approver"`
	Names    []string `json:"names"`
}

func (rig *ContractRig) GrantsOf(t *testing.T, login string) []contractGrant {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/credential-grants?approver=me", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET grants as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return DecodeBody[struct {
		Grants []contractGrant `json:"grants"`
	}](t, resp).Grants
}

func AsJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(data)
}

func (rig *ContractRig) ApproveMachineLogin(t *testing.T, approver, host string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	machineKey := ContractSigningKey(t)
	compact, err := record.Sign(machineKey, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: host}}, "", approver, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	code, recordID := rig.StartMachineLogin(t, machineKey, compact, approver)
	approvePath := "/api/v1/credential-requests/" + recordID + "/approve"
	noCode := DispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{}, approver)
	if noCode.Code != http.StatusBadRequest || DecodeBody[ContractError](t, noCode).Code != "CODE_REQUIRED" {
		t.Fatalf("machine approve without its code = %d %s, want 400 CODE_REQUIRED", noCode.Code, noCode.Body.String())
	}
	wrongCode := DispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{"code": "WRONG-CODE"}, approver)
	if wrongCode.Code != http.StatusForbidden || DecodeBody[ContractError](t, wrongCode).Code != "CODE_MISMATCH" {
		t.Fatalf("machine approve with another code = %d %s, want 403 CODE_MISMATCH", wrongCode.Code, wrongCode.Body.String())
	}
	approveResp := DispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{"code": code}, approver)
	approved := DecodeBody[struct {
		State        string  `json:"state"`
		CredentialID *string `json:"credential_id"`
	}](t, approveResp)
	if approveResp.Code != http.StatusOK || approved.State != "approved" || approved.CredentialID == nil || *approved.CredentialID == "" {
		t.Fatalf("approve the machine login = %d %s, want state=approved with a credential_id", approveResp.Code, approveResp.Body.String())
	}
	return *approved.CredentialID, machineKey
}

func (rig *ContractRig) StartMachineLogin(t *testing.T, key *ecdsa.PrivateKey, compact, looker string) (code, recordID string) {
	t.Helper()
	status, body := rig.DeviceAuthorize(t, key, compact)
	var created struct {
		UserCode string `json:"user_code"`
	}
	if err := json.Unmarshal(body, &created); status != http.StatusOK || err != nil || created.UserCode == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %s (%v), want a user code", status, body, err)
	}
	looked := rig.LookupMachineLogin(t, created.UserCode, looker)
	if looked.Kind != "launcher_credential" || looked.State != "pending" {
		t.Fatalf("machine-lookup = %+v, want a pending launcher_credential record", looked)
	}
	return created.UserCode, looked.RecordID
}

func (rig *ContractRig) DeviceAuthorize(t *testing.T, key *ecdsa.PrivateKey, compact string, scopes ...string) (int, []byte) {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) == 0 {
		scopes = []string{oauthwire.Scope}
	}
	form := url.Values{"client_id": {oauthwire.ClientID}, "scope": {strings.Join(scopes, " ")}, "request": {compact}, "dpop_jkt": {jkt}}
	response, err := http.Post(rig.BrokerURL+"/v1/oauth/device_authorization", "application/x-www-form-urlencoded", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("POST /v1/oauth/device_authorization: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body
}

func (rig *ContractRig) LookupMachineLogin(t *testing.T, code, looker string) ContractRecord {
	t.Helper()
	lookupResp := DispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/machine-lookup",
		map[string]any{"code": code}, looker)
	if lookupResp.Code != http.StatusOK {
		t.Fatalf("machine-lookup = %d: %s", lookupResp.Code, lookupResp.Body.String())
	}
	return DecodeBody[ContractRecord](t, lookupResp)
}

func (rig *ContractRig) EnrollWithLauncher(t *testing.T, machineKey *ecdsa.PrivateKey, credentialID, runtimeID string) (int, []byte, ContractSession) {
	t.Helper()
	key := ContractSigningKey(t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	p, err := proof.SignLauncher(machineKey, credentialID, http.MethodPost, rig.BrokerURL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	status, body := rig.BrokerReq(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p},
		map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	_ = json.Unmarshal(body, &enrolled)
	return status, body, ContractSession{EnrollmentID: enrolled.EnrollmentID, Key: key}
}

type contractMachineLogin struct {
	CredentialID string    `json:"credential_id"`
	Host         string    `json:"host"`
	Service      *string   `json:"service"`
	Subject      *string   `json:"subject"`
	ApprovedBy   string    `json:"approved_by"`
	IssuedAt     time.Time `json:"issued_at"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func (rig *ContractRig) MachineLoginsOf(t *testing.T, login string) []contractMachineLogin {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/machine-logins", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET machine logins as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return DecodeBody[struct {
		Credentials []contractMachineLogin `json:"credentials"`
	}](t, resp).Credentials
}

func (rig *ContractRig) TokenLogin(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	claims := rig.Issuer.Claims(ContractDaemonAccount, ContractTokenAudience)
	claims["iat"] = time.Now().Add(-5 * time.Second).Unix()
	claims["exp"] = time.Now().Add(time.Hour).Unix()
	key := ContractSigningKey(t)
	compact, err := record.Sign(key, rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: "launcher_credential", Identifier: "legion-daemon", Service: "legion-daemon"}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	status, body := rig.BrokerReq(t, http.MethodPost, "/v1/launcher-credentials/token", nil,
		map[string]any{"token": rig.Issuer.Mint(t, rig.IssuerKey, claims), "request": compact})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(body, &login); status != http.StatusOK || err != nil || login.CredentialID == "" {
		t.Fatalf("POST /v1/launcher-credentials/token = %d %s (%v), want a credential", status, body, err)
	}
	return login.CredentialID, key
}

type contractDismissal struct {
	RecordID    string    `json:"record_id"`
	DismissedBy string    `json:"dismissed_by"`
	DismissedAt time.Time `json:"dismissed_at"`
}

func (rig *ContractRig) InboxFor(t *testing.T, login string, want ...string) []contractPending {
	t.Helper()
	rows := rig.PendingFor(t, login)
	got := make([]string, len(rows))
	for i, row := range rows {
		got[i] = row.RecordID + "=" + row.State
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s's inbox = %v, want %v", login, got, want)
	}
	return rows
}

func (rig *ContractRig) Overdue(t *testing.T, requestID string) time.Time {
	t.Helper()
	var deadline time.Time
	if err := rig.BrokerStore.Pool.QueryRow(context.Background(), `update requests set pending_expires_at = now() - interval '1 hour'
		where id=$1 returning pending_expires_at`, requestID).Scan(&deadline); err != nil {
		t.Fatalf("move request %s past its deadline: %v", requestID, err)
	}
	return deadline
}

func (rig *ContractRig) ExpiredMachineLogin(t *testing.T, host, code string) (string, time.Time) {
	t.Helper()
	compact, err := record.Sign(ContractSigningKey(t), rig.BrokerURL,
		[]record.AuthorizationDetail{{Type: record.KindLauncherCredential, Identifier: host}}, "", ContractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	body := record.Body{
		Request:         compact,
		Approver:        ContractApprover,
		Enrollment:      record.Enrollment{Kind: "-", RuntimeID: "-"},
		LifetimeSeconds: new(3600),
		RulesVersion:    "rules-v1",
		ExpiresAt:       rig.Clock.Now().Add(-time.Hour).UTC().Truncate(time.Second),
		Code:            code,
	}
	if _, err := rig.BrokerStore.Pool.Exec(context.Background(), `insert into credential_requests (id, body, kind, approver, code, expires_at)
		values ($1,$2,'launcher_credential',$3,$4,$5)`, body.ID(), body.Canonical(), body.Approver, body.Code, body.ExpiresAt); err != nil {
		t.Fatalf("insert the expired machine login for %s: %v", host, err)
	}
	return body.ID(), body.ExpiresAt
}

func (rig *ContractRig) DismissThroughDispatch(t *testing.T, recordID, login string, body any) {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+recordID+"/dismiss", body, login)
	dismissal := DecodeBody[contractDismissal](t, resp)
	if resp.Code != http.StatusOK || dismissal.RecordID != recordID || dismissal.DismissedBy != login || dismissal.DismissedAt.IsZero() {
		t.Fatalf("dismiss %s as %s = %d %s, want 200 naming it, dismissed by %s, with its time", recordID, login, resp.Code, resp.Body.String(), login)
	}
}

func (rig *ContractRig) OpenBoxApprove(t *testing.T, machineAccount string) (store.ApproveRequest, string) {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&ContractSigningKey(t).PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := rig.BrokerStore.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	state, err := store.RecordPersonSignIn(t.Context(), tx, store.SignInTrade{
		Person: ContractApprover, Thumbprint: thumbprint, MachineAccount: machineAccount,
		Account:    store.IssuerSubject{Issuer: rig.Issuer.URL(), Subject: "box-owner"},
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
	return *state.Request, thumbprint
}
