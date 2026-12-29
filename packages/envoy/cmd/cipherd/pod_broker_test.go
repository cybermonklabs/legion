package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type podBroker struct {
	t        *testing.T
	base     string
	issuer   *oidctest.Issuer
	key      *oidctest.Key
	audience string
}

type launcher struct {
	key          *ecdsa.PrivateKey
	credentialID string
}

type pod struct {
	runtimeID    string
	key          *ecdsa.PrivateKey
	enrollmentID string
}

type requestReply struct {
	State    string          `json:"state"`
	GrantID  *string         `json:"grant_id"`
	RecordID *string         `json:"record_id"`
	Approver json.RawMessage `json:"approver"`
}

func (b podBroker) logIn(service, account string) launcher {
	b.t.Helper()
	key := proofKey(b.t)
	loginRequest, err := record.Sign(key, b.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "example-host-" + service, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	status, answer := b.post("/v1/launcher-credentials/token", nil, map[string]any{
		"token":   b.issuer.Mint(b.t, b.key, b.issuer.Claims(account, b.audience)),
		"request": loginRequest,
	})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	b.decode(answer, &login)
	if status != http.StatusOK || login.CredentialID == "" {
		b.t.Fatalf("%s's token login = %d %s, want 200 with a credential_id", service, status, answer)
	}
	return launcher{key: key, credentialID: login.CredentialID}
}

func (b podBroker) enrolPod(by launcher, runtimeID, account, sessionID string) (pod, int, []byte) {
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
	status, answer := b.post("/v1/enrollments", map[string]string{"Proof": signed}, body)
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if status == http.StatusCreated {
		b.decode(answer, &enrolled)
	}
	return pod{runtimeID: runtimeID, key: key, enrollmentID: enrolled.EnrollmentID}, status, answer
}

func (b podBroker) enroll(by launcher, runtimeID, account, sessionID string) pod {
	b.t.Helper()
	enrolled, status, answer := b.enrolPod(by, runtimeID, account, sessionID)
	if status != http.StatusCreated || enrolled.enrollmentID == "" {
		b.t.Fatalf("enroll %s as %s under session %q = %d %s, want 201 with an enrollment_id", runtimeID, account, sessionID, status, bytes.TrimSpace(answer))
	}
	return enrolled
}

func (b podBroker) askRaw(p pod, secretName string) (int, []byte) {
	b.t.Helper()
	request, err := record.Sign(p.key, b.base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: secretName, Actions: []string{"inject"}},
	}, p.runtimeID+" needs "+secretName, "", nil, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	return b.signed(p, "/v1/requests", map[string]any{"request": request, "session_id": nil})
}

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

func (b podBroker) signed(p pod, path string, body any) (int, []byte) {
	b.t.Helper()
	proofHeader, err := proof.Sign(p.key, p.enrollmentID, http.MethodPost, b.base+path, time.Now())
	if err != nil {
		b.t.Fatal(err)
	}
	return b.post(path, map[string]string{"Proof": proofHeader}, body)
}

func (b podBroker) post(path string, auth map[string]string, body any) (int, []byte) {
	b.t.Helper()
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			b.t.Fatal(err)
		}
	}
	request, err := http.NewRequestWithContext(testwait.Context(b.t), http.MethodPost, b.base+path, bytes.NewReader(payload))
	if err != nil {
		b.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range auth {
		request.Header.Set(name, value)
	}
	response, err := brokerHTTP.Do(request)
	if err != nil {
		b.t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		b.t.Fatal(err)
	}
	b.t.Logf("> POST %s\n< %d %s", path, response.StatusCode, bytes.TrimSpace(answer))
	return response.StatusCode, answer
}

func (b podBroker) decode(answer []byte, into any) {
	b.t.Helper()
	if err := json.Unmarshal(answer, into); err != nil {
		b.t.Fatalf("decode %s: %v", answer, err)
	}
}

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
