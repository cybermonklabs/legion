package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// podBroker speaks HTTP to a running broker binary at base as a service and its pods do: a
// service logs in with its token, its launcher credential enrolls pods that prove their accounts
// with projected tokens the issuer signs with key for audience, and a pod asks for a secret and
// reads a grant's values. Each step logs its request and response, and fails t when the broker
// answers outside the protocol.
type podBroker struct {
	t        *testing.T
	base     string
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	audience string
}

// launcher is a service's launcher credential and the key that proves it.
type launcher struct {
	key          *ecdsa.PrivateKey
	credentialID string
}

// pod is an enrolled pod's runtime ID, enrollment and the key that proves it.
type pod struct {
	runtimeID    string
	key          *ecdsa.PrivateKey
	enrollmentID string
}

// requestReply is the broker's answer to POST /v1/requests.
type requestReply struct {
	State    string          `json:"state"`
	GrantID  *string         `json:"grant_id"`
	RecordID *string         `json:"record_id"`
	Approver json.RawMessage `json:"approver"`
}

// logIn logs service in with a token for account and returns its launcher credential.
func (b podBroker) logIn(service, account string) launcher {
	b.t.Helper()
	key, body := b.loginBody(service, account)
	status, answer := b.post("/v1/launcher-credentials/token", nil, body)
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	b.decode(answer, &login)
	if status != http.StatusOK || login.CredentialID == "" {
		b.t.Fatalf("%s's token login = %d %s, want 200 with a credential_id", service, status, answer)
	}
	return launcher{key: key, credentialID: login.CredentialID}
}

// loginBody is service's token login as account: the key its launcher credential is held by, and
// the body POST /v1/launcher-credentials/token takes.
func (b podBroker) loginBody(service, account string) (*ecdsa.PrivateKey, map[string]any) {
	b.t.Helper()
	key := proofKey(b.t)
	loginRequest, err := record.Sign(key, b.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "example-host-" + service, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	return key, map[string]any{
		"token":   b.issuer.Mint(b.t, b.key, b.issuer.Claims(account, b.audience)),
		"request": loginRequest,
	}
}

// enrolPod has by's credential enrol the pod runtimeID, proving with its projected token that it
// runs as account, under the session name sessionID, "" for none: the request's session_id is a
// pointer, so an empty name and no name differ, and "" sends no name at all. A name the pod states
// is held under its account's principal (kubernetes.Principal), as the Legion daemon enrols a
// role's pod, and it is the name a grant follows. It answers the pod, holding the enrollment the
// broker named on a 201, beside the broker's status and body, so a caller drives the refusal as
// well as the enrollment.
func (b podBroker) enrolPod(by launcher, runtimeID, account, sessionID string) (pod, int, []byte) {
	b.t.Helper()
	key, auth, body := b.podEnrolment(by, runtimeID, account, sessionID)
	status, answer := b.post("/v1/enrollments", auth, body)
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if status == http.StatusCreated {
		b.decode(answer, &enrolled)
	}
	return pod{runtimeID: runtimeID, key: key, enrollmentID: enrolled.EnrollmentID}, status, answer
}

// podEnrolment is by's enrollment of the pod runtimeID as account under sessionID, as enrolPod
// sends it: the pod's key, and the launcher proof and body POST /v1/enrollments takes.
func (b podBroker) podEnrolment(by launcher, runtimeID, account, sessionID string) (*ecdsa.PrivateKey, map[string]string, map[string]any) {
	b.t.Helper()
	key := proofKey(b.t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		b.t.Fatal(err)
	}
	claims := b.issuer.Claims(account, b.audience)
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": runtimeID}}
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, b.base+"/v1/enrollments", time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	body := map[string]any{
		"kind": "pod", "runtime_id": runtimeID, "thumbprint": thumbprint, "pod_token": b.issuer.Mint(b.t, b.key, claims),
	}
	if sessionID != "" {
		body["session_id"] = sessionID
	}
	return key, map[string]string{"Proof": signed}, body
}

// enroll is enrolPod held to the answer a pod must get: 201 and an enrollment its own key signs
// for, which is what every later secrets call presents.
func (b podBroker) enroll(by launcher, runtimeID, account, sessionID string) pod {
	b.t.Helper()
	enrolled, status, answer := b.enrolPod(by, runtimeID, account, sessionID)
	if status != http.StatusCreated || enrolled.enrollmentID == "" {
		b.t.Fatalf("enroll %s as %s under session %q = %d %s, want 201 with an enrollment_id", runtimeID, account, sessionID, status, bytes.TrimSpace(answer))
	}
	return enrolled
}

// askRaw has p request the agent secret secretName and answers the broker's status and body,
// for a caller proving that a session whose enrollment has ended reaches no secret at all.
func (b podBroker) askRaw(p pod, secretName string) (int, []byte) {
	b.t.Helper()
	return b.signed(p, "/v1/requests", b.secretRequest(p, secretName))
}

// secretRequest is p's request for the agent secret secretName: the body POST /v1/requests takes.
func (b podBroker) secretRequest(p pod, secretName string) map[string]any {
	b.t.Helper()
	return b.secretRequestWithLifetime(p, secretName, nil)
}

// secretRequestWithLifetime is secretRequest signing lifetime seconds into the request, nil for
// none.
func (b podBroker) secretRequestWithLifetime(p pod, secretName string, lifetime *int) map[string]any {
	b.t.Helper()
	request, err := record.Sign(p.key, b.base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: secretName, Actions: []string{"inject"}},
	}, p.runtimeID+" needs "+secretName, "", lifetime, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	return map[string]any{"request": request, "session_id": nil}
}

// ask has p request the agent secret secretName and returns the broker's reply.
func (b podBroker) ask(p pod, secretName string) requestReply {
	b.t.Helper()
	status, answer := b.askRaw(p, secretName)
	if status != http.StatusOK {
		b.t.Fatalf("%s's POST /v1/requests for %s = %d %s, want 200", p.runtimeID, secretName, status, answer)
	}
	var reply requestReply
	b.decode(answer, &reply)
	return reply
}

// values has p read the values of its grant grantID.
func (b podBroker) values(p pod, grantID string) map[string]string {
	b.t.Helper()
	status, answer := b.signed(p, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		b.t.Fatalf("%s's grant values = %d %s, want 200", p.runtimeID, status, answer)
	}
	var values struct {
		Values map[string]string `json:"values"`
	}
	b.decode(answer, &values)
	return values.Values
}

// signed POSTs body to path with p's proof of its enrollment.
func (b podBroker) signed(p pod, path string, body any) (int, []byte) {
	b.t.Helper()
	return b.post(path, b.enrolmentProof(p, path), body)
}

// enrolmentProof is the Proof header of p's enrollment for a POST to path.
func (b podBroker) enrolmentProof(p pod, path string) map[string]string {
	b.t.Helper()
	proofHeader, err := proof.Sign(p.key, p.enrollmentID, http.MethodPost, b.base+path, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	return map[string]string{"Proof": proofHeader}
}

// post POSTs body as JSON to path with the auth headers, bounded by t's wait (testwait.Context),
// logs the exchange and returns the status and response body. A request that gets no whole answer
// fails t.
func (b podBroker) post(path string, auth map[string]string, body any) (int, []byte) {
	b.t.Helper()
	status, answer, err := b.send(testwait.Context(b.t), path, auth, body)
	if err != nil {
		b.t.Fatalf("POST %s: %v", path, err)
	}
	return status, answer
}

// send is post bounded by ctx. A request that gets no whole answer, because ctx ended or the
// connection failed, answers that error rather than failing t, for a caller that judges it.
func (b podBroker) send(ctx context.Context, path string, auth map[string]string, body any) (int, []byte, error) {
	b.t.Helper()
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			b.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, b.base+path, bytes.NewReader(payload))
	if err != nil {
		b.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range auth {
		request.Header.Set(name, value)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return response.StatusCode, nil, err
	}
	b.t.Logf("> POST %s\n< %d %s", path, response.StatusCode, bytes.TrimSpace(answer))
	return response.StatusCode, answer, nil
}

// decode unmarshals the JSON answer into into, failing t if it is not.
func (b podBroker) decode(answer []byte, into any) {
	b.t.Helper()
	if err := json.Unmarshal(answer, into); err != nil {
		b.t.Fatalf("decode %s: %v", answer, err)
	}
}

// enrolSession has the launcher credential credentialID, held by launcherKey, enrol a session of
// its own: the step a machine takes with the credential its token exchange minted, whose key is
// the key its DPoP proof presented. It answers the session key it generated and the broker's
// status and body, so a caller can drive the refusal as well as the enrollment.
func (b podBroker) enrolSession(launcherKey *ecdsa.PrivateKey, credentialID, runtimeID string) (*ecdsa.PrivateKey, int, []byte) {
	b.t.Helper()
	key := proofKey(b.t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		b.t.Fatal(err)
	}
	signed, err := proof.SignLauncher(launcherKey, credentialID, http.MethodPost, b.base+"/v1/enrollments", time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	status, answer := b.post("/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint,
	})
	return key, status, answer
}

// enrolMachine is enrolSession held to the answer a machine must get: 201 and an enrollment its
// own key signs for, which is what every later secrets call presents.
func (b podBroker) enrolMachine(launcherKey *ecdsa.PrivateKey, credentialID, runtimeID string) pod {
	b.t.Helper()
	key, status, answer := b.enrolSession(launcherKey, credentialID, runtimeID)
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	b.decode(answer, &enrolled)
	if status != http.StatusCreated || enrolled.EnrollmentID == "" {
		b.t.Fatalf("the machine's session enrollment under credential %s = %d %s, want 201 with an enrollment_id", credentialID, status, answer)
	}
	return pod{runtimeID: runtimeID, key: key, enrollmentID: enrolled.EnrollmentID}
}
