package main

import (
	"bytes"
	"crypto/ecdsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
)

const (
	namedService      = "legion-daemon"
	namedDaemonA      = "system:serviceaccount:legion-system:legion-daemon-a"
	namedDaemonB      = "system:serviceaccount:legion-system:legion-daemon-b"
	namedWorker       = "system:serviceaccount:legion:legion-worker"
	namedCaller       = "system:serviceaccount:example-ns:example-dispatch"
	namedSession      = "example-session"
	issuerUnavailable = "ISSUER_UNAVAILABLE"
)

const (
	issuerBootMessage       = "broker: kubernetes issuer"
	issuerUnreadableMessage = "broker: kubernetes issuer cannot be read"
	issuerReadableMessage   = "broker: kubernetes issuer can be read again"
)

func namedIssuersEnv(t *testing.T, databaseURL, issuers string, extra ...string) []string {
	t.Helper()
	return append([]string{
		"BROKER_DATABASE_URL=" + databaseURL,
		"BROKER_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_PUBLIC_URL=http://127.0.0.1:0",
		"BROKER_SECRETS_STORE=memory",
		"BROKER_MEMORY_SECRETS_FILE=" + emptyMemoryFile(t),
		"BROKER_K8S_OIDC_ISSUER=" + issuers,
		"BROKER_K8S_OIDC_AUDIENCE=" + enrolmentAudience,
		"BROKER_SERVICES=" + namedService + "=" + namedWorker,
		"BROKER_DRAIN_SECONDS=0",
	}, extra...)
}

func bothIssuers(a, b *oidctest.Issuer) string {
	return "a=" + a.URL() + ",b=" + b.URL()
}

func clusterToken(t *testing.T, cluster *oidctest.Issuer, key *oidctest.Key, account, podUID string) string {
	t.Helper()
	return audienceToken(t, cluster, key, account, enrolmentAudience, podUID, false)
}

type reply struct {
	status     int
	code       string
	retryAfter string
}

func (r reply) String() string {
	if r.retryAfter == "" {
		return fmt.Sprintf("%d %q", r.status, r.code)
	}
	return fmt.Sprintf("%d %q (Retry-After %s)", r.status, r.code, r.retryAfter)
}

func (r reply) unavailable() bool {
	seconds, err := strconv.Atoi(r.retryAfter)
	return r.status == http.StatusServiceUnavailable && r.code == issuerUnavailable && err == nil && seconds > 0
}

type namedClient struct {
	t    *testing.T
	base string
}

func (c namedClient) send(method, path string, headers map[string]string, body any) (reply, []byte) {
	c.t.Helper()
	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			c.t.Fatal(err)
		}
		payload = bytes.NewReader(encoded)
	}
	request, err := http.NewRequest(method, c.base+path, payload)
	if err != nil {
		c.t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		c.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		c.t.Fatal(err)
	}
	got := reply{status: response.StatusCode, code: codeOf(answer), retryAfter: response.Header.Get("Retry-After")}
	status := strconv.Itoa(got.status)
	if got.retryAfter != "" {
		status += " (Retry-After: " + got.retryAfter + ")"
	}
	c.t.Logf("> %s %s\n< %s %s", method, path, status, bytes.TrimSpace(answer))
	return got, answer
}

func codeOf(answer []byte) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(answer, &refusal)
	return refusal.Code
}

func (c namedClient) tokenLogin(token string, key *ecdsa.PrivateKey) (reply, launcher) {
	c.t.Helper()
	return c.tokenLoginAs(namedService, token, key)
}

func (c namedClient) tokenLoginAs(service, token string, key *ecdsa.PrivateKey) (reply, launcher) {
	c.t.Helper()
	request, err := record.Sign(key, c.base, []record.AuthorizationDetail{
		{Type: record.KindLauncherCredential, Identifier: "example-host-" + service, Service: service},
	}, "", "", nil, time.Now())
	if err != nil {
		c.t.Fatal(err)
	}
	got, answer := c.send(http.MethodPost, "/v1/launcher-credentials/token", nil, map[string]any{"token": token, "request": request})
	var login struct {
		CredentialID string `json:"credential_id"`
	}
	_ = json.Unmarshal(answer, &login)
	return got, launcher{key: key, credentialID: login.CredentialID}
}

func (c namedClient) enroll(by launcher, podUID, token string) (reply, pod) {
	c.t.Helper()
	key := proofKey(c.t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		c.t.Fatal(err)
	}
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodPost, c.base+"/v1/enrollments", time.Now())
	if err != nil {
		c.t.Fatal(err)
	}
	got, answer := c.send(http.MethodPost, "/v1/enrollments", map[string]string{"Proof": signed}, map[string]any{
		"kind": "pod", "runtime_id": podUID, "thumbprint": thumbprint, "pod_token": token,
	})
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	_ = json.Unmarshal(answer, &enrolled)
	return got, pod{runtimeID: podUID, key: key, enrollmentID: enrolled.EnrollmentID}
}

func (c namedClient) renew(p pod, token string) reply {
	c.t.Helper()
	path := "/v1/enrollments/" + p.enrollmentID + "/renew"
	signed, err := proof.Sign(p.key, p.enrollmentID, http.MethodPost, c.base+path, time.Now())
	if err != nil {
		c.t.Fatal(err)
	}
	got, _ := c.send(http.MethodPost, path, map[string]string{"Proof": signed}, map[string]any{"pod_token": token})
	return got
}

// register registers the pod podToken names for namedSession, as a registrar presenting its own
// login token, bearer, does.
func (c namedClient) register(bearer, podToken string) reply {
	c.t.Helper()
	got, _ := c.registerFor(bearer, podToken, namedSession)
	return got
}

func (c namedClient) registerFor(bearer, podToken, session string) (reply, []byte) {
	c.t.Helper()
	return c.send(http.MethodPost, "/v1/oauth/exchange/pod-sessions", map[string]string{"Authorization": "Bearer " + bearer},
		map[string]any{"pod_token": podToken, "session": session})
}

func (c namedClient) pending(bearer string) reply {
	c.t.Helper()
	got, _ := c.send(http.MethodGet, "/v1/pending?approver="+url.QueryEscape("ada@example.com"), map[string]string{"Authorization": "Bearer " + bearer}, nil)
	return got
}

func (c namedClient) authenticates(by launcher) reply {
	c.t.Helper()
	path := "/v1/enrollments/" + uuid.NewString()
	signed, err := proof.SignLauncher(by.key, by.credentialID, http.MethodDelete, c.base+path, time.Now())
	if err != nil {
		c.t.Fatal(err)
	}
	got, _ := c.send(http.MethodDelete, path, map[string]string{"Proof": signed}, nil)
	return got
}

func (c namedClient) operatorOf(p pod) string {
	c.t.Helper()
	const path = "/v1/enrollments/self"
	signed, err := proof.Sign(p.key, p.enrollmentID, http.MethodGet, c.base+path, time.Now())
	if err != nil {
		c.t.Fatal(err)
	}
	got, answer := c.send(http.MethodGet, path, map[string]string{"Proof": signed}, nil)
	var self struct {
		Operator *string `json:"operator"`
	}
	if err := json.Unmarshal(answer, &self); got.status != http.StatusOK || err != nil {
		c.t.Fatalf("GET %s as enrollment %s answered %s, want 200 naming its operator", path, p.enrollmentID, got)
	}
	if self.Operator == nil {
		return ""
	}
	return *self.Operator
}

type namedRoute struct {
	name   string
	call   func() reply
	status int
	code   string
}

func expect(t *testing.T, prefix string, routes []namedRoute) {
	t.Helper()
	for _, route := range routes {
		t.Run(prefix+route.name, func(t *testing.T) {
			got := route.call()
			if got.status != route.status || got.code != route.code || route.status == http.StatusServiceUnavailable && !got.unavailable() {
				t.Fatalf("answered %s, want %d %q%s", got, route.status, route.code, map[bool]string{true: " with a Retry-After of whole seconds"}[route.status == http.StatusServiceUnavailable])
			}
		})
	}
}
