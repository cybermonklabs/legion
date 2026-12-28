// contract_test.go is the contract layer (built because every fake had been built from the
// client's assumption): it runs the real broker handlers and services on
// BROKER_TEST_DATABASE_URL (ciphertest.NewContractBroker)
// behind an httptest.Server, wires Dispatch's own routes to relay to it, and drives every UI
// action through DISPATCH's routes as a signed-in human — proving the proxy round-trips a real
// broker, which lists each person's pending requests and the expired ones nobody has dismissed,
// decides a machine login, a dismissal and a revoke by the login Dispatch names, and refuses
// every decision of a secret request with the page where a person signed in to the broker
// decides it. A test needing a secret request decided decides it on
// that page, signed in to the broker (ContractBroker.Approve), as a person does. Skips without
// BROKER_TEST_DATABASE_URL (via the contract broker) or DISPATCH_TEST_DATABASE_URL (via
// storetest.Open, already required by every other test in this package).
package api

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	contractApprover = "sami@example.com"

	contractOther           = "mallory@example.com"
	contractDispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	contractDaemonAccount   = "system:serviceaccount:legion-system:legion-daemon-contract"
	contractTokenAudience   = "agent-secrets"
)

type contractRig struct {
	Dispatch      http.Handler
	BrokerURL     string
	broker        *ciphertest.ContractBroker
	dispatchStore *dispatchstore.Store
	dispatchToken string
}

func newContractRig(t *testing.T, introspection ...*ciphertokentest.StubBroker) *contractRig {
	t.Helper()
	broker := ciphertest.NewContractBroker(t, ciphertest.ContractConfig{
		Approver: contractApprover, DispatchAccount: contractDispatchAccount, DaemonAccount: contractDaemonAccount,
		TokenAudience: contractTokenAudience, Lease: pastTheRun, DispatchSignIn: len(introspection) != 0,
	})

	dispatchDB := storetest.Open(t)
	documentService := docs.New(docs.Deps{
		Store: dispatchDB, Events: events.NewBroker(), Origins: testOrigins, Clock: clocktest.Held(),
	})
	testcleanup.Add(t, func() {
		if err := docstest.Shutdown(t, context.Background(), documentService); err != nil {
			t.Errorf("shutdown document service: %v", err)
		}
	})
	seedPeople(t, dispatchDB, contractApprover, contractOther)
	input := DepsInput{
		Store: dispatchDB, Identity: headerIdentity(dispatchDB),
		ServerURL: "https://dispatch.example", Docs: documentService, Events: events.NewBroker(),
		AgentSecretsURL: broker.URL, AgentSecretsTokenFile: accountTokenFile(t, broker.DispatchToken),
	}
	if len(introspection) != 0 {
		input.BrokerTokens = stubBrokerTokens(t, introspection[0])(dispatchDB)
	}
	deps, err := NewDeps(input)
	if err != nil {
		t.Fatalf("new dispatch API dependencies: %v", err)
	}
	brokerClient := deps.AgentSecrets.HTTP
	brokerClient.Transport = oidc.NewArmedTransport(brokerClient.Transport, testwait.BoundArm(t), brokerClient.Timeout)
	brokerClient.Timeout = 0
	dispatchMux := http.NewServeMux()
	served := register(dispatchMux, t.Context(), deps)
	testcleanup.Add(t, func() { waitBackgroundOf(t, served) })

	return &contractRig{
		Dispatch: dispatchMux, BrokerURL: broker.URL, broker: broker,
		dispatchStore: dispatchDB, dispatchToken: broker.DispatchToken,
	}
}

func contractSigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func (rig *contractRig) brokerReq(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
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

type contractSession struct {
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

func (rig *contractRig) newSession(t *testing.T, operator string) contractSession {
	t.Helper()
	enrollmentID, key := rig.broker.NewSessionEnrollment(t, operator)
	return contractSession{EnrollmentID: enrollmentID, Key: key}
}

func (rig *contractRig) request(t *testing.T, session contractSession, reason string, names ...string) contractRequested {
	t.Helper()
	details := make([]ciphertest.AuthorizationDetail, len(names))
	for i, name := range names {
		details[i] = ciphertest.AuthorizationDetail{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}
	}
	compact, err := ciphertest.SignRequest(session.Key, rig.BrokerURL, details, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	p, err := ciphertest.SignProof(session.Key, session.EnrollmentID, http.MethodPost, rig.BrokerURL+"/v1/requests", time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignProof: %v", err)
	}
	status, body := rig.brokerReq(t, http.MethodPost, "/v1/requests", map[string]string{"Proof": p},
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

func (rig *contractRig) createPendingAgentSecretRecord(t *testing.T, reason string, names ...string) contractSession {
	t.Helper()
	session := rig.newSession(t, contractApprover)
	created := rig.request(t, session, reason, names...)
	if created.State != "pending" || created.RecordID == nil {
		t.Fatalf("create-request = %+v, want pending with a record", created)
	}
	session.RequestID, session.RecordID = created.RequestID, *created.RecordID
	return session
}

func (rig *contractRig) approveOnBrokerPage(t *testing.T, login, recordID string) {
	t.Helper()
	rig.broker.Approve(t, login, recordID)
}

func (rig *contractRig) approveOnBrokerPageRefused(t *testing.T, login, recordID, code string) {
	t.Helper()
	rig.broker.ApproveRefused(t, login, recordID, code)
}

func (rig *contractRig) grantOf(t *testing.T, session contractSession, requestID string) string {
	t.Helper()
	path := "/v1/requests/" + requestID
	p, err := ciphertest.SignProof(session.Key, session.EnrollmentID, http.MethodGet, rig.BrokerURL+path, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignProof: %v", err)
	}
	status, body := rig.brokerReq(t, http.MethodGet, path, map[string]string{"Proof": p}, nil)
	var read contractRequested
	if err := json.Unmarshal(body, &read); status != http.StatusOK || err != nil || read.State != "granted" || read.GrantID == nil {
		t.Fatalf("GET %s = %d %s (%v), want a granted request with a grant_id", path, status, body, err)
	}
	return *read.GrantID
}

func (rig *contractRig) values(t *testing.T, pending contractSession, grantID string) (int, map[string]string) {
	t.Helper()
	path := "/v1/grants/" + grantID + "/values"
	p, err := ciphertest.SignProof(pending.Key, pending.EnrollmentID, http.MethodPost, rig.BrokerURL+path, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignProof: %v", err)
	}
	status, body := rig.brokerReq(t, http.MethodPost, path, map[string]string{"Proof": p}, nil)
	var released struct {
		Values map[string]string `json:"values"`
	}
	_ = json.Unmarshal(body, &released)
	return status, released.Values
}

type contractRecord struct {
	RecordID string `json:"record_id"`
	Kind     string `json:"kind"`
	State    string `json:"state"`
}

type contractError struct {
	Code       string `json:"code"`
	ApproveURL string `json:"approve_url"`
}

func (rig *contractRig) decisionEvents(t *testing.T, recordID string) int {
	t.Helper()
	return rig.broker.DecisionEvents(t, recordID)
}

// TestContractDispatchDecidesNoSecretRequest: Dispatch's approve and deny of a pending secret
// request, by its approver or anyone else and whatever the browser's body names, each relay the
// broker's 403 DECIDE_ON_BROKER_PAGE carrying the record's page on the broker, and decide nothing:
// the record stays pending in its approver's inbox. Approved on that page by its approver, signed
// in to the broker, the request releases its value, and Dispatch's approve still decides nothing.
func TestContractDispatchDecidesNoSecretRequest(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	pending := rig.createPendingAgentSecretRecord(t, "need it for the demo", "DEEL_API_KEY")
	page := rig.BrokerURL + "/approve/" + pending.RecordID
	refused := func(action, login string, body any) {
		t.Helper()
		resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+pending.RecordID+"/"+action, body, login)
		if refusal := decodeBody[contractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != page {
			t.Fatalf("%s as %s = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", action, login, resp.Code, resp.Body.String(), page)
		}
	}
	for _, action := range []string{"approve", "deny"} {
		for _, login := range []string{contractApprover, contractOther} {
			refused(action, login, map[string]any{"approver": contractApprover, "code": "ABCD-1234"})
		}
	}
	if n := rig.decisionEvents(t, pending.RecordID); n != 0 {
		t.Fatalf("the record has %d decisions after Dispatch's approves and denies, want none", n)
	}
	if rows := rig.pendingFor(t, contractApprover); len(rows) != 1 || rows[0].RecordID != pending.RecordID {
		t.Fatalf("%s's inbox = %+v, want the record %s still pending", contractApprover, rows, pending.RecordID)
	}

	rig.approveOnBrokerPage(t, contractApprover, pending.RecordID)
	if decidedBy, err := rig.broker.ApprovedBy(pending.RecordID); err != nil || decidedBy != contractApprover {
		t.Fatalf("approved event login = %q (%v), want %s", decidedBy, err, contractApprover)
	}
	if status, released := rig.values(t, pending, rig.grantOf(t, pending, pending.RequestID)); status != http.StatusOK || released["DEEL_API_KEY"] != "deel-v1" {
		t.Fatalf("values = %d %v, want DEEL_API_KEY=deel-v1", status, released)
	}
	refused("approve", contractApprover, map[string]any{})
}

// TestContractMachineLoginDeniedThroughDispatch: a person denies their machine's login through
// Dispatch with its code, as they approve one: another code is refused CODE_MISMATCH and leaves it
// pending, its own code denies it, and a later approve is the broker's 409 RECORD_TERMINAL.
func TestContractMachineLoginDeniedThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	machineKey := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(machineKey, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: "launcher_credential", Identifier: "contract-test-host"}}, "", contractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	code, recordID := rig.startMachineLogin(t, machineKey, compact, contractApprover)
	denyPath := "/api/v1/credential-requests/" + recordID + "/deny"
	wrong := dispatchRequest(t, rig.Dispatch, http.MethodPost, denyPath, map[string]any{"code": "WRONG-CODE"}, contractApprover)
	if wrong.Code != http.StatusForbidden || decodeBody[contractError](t, wrong).Code != "CODE_MISMATCH" {
		t.Fatalf("deny with another code = %d %s, want 403 CODE_MISMATCH", wrong.Code, wrong.Body.String())
	}
	if looked := rig.lookupMachineLogin(t, code, contractApprover); looked.State != "pending" {
		t.Fatalf("the login after the refused deny = %+v, want pending", looked)
	}
	denied := dispatchRequest(t, rig.Dispatch, http.MethodPost, denyPath, map[string]any{"code": code}, contractApprover)
	if denied.Code != http.StatusOK || decodeBody[contractRecord](t, denied).State != "denied" {
		t.Fatalf("deny with its code = %d %s, want 200 denied", denied.Code, denied.Body.String())
	}
	again := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+recordID+"/approve", map[string]any{"code": code}, contractApprover)
	if again.Code != http.StatusConflict || decodeBody[contractError](t, again).Code != "RECORD_TERMINAL" {
		t.Fatalf("approve after the denial = %d %s, want 409 RECORD_TERMINAL", again.Code, again.Body.String())
	}
}

// TestContractGrantsListAndRevokeByApproverThroughDispatch approves a request on the broker's page
// to mint a grant, lists it through Dispatch's own grants route, then revokes it as the signed-in
// approver — refused for another login — the human path that ends a grant, distinct from a session
// ending its own.
func TestContractGrantsListAndRevokeByApproverThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	pending := rig.createPendingAgentSecretRecord(t, "checking a grant lists and its approver revokes it", "DEEL_API_KEY")
	rig.approveOnBrokerPage(t, contractApprover, pending.RecordID)
	grantID := rig.grantOf(t, pending, pending.RequestID)

	listed := rig.grantsOf(t, contractApprover)
	if len(listed) != 1 || listed[0].GrantID != grantID || listed[0].Granted != "approval" || listed[0].Approver == nil || *listed[0].Approver != contractApprover {
		t.Fatalf("grants list = %s, want the grant %s approved by %s", asJSON(t, listed), grantID, contractApprover)
	}

	revokePath := "/api/v1/credential-grants/" + grantID + "/revoke"
	otherResp := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{}, contractOther)
	if otherResp.Code != http.StatusForbidden || decodeBody[contractError](t, otherResp).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", contractOther, otherResp.Code, otherResp.Body.String())
	}
	revokeResp := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{}, contractApprover)
	if revokeResp.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", revokeResp.Code, revokeResp.Body.String())
	}

	if listed := rig.grantsOf(t, contractApprover); len(listed) != 0 {
		t.Fatalf("grants after the revoke = %s, want none", asJSON(t, listed))
	}
}

type contractPending struct {
	RecordID    string    `json:"record_id"`
	Kind        string    `json:"kind"`
	Identifiers []string  `json:"identifiers"`
	ApproveURL  string    `json:"approve_url"`
	State       string    `json:"state"`
	ExpiresAt   time.Time `json:"expires_at"`
}

func (rig *contractRig) pendingFor(t *testing.T, login string) []contractPending {
	t.Helper()
	resp := dispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET pending as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Pending []contractPending `json:"pending"`
	}](t, resp).Pending
}

// TestContractASharedSecretsRequestIsInItsOperatorsInboxAndAnyoneApprovesIt drives a request
// whose approver is anyone (a shared human-tier secret): through Dispatch it is in the credential
// inbox of its session's operator, the person responsible for the agent that asked, and not in the
// second signed-in person's; that second person, who neither owns nor operates anything, still
// approves it on the broker's page, the broker records that person's email as the deciding login,
// the session gets the value, and the request leaves the inbox.
func TestContractASharedSecretsRequestIsInItsOperatorsInboxAndAnyoneApprovesIt(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	pending := rig.createPendingAgentSecretRecord(t, "deploy the preview", "SHARED_KEY")

	rows := rig.pendingFor(t, contractApprover)
	if len(rows) != 1 || rows[0].RecordID != pending.RecordID || rows[0].Kind != "agent_secret" || len(rows[0].Identifiers) != 1 || rows[0].Identifiers[0] != "SHARED_KEY" {
		t.Fatalf("%s's inbox = %+v, want the SHARED_KEY request %s", contractApprover, rows, pending.RecordID)
	}
	if rows := rig.pendingFor(t, contractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want empty: the request is its session's operator's to be asked", contractOther, rows)
	}

	rig.approveOnBrokerPage(t, contractOther, pending.RecordID)
	if decidedBy, err := rig.broker.ApprovedBy(pending.RecordID); err != nil || decidedBy != contractOther {
		t.Fatalf("approved event login = %q (%v), want %s", decidedBy, err, contractOther)
	}
	if status, released := rig.values(t, pending, rig.grantOf(t, pending, pending.RequestID)); status != http.StatusOK || released["SHARED_KEY"] != "shared-v1" {
		t.Fatalf("values = %d %v, want SHARED_KEY=shared-v1", status, released)
	}
	for _, login := range []string{contractApprover, contractOther} {
		if rows := rig.pendingFor(t, login); len(rows) != 0 {
			t.Fatalf("%s's inbox after the approval = %+v, want empty", login, rows)
		}
	}
}

type contractGrant struct {
	GrantID  string   `json:"grant_id"`
	Granted  string   `json:"granted"`
	RecordID *string  `json:"record_id"`
	Approver *string  `json:"approver"`
	Names    []string `json:"names"`
}

func (rig *contractRig) grantsOf(t *testing.T, login string) []contractGrant {
	t.Helper()
	resp := dispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/credential-grants?approver=me", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET grants as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Grants []contractGrant `json:"grants"`
	}](t, resp).Grants
}

func asJSON(t *testing.T, v any) string {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal %T: %v", v, err)
	}
	return string(data)
}

// TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner drives an automatic grant through
// Dispatch's Live grants: the person whose session holds it sees it listed as automatic, with no
// approver and no record, and nobody else does; another person cannot revoke it and its operator
// can, through the same route as an approved grant; after that, the same session's next request for
// the secret is an approval request to its owner, while another of the person's sessions still
// gets it at once.
func TestContractAnAutomaticGrantIsListedRevokedAndThenAsksItsOwner(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	session := rig.newSession(t, contractApprover)
	auto := rig.request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil || auto.RecordID != nil {
		t.Fatalf("request = %s, want an automatic grant", asJSON(t, auto))
	}
	grantID := *auto.GrantID

	listed := rig.grantsOf(t, contractApprover)
	if len(listed) != 1 || listed[0].GrantID != grantID || listed[0].Granted != "automatic" || listed[0].Approver != nil || listed[0].RecordID != nil ||
		len(listed[0].Names) != 1 || listed[0].Names[0] != "AUTO_TOKEN" {
		t.Fatalf("%s's grants = %s, want the AUTO_TOKEN grant %s listed as automatic", contractApprover, asJSON(t, listed), grantID)
	}
	if others := rig.grantsOf(t, contractOther); len(others) != 0 {
		t.Fatalf("%s's grants = %s, want none", contractOther, asJSON(t, others))
	}

	revokePath := "/api/v1/credential-grants/" + grantID + "/revoke"
	otherRevoke := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{}, contractOther)
	if otherRevoke.Code != http.StatusForbidden || decodeBody[contractError](t, otherRevoke).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", contractOther, otherRevoke.Code, otherRevoke.Body.String())
	}
	if resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{}, contractApprover); resp.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", resp.Code, resp.Body.String())
	}
	if status, _ := rig.values(t, session, grantID); status != http.StatusForbidden {
		t.Fatalf("values after the revoke = %d, want 403", status)
	}
	if listed := rig.grantsOf(t, contractApprover); len(listed) != 0 {
		t.Fatalf("grants after the revoke = %s, want none", asJSON(t, listed))
	}

	again := rig.request(t, session, "need it again", "AUTO_TOKEN")
	if again.State != "pending" || again.RecordID == nil || again.GrantID != nil {
		t.Fatalf("the same session's next request = %s, want an approval request", asJSON(t, again))
	}
	if rows := rig.pendingFor(t, contractApprover); len(rows) != 1 || rows[0].RecordID != *again.RecordID {
		t.Fatalf("the owner's inbox = %+v, want the request %s", rows, *again.RecordID)
	}
	if rows := rig.pendingFor(t, contractOther); len(rows) != 0 {
		t.Fatalf("%s's inbox = %+v, want none: the request waits on its owner alone", contractOther, rows)
	}

	elsewhere := rig.request(t, rig.newSession(t, contractApprover), "", "AUTO_TOKEN")
	if elsewhere.State != "granted" || elsewhere.GrantID == nil {
		t.Fatalf("another session's request = %s, want an automatic grant", asJSON(t, elsewhere))
	}
}

func (rig *contractRig) approveMachineLogin(t *testing.T, approver, host string) (string, *ecdsa.PrivateKey) {
	t.Helper()
	machineKey := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(machineKey, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: "launcher_credential", Identifier: host}}, "", approver, nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	code, recordID := rig.startMachineLogin(t, machineKey, compact, approver)
	approvePath := "/api/v1/credential-requests/" + recordID + "/approve"
	noCode := dispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{}, approver)
	if noCode.Code != http.StatusBadRequest || decodeBody[contractError](t, noCode).Code != "CODE_REQUIRED" {
		t.Fatalf("machine approve without its code = %d %s, want 400 CODE_REQUIRED", noCode.Code, noCode.Body.String())
	}
	wrongCode := dispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{"code": "WRONG-CODE"}, approver)
	if wrongCode.Code != http.StatusForbidden || decodeBody[contractError](t, wrongCode).Code != "CODE_MISMATCH" {
		t.Fatalf("machine approve with another code = %d %s, want 403 CODE_MISMATCH", wrongCode.Code, wrongCode.Body.String())
	}
	approveResp := dispatchRequest(t, rig.Dispatch, http.MethodPost, approvePath, map[string]any{"code": code}, approver)
	approved := decodeBody[struct {
		State        string  `json:"state"`
		CredentialID *string `json:"credential_id"`
	}](t, approveResp)
	if approveResp.Code != http.StatusOK || approved.State != "approved" || approved.CredentialID == nil || *approved.CredentialID == "" {
		t.Fatalf("approve the machine login = %d %s, want state=approved with a credential_id", approveResp.Code, approveResp.Body.String())
	}
	return *approved.CredentialID, machineKey
}

func (rig *contractRig) startMachineLogin(t *testing.T, key *ecdsa.PrivateKey, compact, looker string) (code, recordID string) {
	t.Helper()
	status, body := rig.deviceAuthorize(t, key, compact)
	var created struct {
		UserCode string `json:"user_code"`
	}
	if err := json.Unmarshal(body, &created); status != http.StatusOK || err != nil || created.UserCode == "" {
		t.Fatalf("POST /v1/oauth/device_authorization = %d %s (%v), want a user code", status, body, err)
	}
	looked := rig.lookupMachineLogin(t, created.UserCode, looker)
	if looked.Kind != "launcher_credential" || looked.State != "pending" {
		t.Fatalf("machine-lookup = %+v, want a pending launcher_credential record", looked)
	}
	return created.UserCode, looked.RecordID
}

func (rig *contractRig) deviceAuthorize(t *testing.T, key *ecdsa.PrivateKey, compact string, scopes ...string) (int, []byte) {
	t.Helper()
	jkt, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if len(scopes) == 0 {
		scopes = []string{cipheroauth.Scope}
	}
	form := url.Values{"client_id": {cipheroauth.ClientID}, "scope": {strings.Join(scopes, " ")}, "request": {compact}, "dpop_jkt": {jkt}}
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

func (rig *contractRig) lookupMachineLogin(t *testing.T, code, looker string) contractRecord {
	t.Helper()
	lookupResp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/machine-lookup",
		map[string]any{"code": code}, looker)
	if lookupResp.Code != http.StatusOK {
		t.Fatalf("machine-lookup = %d: %s", lookupResp.Code, lookupResp.Body.String())
	}
	return decodeBody[contractRecord](t, lookupResp)
}

func (rig *contractRig) enrollWithLauncher(t *testing.T, machineKey *ecdsa.PrivateKey, credentialID, runtimeID string) (int, []byte, contractSession) {
	t.Helper()
	key := contractSigningKey(t)
	thumbprint, err := ciphertest.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	p, err := ciphertest.SignLauncherProof(machineKey, credentialID, http.MethodPost, rig.BrokerURL+"/v1/enrollments", time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignLauncherProof: %v", err)
	}
	status, body := rig.brokerReq(t, http.MethodPost, "/v1/enrollments", map[string]string{"Proof": p},
		map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	_ = json.Unmarshal(body, &enrolled)
	return status, body, contractSession{EnrollmentID: enrolled.EnrollmentID, Key: key}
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

func (rig *contractRig) machineLoginsOf(t *testing.T, login string) []contractMachineLogin {
	t.Helper()
	resp := dispatchRequest(t, rig.Dispatch, http.MethodGet, "/api/v1/machine-logins", nil, login)
	if resp.Code != http.StatusOK {
		t.Fatalf("GET machine logins as %s = %d: %s", login, resp.Code, resp.Body.String())
	}
	return decodeBody[struct {
		Credentials []contractMachineLogin `json:"credentials"`
	}](t, resp).Credentials
}

// TestContractAPersonRevokesTheirMachineLoginThroughDispatch drives the machine-login page's
// routes against the real broker: the person who approved their machine's login sees it listed,
// and nobody else does; another person's revoke is refused whatever their browser's body names;
// the person's own revoke ends it, and with it the session the machine enrolled, whose grant then
// releases nothing and whose machine enrolls no one more.
func TestContractAPersonRevokesTheirMachineLoginThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	credentialID, machineKey := rig.approveMachineLogin(t, contractApprover, "contract-test-host")
	status, body, session := rig.enrollWithLauncher(t, machineKey, credentialID, "box-"+t.Name())
	if status != http.StatusCreated {
		t.Fatalf("enroll under the machine login = %d: %s", status, body)
	}
	auto := rig.request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil {
		t.Fatalf("request = %+v, want an automatic grant", auto)
	}

	if logins := rig.machineLoginsOf(t, contractApprover); len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Host != "contract-test-host" || logins[0].Service != nil {
		t.Fatalf("%s's machine logins = %+v, want the one approved for contract-test-host, no service", contractApprover, logins)
	}
	if logins := rig.machineLoginsOf(t, contractOther); len(logins) != 0 {
		t.Fatalf("%s's machine logins = %+v, want none", contractOther, logins)
	}

	revokePath := "/api/v1/machine-logins/" + credentialID + "/revoke"
	resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{"approver": contractApprover}, contractOther)
	if resp.Code != http.StatusForbidden || decodeBody[contractError](t, resp).Code != "NOT_APPROVER" {
		t.Fatalf("revoke as %s = %d %s, want 403 NOT_APPROVER", contractOther, resp.Code, resp.Body.String())
	}
	if status, released := rig.values(t, session, *auto.GrantID); status != http.StatusOK || released["AUTO_TOKEN"] != "auto-v1" {
		t.Fatalf("values after the refused revoke = %d %v, want AUTO_TOKEN released", status, released)
	}

	resp = dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{}, contractApprover)
	if resp.Code != http.StatusOK || decodeBody[struct {
		State string `json:"state"`
	}](t, resp).State != "revoked" {
		t.Fatalf("revoke as %s = %d %s, want 200 revoked", contractApprover, resp.Code, resp.Body.String())
	}
	if status, _ := rig.values(t, session, *auto.GrantID); status != http.StatusUnauthorized {
		t.Fatalf("values after the revoke = %d, want 401: the session ended", status)
	}
	if status, body, _ := rig.enrollWithLauncher(t, machineKey, credentialID, "box-after-"+t.Name()); status != http.StatusUnauthorized || !strings.Contains(string(body), "LAUNCHER_INVALID") {
		t.Fatalf("enroll after the revoke = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	if logins := rig.machineLoginsOf(t, contractApprover); len(logins) != 0 {
		t.Fatalf("%s's machine logins after the revoke = %+v, want none", contractApprover, logins)
	}
}

func (rig *contractRig) tokenLogin(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	key := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(key, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: "launcher_credential", Identifier: "legion-daemon", Service: "legion-daemon"}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	status, body := rig.brokerReq(t, http.MethodPost, "/v1/launcher-credentials/token", nil,
		map[string]any{"token": rig.broker.MintAccountToken(t, contractDaemonAccount), "request": compact})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	if err := json.Unmarshal(body, &login); status != http.StatusOK || err != nil || login.CredentialID == "" {
		t.Fatalf("POST /v1/launcher-credentials/token = %d %s (%v), want a credential", status, body, err)
	}
	return login.CredentialID, key
}

// TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch: the Legion daemon's
// token login, which no person approves and which has no operator, is listed through Dispatch for
// every signed-in person, naming its service and its ServiceAccount and no approver, and its
// launcher authenticates; another person's revoke, whoever their browser's body names, ends it,
// after which its launcher proofs authenticate nothing; and a device-code login naming the
// service, which an older daemon would open, is refused SERVICE_LOGS_IN_WITH_TOKEN with nothing
// for Dispatch to show.
func TestContractAServicesTokenLoginIsListedAndRevokedByAnyoneThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	credentialID, machineKey := rig.tokenLogin(t)

	for _, person := range []string{contractOther, contractApprover} {
		logins := rig.machineLoginsOf(t, person)
		if len(logins) != 1 || logins[0].CredentialID != credentialID || logins[0].Host != "legion-system/legion-daemon-contract" ||
			logins[0].Service == nil || *logins[0].Service != "legion-daemon" || logins[0].ApprovedBy != "" ||
			logins[0].Subject == nil || *logins[0].Subject != contractDaemonAccount {
			t.Fatalf("%s's machine logins = %s, want legion-daemon's token login for %s, approved by no one", person, asJSON(t, logins), contractDaemonAccount)
		}
	}
	if status, body, _ := rig.enrollWithLauncher(t, machineKey, credentialID, "box-"+t.Name()); status != http.StatusForbidden || !strings.Contains(string(body), "OPERATOR_MISMATCH") {
		t.Fatalf("enroll under the token login = %d %s, want 403 OPERATOR_MISMATCH from a launcher that authenticates", status, body)
	}

	revokePath := "/api/v1/machine-logins/" + credentialID + "/revoke"
	resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, revokePath, map[string]any{"approver": contractOther}, contractApprover)
	if resp.Code != http.StatusOK {
		t.Fatalf("revoke as %s = %d %s, want 200", contractApprover, resp.Code, resp.Body.String())
	}
	if status, body, _ := rig.enrollWithLauncher(t, machineKey, credentialID, "box-after-"+t.Name()); status != http.StatusUnauthorized || !strings.Contains(string(body), "LAUNCHER_INVALID") {
		t.Fatalf("enroll after the revoke = %d %s, want 401 LAUNCHER_INVALID", status, body)
	}
	for _, person := range []string{contractOther, contractApprover} {
		if logins := rig.machineLoginsOf(t, person); len(logins) != 0 {
			t.Fatalf("%s's machine logins after the revoke = %s, want none", person, asJSON(t, logins))
		}
	}

	daemonKey := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(daemonKey, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: "launcher_credential", Identifier: "cluster.example", Service: "legion-daemon"}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	status, body := rig.deviceAuthorize(t, daemonKey, compact)
	if status != http.StatusBadRequest || !strings.Contains(string(body), "SERVICE_LOGS_IN_WITH_TOKEN") {
		t.Fatalf("a service's device-code login = %d %s, want 400 SERVICE_LOGS_IN_WITH_TOKEN", status, body)
	}
}

// TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch: a person's own machine
// login is refused NOT_APPROVER to every other signed-in person, and stays pending for the person
// it names.
func TestContractAPersonsMachineLoginIsTheirsAloneToApproveThroughDispatch(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	machineKey := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(machineKey, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: "launcher_credential", Identifier: "contract-test-host"}}, "", contractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	code, recordID := rig.startMachineLogin(t, machineKey, compact, contractOther)
	resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+recordID+"/approve", map[string]any{"code": code}, contractOther)
	if resp.Code != http.StatusForbidden || decodeBody[contractError](t, resp).Code != "NOT_APPROVER" {
		t.Fatalf("approve %s's machine login as %s = %d %s, want 403 NOT_APPROVER", contractApprover, contractOther, resp.Code, resp.Body.String())
	}
	if looked := rig.lookupMachineLogin(t, code, contractApprover); looked.State != "pending" {
		t.Fatalf("the login after the refused approval = %+v, want pending", looked)
	}
}

// TestContractAnyoneApprovalCannotReleaseAPersonsWithheldSecret drives a request that was pending
// when its session's operator withheld one of its names: the session's {AUTO_TOKEN, SHARED_KEY}
// request waits on anyone and is in its operator's Inbox through Dispatch, the operator revokes
// the session's automatic AUTO_TOKEN grant from Live grants through Dispatch, and a second
// person, who owns nothing, approving it on the broker's page decides nothing; the operator,
// AUTO_TOKEN's owner, approves it there and the session reads AUTO_TOKEN on that approval.
func TestContractAnyoneApprovalCannotReleaseAPersonsWithheldSecret(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	session := rig.newSession(t, contractApprover)
	auto := rig.request(t, session, "", "AUTO_TOKEN")
	if auto.State != "granted" || auto.GrantID == nil {
		t.Fatalf("request = %s, want an automatic grant", asJSON(t, auto))
	}
	mixed := rig.request(t, session, "deploy", "AUTO_TOKEN", "SHARED_KEY")
	if mixed.State != "pending" || mixed.RecordID == nil {
		t.Fatalf("mixed request = %s, want pending", asJSON(t, mixed))
	}
	if rows := rig.pendingFor(t, contractApprover); len(rows) != 1 || rows[0].RecordID != *mixed.RecordID {
		t.Fatalf("%s's inbox = %+v, want the mixed request", contractApprover, rows)
	}
	if resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-grants/"+*auto.GrantID+"/revoke", map[string]any{}, contractApprover); resp.Code != http.StatusOK {
		t.Fatalf("revoke = %d: %s", resp.Code, resp.Body.String())
	}
	rig.approveOnBrokerPageRefused(t, contractOther, *mixed.RecordID, "policy")
	if n := rig.decisionEvents(t, *mixed.RecordID); n != 0 {
		t.Fatalf("the request has %d decisions after %s approved it once %s withheld AUTO_TOKEN, want none", n, contractOther, contractApprover)
	}
	rig.approveOnBrokerPage(t, contractApprover, *mixed.RecordID)
	if status, released := rig.values(t, session, rig.grantOf(t, session, mixed.RequestID)); status != http.StatusOK || released["AUTO_TOKEN"] == "" {
		t.Fatalf("values of the owner's approval = %d %v, want AUTO_TOKEN released", status, released)
	}
}

type contractDismissal struct {
	RecordID    string    `json:"record_id"`
	DismissedBy string    `json:"dismissed_by"`
	DismissedAt time.Time `json:"dismissed_at"`
}

func (rig *contractRig) inboxFor(t *testing.T, login string, want ...string) []contractPending {
	t.Helper()
	rows := rig.pendingFor(t, login)
	got := make([]string, len(rows))
	for i, row := range rows {
		got[i] = row.RecordID + "=" + row.State
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s's inbox = %v, want %v", login, got, want)
	}
	return rows
}

func (rig *contractRig) overdue(t *testing.T, requestID string) time.Time {
	t.Helper()
	return rig.broker.Overdue(t, requestID)
}

func (rig *contractRig) expiredMachineLogin(t *testing.T, host, code string) (string, time.Time) {
	t.Helper()
	return rig.broker.ExpiredMachineLogin(t, host, code)
}

func (rig *contractRig) dismissThroughDispatch(t *testing.T, recordID, login string, body any) {
	t.Helper()
	resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+recordID+"/dismiss", body, login)
	dismissal := decodeBody[contractDismissal](t, resp)
	if resp.Code != http.StatusOK || dismissal.RecordID != recordID || dismissal.DismissedBy != login || dismissal.DismissedAt.IsZero() {
		t.Fatalf("dismiss %s as %s = %d %s, want 200 naming it, dismissed by %s, with its time", recordID, login, resp.Code, resp.Body.String(), login)
	}
}

// TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed is check
// c-expired-request-listed's sequence for a secret request, through Dispatch's own routes and the
// real broker. Two requests wait on one approver, both sessions live, and one is moved past its
// deadline with no sweep run: the approver's inbox holds both, the live one pending and first with
// the deadline the broker's clock stamped, the overdue one expired with its deadline. Dispatch's
// approve and deny of the overdue one are still the broker's 403 DECIDE_ON_BROKER_PAGE. After the
// broker's sweep ends the overdue request the inbox still holds both, as they were, and a sweep
// just before the live request's deadline ends nothing. Another person's dismissal is refused
// whatever their browser's body names; the approver's dismissal answers 200, and the inbox then
// holds the live request alone.
func TestContractExpiredSecretRequestStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	late := rig.createPendingAgentSecretRecord(t, "needed before its deadline", "DEEL_API_KEY")
	live := rig.createPendingAgentSecretRecord(t, "needed now", "DEEL_API_KEY")
	deadline := rig.overdue(t, late.RequestID)
	both := []string{live.RecordID + "=pending", late.RecordID + "=expired"}

	rows := rig.inboxFor(t, contractApprover, both...)
	due := rig.broker.Now().Add(rig.broker.RequestPendingTTL())
	if !rows[0].ExpiresAt.Equal(due) || rows[0].ApproveURL != rig.BrokerURL+"/approve/"+live.RecordID {
		t.Fatalf("the live row = %+v, want its deadline %s, the broker's clock plus its %s TTL, and its page on the broker",
			rows[0], due, rig.broker.RequestPendingTTL())
	}
	if !rows[1].ExpiresAt.Equal(deadline) || rows[1].Kind != "agent_secret" || !slices.Equal(rows[1].Identifiers, []string{"DEEL_API_KEY"}) {
		t.Fatalf("the overdue row = %+v, want the DEEL_API_KEY request with its deadline %s", rows[1], deadline)
	}
	page := rig.BrokerURL + "/approve/" + late.RecordID
	for _, action := range []string{"approve", "deny"} {
		resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+late.RecordID+"/"+action, map[string]any{}, contractApprover)
		if refusal := decodeBody[contractError](t, resp); resp.Code != http.StatusForbidden || refusal.Code != "DECIDE_ON_BROKER_PAGE" || refusal.ApproveURL != page {
			t.Fatalf("%s the overdue request = %d %s, want 403 DECIDE_ON_BROKER_PAGE naming %s", action, resp.Code, resp.Body.String(), page)
		}
	}
	if n := rig.decisionEvents(t, late.RecordID); n != 0 {
		t.Fatalf("the overdue request has %d decisions after Dispatch's approve and deny, want none", n)
	}

	if n, err := rig.broker.ExpirePendingRequests(context.Background(), deadline.Add(time.Microsecond)); err != nil || n != 1 {
		t.Fatalf("the broker's sweep a microsecond past %s = %d, %v; want the overdue request alone expired", deadline, n, err)
	}
	rig.inboxFor(t, contractApprover, both...)
	if n, err := rig.broker.ExpirePendingRequests(context.Background(), due.Add(-time.Microsecond)); err != nil || n != 0 {
		t.Fatalf("the broker's sweep a microsecond before the live request's deadline %s = %d, %v; want nothing expired", due, n, err)
	}

	refused := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+late.RecordID+"/dismiss",
		map[string]any{"approver": contractApprover}, contractOther)
	if refused.Code != http.StatusForbidden || decodeBody[contractError](t, refused).Code != "NOT_APPROVER" {
		t.Fatalf("dismiss as %s = %d %s, want 403 NOT_APPROVER", contractOther, refused.Code, refused.Body.String())
	}
	rig.inboxFor(t, contractApprover, both...)

	rig.dismissThroughDispatch(t, late.RecordID, contractApprover, nil)
	rig.inboxFor(t, contractApprover, live.RecordID+"=pending")
}

// TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed is the same sequence for a machine
// login: one written with a deadline already passed beside a live one the machine opened through
// the broker's device authorization. The approver's inbox holds both, the live one pending and
// first with the deadline the broker's clock stamped, the overdue one expired with its machine and
// its deadline and no page. Dispatch's approve and deny of the overdue one, with its own code, are
// the broker's 409 RECORD_TERMINAL and write nothing. After the broker's machine-login sweep
// records it expired, the inbox still holds both, and still does after a sweep just before the
// live login's deadline; the approver's dismissal answers 200, and the inbox then holds the live
// login alone.
func TestContractExpiredMachineLoginStaysInTheInboxUntilDismissed(t *testing.T) {
	t.Parallel()
	rig := newContractRig(t)
	const expiredCode = "BCDF-GHJK"
	expired, deadline := rig.expiredMachineLogin(t, "contract-expired-host", expiredCode)
	machineKey := contractSigningKey(t)
	compact, err := ciphertest.SignRequest(machineKey, rig.BrokerURL,
		[]ciphertest.AuthorizationDetail{{Type: ciphertest.KindLauncherCredential, Identifier: "contract-live-host"}}, "", contractApprover, nil, time.Now())
	if err != nil {
		t.Fatalf("ciphertest.SignRequest: %v", err)
	}
	_, live := rig.startMachineLogin(t, machineKey, compact, contractApprover)
	both := []string{live + "=pending", expired + "=expired"}

	rows := rig.inboxFor(t, contractApprover, both...)
	due := rig.broker.Now().Add(rig.broker.MachineLoginPendingTTL())
	if !rows[0].ExpiresAt.Equal(due) {
		t.Fatalf("the live row = %+v, want its deadline %s, the broker's clock plus its %s TTL", rows[0], due, rig.broker.MachineLoginPendingTTL())
	}
	if !rows[1].ExpiresAt.Equal(deadline) || rows[1].Kind != ciphertest.KindLauncherCredential ||
		!slices.Equal(rows[1].Identifiers, []string{"contract-expired-host"}) || rows[1].ApproveURL != "" {
		t.Fatalf("the overdue row = %+v, want the machine contract-expired-host with its deadline %s and no page", rows[1], deadline)
	}
	for _, action := range []string{"approve", "deny"} {
		resp := dispatchRequest(t, rig.Dispatch, http.MethodPost, "/api/v1/credential-requests/"+expired+"/"+action, map[string]any{"code": expiredCode}, contractApprover)
		if resp.Code != http.StatusConflict || decodeBody[contractError](t, resp).Code != "RECORD_TERMINAL" {
			t.Fatalf("%s the overdue machine login = %d %s, want 409 RECORD_TERMINAL", action, resp.Code, resp.Body.String())
		}
	}
	if n := rig.decisionEvents(t, expired); n != 0 {
		t.Fatalf("the overdue machine login has %d decisions after Dispatch's approve and deny, want none", n)
	}

	if err := rig.broker.ExpirePendingMachineLogins(context.Background(), deadline.Add(time.Microsecond)); err != nil {
		t.Fatalf("the broker's machine-login sweep a microsecond past %s: %v", deadline, err)
	}
	if swept, err := rig.broker.ExpiredEvents(expired); err != nil || swept != 1 {
		t.Fatalf("the sweep wrote %d expired events for the overdue login (%v), want one", swept, err)
	}
	rig.inboxFor(t, contractApprover, both...)
	if err := rig.broker.ExpirePendingMachineLogins(context.Background(), due.Add(-time.Microsecond)); err != nil {
		t.Fatalf("the broker's machine-login sweep a microsecond before the live login's deadline %s: %v", due, err)
	}
	rig.inboxFor(t, contractApprover, both...)

	rig.dismissThroughDispatch(t, expired, contractApprover, map[string]any{"approver": contractOther})
	rig.inboxFor(t, contractApprover, live+"=pending")
}

type contractBoxApprove struct{ ID, Code string }

func (rig *contractRig) openBoxApprove(t *testing.T, machineAccount string) (contractBoxApprove, string) {
	t.Helper()
	id, code, thumbprint := rig.broker.OpenBoxApprove(t, contractApprover, machineAccount)
	return contractBoxApprove{ID: id, Code: code}, thumbprint
}

func TestContractABoxApproveRequestIsDecidedOnlyAtTheBrowser(t *testing.T) {
	t.Parallel()
	introspection := ciphertokentest.NewStubBroker(t)
	rig := newContractRig(t, introspection)
	caller := newBrokerCaller(t)
	const proxyToken, boxToken = "proxy-approve", "confirmed-box"
	proxy, box := approveOnlyAnswer(caller.jkt), signInApproveAnswer(caller.jkt)
	proxy.Person, box.Person = contractApprover, contractApprover
	introspection.Says(proxyToken, proxy)
	introspection.Says(boxToken, box)
	personal := personalTokenOwnedBy(t, rig.dispatchStore, contractApprover, model.ScopePerson, model.ScopeApprove)
	const machine = "box@machines.example"
	first, firstKey := rig.openBoxApprove(t, machine)
	second, secondKey := rig.openBoxApprove(t, machine)
	third, thirdKey := rig.openBoxApprove(t, machine)
	const browserRequired = "BROWSER_SIGN_IN_REQUIRED"

	browser := func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.Dispatch, method, path, body, contractApprover)
	}
	send := func(r *http.Request) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		rig.Dispatch.ServeHTTP(w, r)
		return w
	}
	assertStored := func(t *testing.T, thumbprint string, want bool) {
		t.Helper()
		got, err := rig.broker.StoredApprove(t.Context(), contractApprover, thumbprint)
		if err != nil || got != want {
			t.Fatalf("stored approve = %t (%v), want %t for %s", got, err, want, thumbprint)
		}
	}
	assertRefusal := func(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		if response.Code != status || decodeBody[refusalAnswer](t, response).Code != code {
			t.Fatalf("Dispatch = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
		}
	}
	t.Run("browser looks up and confirms", func(t *testing.T) {
		for _, path := range []string{"/api/v1/credential-requests/machine-lookup", "/api/v2/machine-login-lookups"} {
			t.Run(path, func(t *testing.T) {
				response := browser(t, http.MethodPost, path, map[string]string{"code": first.Code})
				got := decodeBody[cipherwire.RecordResponse](t, response)
				if response.Code != http.StatusOK || got.Kind != cipherwire.KindPersonSignInApprove || got.RecordID != first.ID ||
					got.State != "pending" || got.MachineAccount == nil || *got.MachineAccount != machine ||
					got.Thumbprint == nil || *got.Thumbprint != firstKey {
					t.Fatalf("box-approve lookup = %d %s, want the pending request, machine account and box key", response.Code, response.Body.String())
				}
			})
		}
		response := browser(t, http.MethodPost, "/api/v1/credential-requests/"+first.ID+"/approve",
			map[string]any{"code": first.Code, "scopes": []string{"approve"}})
		if response.Code != http.StatusOK || decodeBody[cipherwire.RecordResponse](t, response).State != "approved" {
			t.Fatalf("approve = %d %s, want 200 approved", response.Code, response.Body.String())
		}
		assertStored(t, firstKey, true)
		assertStored(t, secondKey, false)
	})
	t.Run("browser on v2 has no scopes, but may deny", func(t *testing.T) {
		path := "/api/v2/credential-requests/" + second.ID + "/state"
		assertRefusal(t, browser(t, http.MethodPut, path, map[string]string{"state": "approved", "code": second.Code}),
			http.StatusBadRequest, apicode.ScopesRequired.Name())
		assertStored(t, secondKey, false)
		response := browser(t, http.MethodPut, path, map[string]string{"state": "denied", "code": second.Code})
		if response.Code != http.StatusOK || decodeBody[cipherwire.RecordResponse](t, response).State != "denied" {
			t.Fatalf("deny = %d %s, want 200 denied after reading the decision", response.Code, response.Body.String())
		}
		assertStored(t, secondKey, false)
	})
	t.Run("token decisions and lookups", func(t *testing.T) {
		for _, action := range []string{"approve", "deny"} {
			for _, row := range machineCredentialRelays(third.ID, third.Code, action) {
				t.Run(row.method+" "+strings.ReplaceAll(row.path, third.ID, "{id}")+", in the "+action+" pass", func(t *testing.T) {
					proxy := caller.presenting(t, row.method, row.path, proxyToken, row.body)
					person := brokerRequest(t, row.method, row.path, row.body, "Bearer "+personal, "")
					for _, r := range []*http.Request{proxy, person} {
						r.Header.Set(cipherwire.HeaderApproverBrowser, "true")
						assertRefusal(t, send(r), http.StatusForbidden, browserRequired)
						assertStored(t, thirdKey, false)
					}
				})
			}
		}
		path := "/api/v2/credential-requests/" + third.ID + "/state"
		assertRefusal(t, send(caller.presenting(t, http.MethodPut, path, proxyToken, map[string]string{"state": "approved"})),
			http.StatusForbidden, browserRequired)
		assertStored(t, thirdKey, false)
	})
	t.Run("direct broker decision without the browser header", func(t *testing.T) {
		status, body := rig.brokerReq(t, http.MethodPost, "/v1/credential-requests/"+third.ID+"/approve",
			map[string]string{"Authorization": "Bearer " + rig.dispatchToken},
			map[string]any{"approver": contractApprover, "code": third.Code, "scopes": []string{"approve"}})
		var refusal refusalAnswer
		if err := json.Unmarshal(body, &refusal); err != nil || status != http.StatusForbidden || refusal.Code != browserRequired {
			t.Fatalf("broker without header = %d %s, want 403 %s", status, body, browserRequired)
		}
		assertStored(t, thirdKey, false)
	})
	t.Run("box token can still dismiss", func(t *testing.T) {
		id, _ := rig.expiredMachineLogin(t, "expired-box", "BCDF-2345")
		path := "/api/v1/credential-requests/" + id + "/dismiss"
		response := send(caller.presenting(t, http.MethodPost, path, boxToken, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("box token dismissal = %d %s, want 200", response.Code, response.Body.String())
		}
	})
	for _, dispatchSignIn := range []bool{false, true} {
		name := "machine login"
		if dispatchSignIn {
			name = "Dispatch sign-in"
		}
		t.Run("approve-only token still decides a "+name, func(t *testing.T) {
			key := contractSigningKey(t)
			detail := ciphertest.AuthorizationDetail{Type: "launcher_credential", Identifier: "legacy-box"}
			scope := cipheroauth.Scope
			if dispatchSignIn {
				detail.Actions = []string{cipheroauth.ScopePerson}
				scope = cipheroauth.ScopeDispatch
			}
			compact, err := ciphertest.SignRequest(key, rig.BrokerURL, []ciphertest.AuthorizationDetail{detail}, "A contract sign-in", contractApprover, nil, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, body := rig.deviceAuthorize(t, key, compact, scope)
			var created struct {
				Code string `json:"user_code"`
			}
			if err := json.Unmarshal(body, &created); err != nil || status != http.StatusOK || created.Code == "" {
				t.Fatalf("device authorization = %d %s, want a code for the %s", status, body, name)
			}
			input := map[string]any{"code": created.Code}
			response := send(caller.presenting(t, http.MethodPost, "/api/v1/credential-requests/machine-lookup", proxyToken, input))
			got := decodeBody[cipherwire.RecordResponse](t, response)
			if response.Code != http.StatusOK || got.Kind != "launcher_credential" || got.State != "pending" || (got.DispatchScopes != nil) != dispatchSignIn {
				t.Fatalf("approve-only lookup = %d %s, want the pending %s", response.Code, response.Body.String(), name)
			}
			if dispatchSignIn {
				input["scopes"] = detail.Actions
			}
			path := "/api/v1/credential-requests/" + got.RecordID + "/approve"
			response = send(caller.presenting(t, http.MethodPost, path, proxyToken, input))
			if response.Code != http.StatusOK || decodeBody[cipherwire.RecordResponse](t, response).State != "approved" {
				t.Fatalf("approve-only decision = %d %s, want 200 approved", response.Code, response.Body.String())
			}
		})
	}
}
