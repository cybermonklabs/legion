//go:build testhooks

package apitest

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipherwire"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	ContractApprover = "sami@example.com"

	ContractOther         = "mallory@example.com"
	ContractDaemonAccount = "system:serviceaccount:legion-system:legion-daemon-contract"
)

// ContractRig is Dispatch in front of the secrets broker's fake, which holds what a test puts in it.
type ContractRig struct {
	Dispatch      http.Handler
	Broker        *cipherfake.Broker `json:"-"`
	BrokerURL     string
	DispatchStore *dispatchstore.Store `json:"-"`
}

func ContractSigningKey(t testing.TB) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func newContractRecordID() string {
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

// SecretRequest is a request for the secret name, for Broker.SetPending: it waits on approver until
// expiresAt and is decided on a page of the broker's.
func (rig *ContractRig) SecretRequest(approver, name string, expiresAt time.Time) cipherfake.PendingRow {
	id := newContractRecordID()
	return cipherfake.PendingRow{Approver: approver, PendingEntry: cipherwire.PendingEntry{
		RecordID: id, Kind: "agent_secret", Identifiers: []string{name}, RequestedAt: time.Now(), ExpiresAt: expiresAt,
		ApproveURL: rig.BrokerURL + "/approve/" + id,
	}}
}

func contractLogin(record cipherwire.RecordResponse) cipherfake.MachineLogin {
	record.RecordID, record.State, record.Approver, record.RequestedAt = newContractRecordID(), "pending", ContractApprover, time.Now()
	return cipherfake.MachineLogin{Code: rand.Text()[:4] + "-" + rand.Text()[:4], Record: record}
}

// ContractMachineLogin is host's login, which waits on ContractApprover until expiresAt: a machine's,
// or with scopes a Dispatch sign-in that asks for them.
func ContractMachineLogin(host string, expiresAt time.Time, scopes ...string) cipherfake.MachineLogin {
	record := cipherwire.RecordResponse{
		Kind: "launcher_credential", Identifiers: []string{host}, LifetimeSeconds: new(7 * 24 * 60 * 60), RulesVersion: "rules", ExpiresAt: expiresAt,
	}
	if len(scopes) > 0 {
		record.DispatchScopes = &scopes
	}
	return contractLogin(record)
}

// ContractBox is ContractApprover's sign-in from a box under machineAccount, for Broker.SetSignIns,
// and its request to approve as that person.
func ContractBox(machineAccount string) (cipherfake.SignInRow, cipherfake.MachineLogin) {
	signIn := cipherfake.SignInRow{Person: ContractApprover, PersonSignInResp: cipherwire.PersonSignInResp{
		SignInID: uuid.NewString(), Machine: machineAccount, Thumbprint: rand.Text(), CreatedAt: time.Now(), LastUsedAt: time.Now(),
	}}
	request := contractLogin(cipherwire.RecordResponse{
		Kind: cipherwire.KindPersonSignInApprove, Identifiers: []string{}, MachineAccount: &signIn.Machine, Thumbprint: &signIn.Thumbprint,
		RulesVersion: "rules", ExpiresAt: time.Now().Add(PastTheRun),
	})
	request.SignInID = signIn.SignInID
	return signIn, request
}

// PutLogins replaces the broker's logins, and its Inbox rows with those of the logins. A box's
// request is in no Inbox.
func (rig *ContractRig) PutLogins(logins ...cipherfake.MachineLogin) {
	var pending []cipherfake.PendingRow
	for _, login := range logins {
		record := login.Record
		if record.Kind == cipherwire.KindPersonSignInApprove {
			continue
		}
		pending = append(pending, cipherfake.PendingRow{Approver: record.Approver, PendingEntry: cipherwire.PendingEntry{
			RecordID: record.RecordID, Kind: record.Kind, Identifiers: record.Identifiers, RequestedAt: record.RequestedAt,
			ExpiresAt: record.ExpiresAt, DispatchScopes: record.DispatchScopes,
		}})
	}
	rig.Broker.SetMachineLogins(logins...)
	rig.Broker.SetPending(pending...)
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

type contractPending struct {
	RecordID    string    `json:"record_id"`
	Kind        string    `json:"kind"`
	Identifiers []string  `json:"identifiers"`
	ApproveURL  string    `json:"approve_url"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func contractItems[T any](t *testing.T, rig *ContractRig, list, login string) []T {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v2/"+list, nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET %s as %s = %d: %s", list, login, resp.Code, resp.Body.String())
	}
	return DecodeBody[struct {
		Items []T `json:"items"`
	}](t, resp).Items
}

// CredentialRequestStatePath is the address on /api/v2 that decides the credential request id.
func CredentialRequestStatePath(id string) string {
	return "/api/v2/credential-requests/" + id + "/state"
}

func (rig *ContractRig) PendingFor(t *testing.T, login string) []contractPending {
	t.Helper()
	return contractItems[contractPending](t, rig, "credential-requests", login)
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
	return contractItems[contractGrant](t, rig, "credential-grants", login)
}

func AsJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(data)
}

func (rig *ContractRig) ApproveMachineLogin(t *testing.T, login cipherfake.MachineLogin) (credentialID string) {
	t.Helper()
	approver, code := login.Record.Approver, login.Code
	statePath := CredentialRequestStatePath(rig.PendingMachineLogin(t, code, approver))
	noCode := DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "approved"}, approver)
	if noCode.Code != http.StatusBadRequest || DecodeBody[ContractError](t, noCode).Code != "CODE_REQUIRED" {
		t.Fatalf("machine approve without its code = %d %s, want 400 CODE_REQUIRED", noCode.Code, noCode.Body.String())
	}
	wrongCode := DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "approved", "code": "WRONG-CODE"}, approver)
	if wrongCode.Code != http.StatusForbidden || DecodeBody[ContractError](t, wrongCode).Code != "CODE_MISMATCH" {
		t.Fatalf("machine approve with another code = %d %s, want 403 CODE_MISMATCH", wrongCode.Code, wrongCode.Body.String())
	}
	approveResp := DispatchRequest(t, rig.Dispatch, http.MethodPut, statePath, map[string]any{"state": "approved", "code": code}, approver)
	approved := DecodeBody[struct {
		State   string `json:"state"`
		Decided struct {
			CredentialID string `json:"credential_id"`
		} `json:"decided"`
	}](t, approveResp)
	if approveResp.Code != http.StatusOK || approved.State != "approved" || approved.Decided.CredentialID == "" {
		t.Fatalf("approve the machine login = %d %s, want 200 approved with a credential_id", approveResp.Code, approveResp.Body.String())
	}
	return approved.Decided.CredentialID
}

// PendingMachineLogin is the record of the login that code names, which Dispatch must show looker
// pending.
func (rig *ContractRig) PendingMachineLogin(t *testing.T, code, looker string) (recordID string) {
	t.Helper()
	looked := rig.LookupMachineLogin(t, code, looker)
	if looked.Kind != "launcher_credential" || looked.State != "pending" {
		t.Fatalf("machine login lookup = %+v, want a pending launcher_credential record", looked)
	}
	return looked.RecordID
}

func (rig *ContractRig) LookupMachineLogin(t *testing.T, code, looker string) ContractRecord {
	t.Helper()
	lookupResp := DispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v2/machine-login-lookups",
		map[string]any{"code": code}, looker)
	if lookupResp.Code != http.StatusOK {
		t.Fatalf("machine login lookup = %d: %s", lookupResp.Code, lookupResp.Body.String())
	}
	return DecodeBody[ContractRecord](t, lookupResp)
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
	return contractItems[contractMachineLogin](t, rig, "machine-logins", login)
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

func (rig *ContractRig) DismissThroughDispatch(t *testing.T, recordID, login string, body any) {
	t.Helper()
	resp := DispatchRequest(t, rig.Dispatch, http.MethodPut, CredentialRequestStatePath(recordID), body, login)
	dismissal := DecodeBody[contractDismissal](t, resp)
	if resp.Code != http.StatusOK || dismissal.RecordID != recordID || dismissal.DismissedBy != login || dismissal.DismissedAt.IsZero() {
		t.Fatalf("dismiss %s as %s = %d %s, want 200 naming it, dismissed by %s, with its time", recordID, login, resp.Code, resp.Body.String(), login)
	}
}
