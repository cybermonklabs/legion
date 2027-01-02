package cipherfake_test

import (
	"crypto/ecdsa"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipherfake"
	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/cipherwire"
	internalciphertest "github.com/sjawhar/envoy/internal/cipher/ciphertest"
)

const boxMachine = "boxes@example-project.iam.gserviceaccount.com"

// brokerHalf is the broker itself: one that offers a Dispatch sign-in for the approver routes, and
// one whose exchange lists accounts and delegates.
type brokerHalf struct {
	broker   *ciphertest.ContractBroker
	opened   int
	exchange *ciphertest.DelegationRig
}

const (
	dispatchAccount = "system:serviceaccount:example-ns:example-dispatch"
	daemonAccount   = "system:serviceaccount:example-ns:example-daemon"

	// The broker lets one address open ten logins at once, and no row opens more than five.
	loginsBeforeANewBroker = 5
)

func openBroker(t *testing.T) func(*testing.T) half {
	b := &brokerHalf{exchange: ciphertest.NewDelegationRig(t)}
	return func(*testing.T) half {
		if b.broker == nil || b.opened >= loginsBeforeANewBroker {
			b.opened = 0
			b.broker = ciphertest.NewContractBroker(t, ciphertest.ContractConfig{
				Approver: owner, DispatchAccount: dispatchAccount, DaemonAccount: daemonAccount,
				TokenAudience: "example-broker", Lease: 10 * time.Minute, DispatchSignIn: true,
			})
		}
		return b
	}
}

func (b *brokerHalf) base() server {
	return server{url: b.broker.URL, bearer: b.broker.DispatchToken}
}

func (b *brokerHalf) trades() server {
	return server{url: b.exchange.Broker.URL, bearer: b.exchange.Broker.UIToken}
}

// request asks for the secret named name as a new session of owner.
func (b *brokerHalf) request(t *testing.T, name string) (requestID, recordID, grantID string) {
	t.Helper()
	enrollment, key := b.broker.NewSessionEnrollment(t, owner)
	return b.requestAs(t, enrollment, key, name)
}

func (b *brokerHalf) requestAs(t *testing.T, enrollment string, key *ecdsa.PrivateKey, name string) (requestID, recordID, grantID string) {
	t.Helper()
	signed, err := ciphertest.SignRequest(key, b.broker.URL,
		[]ciphertest.AuthorizationDetail{{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}}}, "to deploy", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	proof, err := ciphertest.SignProof(key, enrollment, http.MethodPost, b.broker.URL+"/v1/requests", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]any{"request": signed, "session_id": nil})
	if err != nil {
		t.Fatal(err)
	}
	made := server{url: b.broker.URL}.send(t, http.MethodPost, "/v1/requests", "application/json", string(body), http.Header{"Proof": {proof}})
	if made.status != http.StatusOK {
		t.Fatalf("asking for %s answered %s", name, made)
	}
	return made.member("request_id"), made.member("record_id"), made.member("grant_id")
}

func (b *brokerHalf) secret(t *testing.T, overdue bool) string {
	t.Helper()
	requestID, recordID, _ := b.request(t, "DEEL_API_KEY")
	if overdue {
		b.broker.Overdue(t, requestID)
	}
	return recordID
}

func (b *brokerHalf) everybodys(t *testing.T) string {
	t.Helper()
	enrollment, key := b.broker.NewPodEnrollment(t, "example-pod")
	_, recordID, _ := b.requestAs(t, enrollment, key, "SHARED_KEY")
	// It is in the Inbox of each later row, so the next row gets another broker.
	b.opened = loginsBeforeANewBroker
	return recordID
}

func (b *brokerHalf) grant(t *testing.T) string {
	t.Helper()
	_, _, grantID := b.request(t, "AUTO_TOKEN")
	return grantID
}

// open starts a device-code login of person's and returns the broker's answer, with the key that it
// is for.
func (b *brokerHalf) open(t *testing.T, person string, scopes []string) (reply, *ecdsa.PrivateKey) {
	t.Helper()
	key := newKey(t)
	signed, err := ciphertest.SignRequest(key, b.broker.URL,
		[]ciphertest.AuthorizationDetail{{Type: ciphertest.KindLauncherCredential, Identifier: "box.example", Actions: scopes}}, "", person, nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	scope := cipheroauth.Scope
	if len(scopes) > 0 {
		scope = cipheroauth.ScopeDispatch
	}
	form := url.Values{"client_id": {cipheroauth.ClientID}, "scope": {scope}, "request": {signed}, "dpop_jkt": {thumbprint(t, key)}}
	b.opened++
	opened := server{url: b.broker.URL}.send(t, http.MethodPost, "/v1/oauth/device_authorization", "application/x-www-form-urlencoded", form.Encode(), nil)
	if opened.status != http.StatusOK {
		t.Fatalf("opening a login for %s answered %s", person, opened)
	}
	return opened, key
}

func (b *brokerHalf) login(t *testing.T, person string, scopes ...string) login {
	t.Helper()
	opened, _ := b.open(t, person, scopes)
	code := opened.member("user_code")
	return login{recordID: lookUp(t, b, code, false).member("record_id"), code: code}
}

func (b *brokerHalf) overdueLogin(t *testing.T) login {
	t.Helper()
	code := strings.ToUpper(rand.Text()[:4] + "-" + rand.Text()[:4])
	recordID, _ := b.broker.ExpiredMachineLogin(t, "box.example", code)
	return login{recordID: recordID, code: code}
}

func (b *brokerHalf) box(t *testing.T, person string) login {
	t.Helper()
	recordID, code, _ := b.broker.OpenBoxApprove(t, person, boxMachine)
	return login{recordID: recordID, code: code}
}

func (b *brokerHalf) serviceLogin(t *testing.T) string {
	t.Helper()
	signed, err := ciphertest.SignRequest(newKey(t), b.broker.URL,
		[]ciphertest.AuthorizationDetail{{Type: ciphertest.KindLauncherCredential, Identifier: "legion-daemon", Service: "legion-daemon"}}, "", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	body, err := json.Marshal(map[string]string{"token": b.broker.MintAccountToken(t, daemonAccount), "request": signed})
	if err != nil {
		t.Fatal(err)
	}
	b.opened++
	made := server{url: b.broker.URL}.post(t, "/v1/launcher-credentials/token", string(body))
	if made.status != http.StatusOK {
		t.Fatalf("a service's login answered %s", made)
	}
	return made.member("credential_id")
}

func (b *brokerHalf) daemonToken(t *testing.T) string {
	t.Helper()
	return b.exchange.Broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, uuid.NewString())
}

func (b *brokerHalf) workerToken(t *testing.T) string {
	t.Helper()
	return b.exchange.Broker.MintSubjectToken(t, ciphertest.OtherProjectAccount, uuid.NewString())
}

func (b *brokerHalf) revoke(t *testing.T, accessToken string) {
	t.Helper()
	form := url.Values{"token": {accessToken}, "client_id": {cipheroauth.ExchangeClientID}}
	if revoked := b.trades().send(t, http.MethodPost, "/v1/oauth/revoke", "application/x-www-form-urlencoded", form.Encode(), nil); revoked.status/100 != 2 {
		t.Fatalf("revoking a token answered %s", revoked)
	}
}

func (b *brokerHalf) refreshToken(t *testing.T) (string, *ecdsa.PrivateKey) {
	t.Helper()
	const person = "refresher@example.com"
	opened, key := b.open(t, person, nil)
	code := opened.member("user_code")
	approve(t, b, lookUp(t, b, code, false).member("record_id"), decision(person, code), false)
	granted := b.base().trade(t, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {cipheroauth.ClientID}, "device_code": {opened.member("device_code")},
	}, b.base().proof(t, key))
	if granted.member("refresh_token") == "" {
		t.Fatalf("the device grant answered %s, want a refresh token", granted)
	}
	return granted.member("refresh_token"), key
}

func (b *brokerHalf) endService(t *testing.T, pod, account string) {
	t.Helper()
	b.broker.EndService(t, pod, account)
}

func (b *brokerHalf) delegation(*testing.T) (server, string, *ecdsa.PrivateKey, string) {
	return b.trades(), b.exchange.Daemon.AccessToken, b.exchange.Daemon.Key, b.exchange.Subject.Session
}

// fakeHalf is a fake that a row starts with nothing in.
type fakeHalf struct {
	*cipherfake.Broker
	at server

	pending       []cipherfake.PendingRow
	grants        []cipherfake.GrantRow
	machineLogins []cipherfake.MachineLogin
	credentials   []cipherfake.LauncherCredentialRow
	signIns       []cipherfake.SignInRow
}

func openFake(*testing.T) func(*testing.T) half {
	return func(t *testing.T) half {
		broker := cipherfake.New()
		broker.ServeDispatchSignIn(true)
		served := httptest.NewServer(broker)
		t.Cleanup(served.Close)
		return &fakeHalf{Broker: broker, at: server{url: served.URL, bearer: "any-account-token"}}
	}
}

func (b *fakeHalf) base() server { return b.at }

func (b *fakeHalf) trades() server { return b.at }

func newRecordID() string {
	id := make([]byte, 32)
	_, _ = rand.Read(id)
	return hex.EncodeToString(id)
}

func (b *fakeHalf) secret(_ *testing.T, overdue bool) string {
	return b.ask(owner, "DEEL_API_KEY", overdue)
}

func (b *fakeHalf) everybodys(*testing.T) string {
	return b.ask(cipherfake.Anyone, "SHARED_KEY", false)
}

func (b *fakeHalf) ask(approver, name string, overdue bool) string {
	now := time.Now()
	row := cipherfake.PendingRow{Approver: approver, PendingEntry: cipherwire.PendingEntry{
		RecordID: newRecordID(), Kind: "agent_secret", Identifiers: []string{name}, RequestedAt: now, ExpiresAt: now.Add(time.Hour),
		Reason: "to deploy",
	}}
	row.ApproveURL = b.at.url + "/approve/" + row.RecordID
	if overdue {
		row.ExpiresAt = now.Add(-time.Hour)
	}
	b.pending = append(b.pending, row)
	b.SetPending(b.pending...)
	return row.RecordID
}

func (b *fakeHalf) grant(*testing.T) string {
	expiresAt := time.Now().Add(time.Hour)
	row := cipherfake.GrantRow{ListedFor: owner, ApproverGrantResp: cipherwire.ApproverGrantResp{
		GrantID: uuid.NewString(), Granted: "automatic", Names: []string{"AUTO_TOKEN"}, CreatedAt: time.Now(), ExpiresAt: &expiresAt,
	}}
	row.Enrollment.Kind, row.Enrollment.RuntimeID, row.Enrollment.Operator = "session", "session-1", owner
	b.grants = append(b.grants, row)
	b.SetGrants(b.grants...)
	return row.GrantID
}

func (b *fakeHalf) add(record cipherwire.RecordResponse, signInID string) login {
	record.RecordID, record.State, record.RequestedAt = newRecordID(), "pending", time.Now()
	added := cipherfake.MachineLogin{Code: rand.Text()[:4] + "-" + rand.Text()[:4], Record: record, SignInID: signInID}
	b.machineLogins = append(b.machineLogins, added)
	b.SetMachineLogins(b.machineLogins...)
	return login{recordID: record.RecordID, code: added.Code}
}

func machineLogin(person string, expiresAt time.Time) cipherwire.RecordResponse {
	lifetime := 7 * 24 * 60 * 60
	return cipherwire.RecordResponse{
		Kind: "launcher_credential", Approver: person, Identifiers: []string{"box.example"}, LifetimeSeconds: &lifetime,
		RulesVersion: "rules", ExpiresAt: expiresAt,
	}
}

func (b *fakeHalf) login(_ *testing.T, person string, scopes ...string) login {
	record := machineLogin(person, time.Now().Add(time.Hour))
	if len(scopes) > 0 {
		record.DispatchScopes = &scopes
	}
	added := b.add(record, "")
	b.pending = append(b.pending, cipherfake.PendingRow{Approver: person, PendingEntry: cipherwire.PendingEntry{
		RecordID: added.recordID, Kind: record.Kind, Identifiers: record.Identifiers, RequestedAt: time.Now(), ExpiresAt: record.ExpiresAt,
		DispatchScopes: record.DispatchScopes,
	}})
	b.SetPending(b.pending...)
	return added
}

func (b *fakeHalf) overdueLogin(*testing.T) login {
	return b.add(machineLogin(owner, time.Now().Add(-time.Hour)), "")
}

func (b *fakeHalf) box(t *testing.T, person string) login {
	jkt, machine := thumbprint(t, newKey(t)), boxMachine
	signIn := cipherfake.SignInRow{Person: person, PersonSignInResp: cipherwire.PersonSignInResp{
		SignInID: uuid.NewString(), Machine: machine, Thumbprint: jkt, CreatedAt: time.Now(), LastUsedAt: time.Now(),
	}}
	b.signIns = append(b.signIns, signIn)
	b.SetSignIns(b.signIns...)
	return b.add(cipherwire.RecordResponse{
		Kind: cipherwire.KindPersonSignInApprove, Approver: person, MachineAccount: &machine, Thumbprint: &jkt, Identifiers: []string{},
		ExpiresAt: time.Now().Add(time.Hour),
	}, signIn.SignInID)
}

func (b *fakeHalf) serviceLogin(*testing.T) string {
	service, account := "legion-daemon", daemonAccount
	row := cipherfake.LauncherCredentialRow{ListedFor: cipherfake.Anyone, LauncherCredentialResp: cipherwire.LauncherCredentialResp{
		CredentialID: uuid.NewString(), Host: "example-ns/example-daemon", Service: &service, Subject: &account,
		IssuedAt: time.Now(), ExpiresAt: time.Now().Add(time.Hour),
	}}
	b.credentials = append(b.credentials, row)
	b.SetLauncherCredentials(b.credentials...)
	return row.CredentialID
}

func (b *fakeHalf) daemonToken(*testing.T) string {
	token := uuid.NewString()
	b.PutSubject(cipheroauth.SubjectTokenTypeKubernetes, token, cipherfake.Token{
		Session: internalciphertest.DaemonExchangeSession, Person: internalciphertest.ExchangePerson,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{ciphertest.ExchangeProject}, Scope: cipheroauth.ScopeLegionStatus,
	})
	return token
}

func (b *fakeHalf) workerToken(*testing.T) string {
	token := uuid.NewString()
	b.PutSubject(cipheroauth.SubjectTokenTypeKubernetes, token, cipherfake.Token{
		Session: ciphertest.OtherProjectSession, Person: internalciphertest.ExchangePerson,
		ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{ciphertest.OtherProject},
	})
	return token
}

func (b *fakeHalf) revoke(_ *testing.T, accessToken string) { b.RevokeToken(accessToken) }

func (b *fakeHalf) refreshToken(t *testing.T) (string, *ecdsa.PrivateKey) {
	key := newKey(t)
	return b.MintRefreshToken(cipherfake.Token{Scope: cipheroauth.Scope, Thumbprint: thumbprint(t, key)}), key
}

func (b *fakeHalf) endService(_ *testing.T, pod, account string) {
	if pod != "" {
		b.EndPod(pod)
		return
	}
	b.EndAccount(account, time.Now())
}

func (b *fakeHalf) delegation(t *testing.T) (server, string, *ecdsa.PrivateKey, string) {
	key := newKey(t)
	daemon := b.MintToken(cipherfake.Token{
		Session: "legion-daemon:ACME", Person: "daemon@example.com", ProjectScope: cipheroauth.ProjectScopeNamed, Projects: []string{"ACME"},
		Scope: cipheroauth.ScopeLegionStatus, Thumbprint: thumbprint(t, key),
	})
	b.PutSubject(cipherfake.SubjectTokenTypeRegisteredSession, "acme-agent", cipherfake.Token{Person: "agent@example.com"})
	return b.at, daemon, key, "acme-agent"
}
