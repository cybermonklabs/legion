package podclient

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

type TB interface {
	Helper()
	Fatalf(format string, args ...any)
	Logf(format string, args ...any)
}

type Pods struct {
	T       TB
	Base    string
	Token   func(account, podUID string) string
	Context context.Context
	HTTP    *http.Client
}

func IssuerTokens(t oidctest.TB, issuer *oidctest.Issuer, key *oidctest.Key, audience string) func(account, podUID string) string {
	return func(account, podUID string) string {
		claims := issuer.Claims(account, audience)
		if podUID != "" {
			claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
		}
		return issuer.Mint(t, key, claims)
	}
}

type Launcher struct {
	Key          *ecdsa.PrivateKey
	CredentialID string
}

type Pod struct {
	RuntimeID    string
	Key          *ecdsa.PrivateKey
	EnrollmentID string
}

// RequestReply is the broker's answer to POST /v1/requests and GET /v1/requests/{id}.
type RequestReply struct {
	RequestID  string          `json:"request_id"`
	State      string          `json:"state"`
	GrantID    *string         `json:"grant_id"`
	RecordID   *string         `json:"record_id"`
	Approver   json.RawMessage `json:"approver"`
	ApproveURL string          `json:"approve_url"`
	// Detail is the broker's own one sentence about why it denied the request, empty when it
	// denied none.
	Detail string `json:"detail"`
}

func (b Pods) LogIn(service, account string) Launcher {
	b.T.Helper()
	key := b.newKey()
	loginRequest, err := record.Sign(key, b.Base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "example-host-" + service, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's login request: %v", service, err)
	}
	status, answer := b.send(http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{
		"token":   b.Token(account, ""),
		"request": loginRequest,
	})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	b.decode(answer, &login)
	if status != http.StatusOK || login.CredentialID == "" {
		b.T.Fatalf("%s's token login = %d %s, want 200 with a credential_id", service, status, answer)
	}
	return Launcher{Key: key, CredentialID: login.CredentialID}
}

func (b Pods) Enroll(by Launcher, runtimeID, account string) Pod {
	b.T.Helper()
	key := b.newKey()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		b.T.Fatalf("thumbprint %s's key: %v", runtimeID, err)
	}
	signed, err := proof.SignLauncher(by.Key, by.CredentialID, http.MethodPost, b.Base+"/v1/enrollments", time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's enrollment: %v", runtimeID, err)
	}
	status, answer := b.send(http.MethodPost, "/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "pod", "runtime_id": runtimeID, "thumbprint": thumbprint, "pod_token": b.Token(account, runtimeID),
	})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	b.decode(answer, &enrolled)
	if status != http.StatusCreated || enrolled.EnrollmentID == "" {
		b.T.Fatalf("enroll %s as %s = %d %s, want 201 with an enrollment_id", runtimeID, account, status, answer)
	}
	return Pod{RuntimeID: runtimeID, Key: key, EnrollmentID: enrolled.EnrollmentID}
}

func (b Pods) EnrollRefused(by Launcher, runtimeID, account string) (int, string) {
	b.T.Helper()
	key := b.newKey()
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		b.T.Fatalf("thumbprint %s's key: %v", runtimeID, err)
	}
	signed, err := proof.SignLauncher(by.Key, by.CredentialID, http.MethodPost, b.Base+"/v1/enrollments", time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's enrollment: %v", runtimeID, err)
	}
	status, answer := b.send(http.MethodPost, "/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "pod", "runtime_id": runtimeID, "thumbprint": thumbprint, "pod_token": b.Token(account, runtimeID),
	})
	if status == http.StatusCreated {
		b.T.Fatalf("enroll %s as %s = 201 %s, want a refusal", runtimeID, account, answer)
	}
	var refusal struct {
		Code string `json:"code"`
	}
	b.decode(answer, &refusal)
	return status, refusal.Code
}

func (b Pods) Ask(p Pod, secretName string) RequestReply {
	b.T.Helper()
	return b.AskWithReason(p, secretName, p.RuntimeID+" needs "+secretName)
}

func (b Pods) AskWithReason(p Pod, secretName, reason string) RequestReply {
	b.T.Helper()
	request, err := record.Sign(p.Key, b.Base, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: secretName, Actions: []string{"inject"}},
	}, reason, "", nil, time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's request for %s: %v", p.RuntimeID, secretName, err)
	}
	status, answer := b.Signed(p, http.MethodPost, "/v1/requests", map[string]any{"request": request, "session_id": nil})
	if status != http.StatusOK {
		b.T.Fatalf("%s's POST /v1/requests for %s = %d %s, want 200", p.RuntimeID, secretName, status, answer)
	}
	var reply RequestReply
	b.decode(answer, &reply)
	return reply
}

type Request struct {
	Names           []string
	LifetimeSeconds *int
	Target          string
	GitHubApp       json.RawMessage
	Replaces        string
}

func (b Pods) Body(p Pod, req Request) map[string]any {
	b.T.Helper()
	var locations []string
	if req.Target != "" {
		locations = []string{req.Target}
	}
	details := make([]record.AuthorizationDetail, 0, len(req.Names))
	for _, name := range req.Names {
		details = append(details, record.AuthorizationDetail{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations})
	}
	request, err := record.Sign(p.Key, b.Base, details, p.RuntimeID+" needs its secrets", "", req.LifetimeSeconds, time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's request for %v: %v", p.RuntimeID, req.Names, err)
	}
	body := map[string]any{"request": request, "session_id": nil}
	if req.GitHubApp != nil {
		body["github_app"] = req.GitHubApp
	}
	if req.Replaces != "" {
		body["replaces"] = req.Replaces
	}
	return body
}

func (b Pods) Send(p Pod, req Request) (int, []byte) {
	b.T.Helper()
	return b.Signed(p, http.MethodPost, "/v1/requests", b.Body(p, req))
}

func (b Pods) State(p Pod, id string) RequestReply {
	b.T.Helper()
	path := "/v1/requests/" + id
	status, answer := b.Signed(p, http.MethodGet, path, nil)
	if status != http.StatusOK {
		b.T.Fatalf("%s's GET %s = %d %s, want 200", p.RuntimeID, path, status, answer)
	}
	var reply RequestReply
	b.decode(answer, &reply)
	return reply
}

func (b Pods) Cancel(p Pod, id string) {
	b.T.Helper()
	path := "/v1/requests/" + id + "/cancel"
	if status, answer := b.Signed(p, http.MethodPost, path, nil); status != http.StatusOK {
		b.T.Fatalf("%s's POST %s = %d %s, want 200", p.RuntimeID, path, status, answer)
	}
}

func (b Pods) Values(p Pod, grantID string) map[string]string {
	b.T.Helper()
	status, answer := b.Signed(p, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		b.T.Fatalf("%s's grant values = %d %s, want 200", p.RuntimeID, status, answer)
	}
	var values struct {
		Values map[string]string `json:"values"`
	}
	b.decode(answer, &values)
	return values.Values
}

func (b Pods) newKey() *ecdsa.PrivateKey {
	b.T.Helper()
	key, err := proof.NewKey()
	if err != nil {
		b.T.Fatalf("generate key: %v", err)
	}
	return key
}

func (b Pods) Signed(p Pod, method, path string, body any) (int, []byte) {
	b.T.Helper()
	proofHeader, err := proof.Sign(p.Key, p.EnrollmentID, method, b.Base+path, time.Now())
	if err != nil {
		b.T.Fatalf("sign %s's proof for %s %s: %v", p.RuntimeID, method, path, err)
	}
	return b.send(method, path, map[string]string{"Proof": proofHeader}, body)
}

func (b Pods) send(method, path string, auth map[string]string, body any) (int, []byte) {
	b.T.Helper()
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			b.T.Fatalf("encode the body of %s %s: %v", method, path, err)
		}
	}
	ctx := b.Context
	if ctx == nil {
		ctx = context.Background()
	}
	request, err := http.NewRequestWithContext(ctx, method, b.Base+path, bytes.NewReader(payload))
	if err != nil {
		b.T.Fatalf("%s %s: %v", method, path, err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range auth {
		request.Header.Set(name, value)
	}
	client := b.HTTP
	if client == nil {
		client = http.DefaultClient
	}
	response, err := client.Do(request)
	if err != nil {
		b.T.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		b.T.Fatalf("read the answer to %s %s: %v", method, path, err)
	}
	b.T.Logf("> %s %s\n< %d %s", method, path, response.StatusCode, bytes.TrimSpace(answer))
	return response.StatusCode, answer
}

func (b Pods) decode(answer []byte, into any) {
	b.T.Helper()
	if err := json.Unmarshal(answer, into); err != nil {
		b.T.Fatalf("decode %s: %v", answer, err)
	}
}
