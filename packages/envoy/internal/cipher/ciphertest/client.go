package ciphertest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/clientcredentials"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type Client struct {
	PublicURL string
	Addr      string
	UIToken   string
	DPoP      func(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper

	transport http.RoundTripper
	http      *http.Client
}

func NewClient(t *testing.T, publicURL, addr string) *Client {
	t.Helper()
	transport := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(transport.CloseIdleConnections)
	return &Client{
		PublicURL: publicURL, Addr: addr,
		transport: transport,
		http:      &http.Client{Transport: transport},
	}
}

func (c *Client) Req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	return request(t, testwait.Context(t), c.http, c.PublicURL, method, path, headers, body, " (at "+c.Addr+")")
}

func (c *Client) UI(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return c.Req(t, method, path, map[string]string{"Authorization": "Bearer " + c.UIToken}, body)
}

func (c *Client) Session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, c.PublicURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return c.Req(t, method, path, map[string]string{"Proof": p}, body)
}

func (c *Client) Launcher(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, c.PublicURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return c.Req(t, method, path, map[string]string{"Proof": p}, body)
}

func NewSigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

func (c *Client) deviceClient(t *testing.T, key *ecdsa.PrivateKey) (*oauth2.Config, context.Context) {
	t.Helper()
	if c.DPoP == nil {
		t.Fatal("this Client has no DPoP: set it to cipherclient.NewDPoPTransport before driving an OAuth step")
	}
	ctx := testwait.Context(t)
	return &oauth2.Config{
			ClientID: oauthwire.ClientID, Scopes: []string{oauthwire.Scope},
			Endpoint: oauth2.Endpoint{
				DeviceAuthURL: c.PublicURL + "/v1/oauth/device_authorization",
				TokenURL:      c.PublicURL + "/v1/oauth/token",
				AuthStyle:     oauth2.AuthStyleInParams,
			},
		},
		context.WithValue(ctx, oauth2.HTTPClient,
			&http.Client{Transport: onDeadline{ctx: ctx, next: c.DPoP(key, c.transport)}})
}

type onDeadline struct {
	ctx  context.Context
	next http.RoundTripper
}

func (d onDeadline) RoundTrip(r *http.Request) (*http.Response, error) {
	if _, bounded := r.Context().Deadline(); !bounded {
		r = r.WithContext(d.ctx)
	}
	return d.next.RoundTrip(r)
}

func (c *Client) DeviceLogin(t *testing.T, key *ecdsa.PrivateKey, person, host string) *oauth2.DeviceAuthResponse {
	t.Helper()
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	request, err := record.Sign(key, c.PublicURL, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: host},
	}, "", person, nil, time.Now())
	if err != nil {
		t.Fatalf("sign %s's machine-login request for %s: %v", person, host, err)
	}
	config, ctx := c.deviceClient(t, key)
	da, err := config.DeviceAuth(ctx, oauth2.SetAuthURLParam("request", request), oauth2.SetAuthURLParam("dpop_jkt", jkt))
	if err != nil {
		t.Fatalf("POST /v1/oauth/device_authorization (%s at %s): %v", person, c.Addr, err)
	}
	return da
}

func (c *Client) ApproveMachineLogin(t *testing.T, person, code string) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, c.UI, person, code, true, " (at "+c.Addr+")")
}

func (c *Client) DeviceToken(t *testing.T, key *ecdsa.PrivateKey, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	t.Helper()
	config, ctx := c.deviceClient(t, key)
	return RedeemDeviceCode(ctx, config, da)
}

func RedeemDeviceCode(ctx context.Context, config *oauth2.Config, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	return (&clientcredentials.Config{
		ClientID: config.ClientID, TokenURL: config.Endpoint.TokenURL, Scopes: config.Scopes,
		AuthStyle: oauth2.AuthStyleInParams,
		EndpointParams: url.Values{
			"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
			"device_code": {da.DeviceCode},
		},
	}).Token(ctx)
}

func (c *Client) Refresh(t *testing.T, key *ecdsa.PrivateKey, token *oauth2.Token) (*oauth2.Token, error) {
	t.Helper()
	stale := *token
	stale.Expiry = time.Now().Add(-time.Minute)
	config, ctx := c.deviceClient(t, key)
	return config.TokenSource(ctx, &stale).Token()
}

func (c *Client) EnrollSession(t *testing.T, machineKey *ecdsa.PrivateKey, credentialID, runtimeID string) (enrollmentID string, sessionKey *ecdsa.PrivateKey) {
	t.Helper()
	sessionKey = NewSigningKey(t)
	thumbprint, err := proof.Thumbprint(&sessionKey.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	status, body := c.Launcher(t, machineKey, credentialID, http.MethodPost, "/v1/enrollments",
		map[string]any{"kind": "session", "runtime_id": runtimeID, "thumbprint": thumbprint})
	if status != http.StatusCreated {
		t.Fatalf("enroll a session under credential %s (at %s) = %d, want 201: %s", credentialID, c.Addr, status, body)
	}
	var enrolled struct {
		EnrollmentID string `json:"enrollment_id"`
	}
	if err := json.Unmarshal(body, &enrolled); err != nil || enrolled.EnrollmentID == "" {
		t.Fatalf("enroll a session under credential %s (at %s) answered %s (%v), want an enrollment id",
			credentialID, c.Addr, body, err)
	}
	return enrolled.EnrollmentID, sessionKey
}

type AgentSecretAnswer struct {
	Status   int
	Body     string
	State    string
	GrantID  *string
	Approver *string
}

func (c *Client) AskForAgentSecret(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, reason, name string) AgentSecretAnswer {
	t.Helper()
	request, err := record.Sign(key, c.PublicURL, []record.AuthorizationDetail{
		{Type: "agent_secret", Identifier: name, Actions: []string{"inject"}},
	}, reason, "", nil, time.Now())
	if err != nil {
		t.Fatalf("sign the request for %s: %v", name, err)
	}
	status, body := c.Session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": request, "session_id": nil})
	answer := AgentSecretAnswer{Status: status, Body: string(body)}
	if status != http.StatusOK {
		return answer
	}
	var created struct {
		State    string  `json:"state"`
		GrantID  *string `json:"grant_id"`
		Approver *string `json:"approver"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.State == "" {
		t.Fatalf("POST /v1/requests (%s, at %s) answered %s (%v), want the state the policy decided it in",
			name, c.Addr, body, err)
	}
	answer.State, answer.GrantID, answer.Approver = created.State, created.GrantID, created.Approver
	return answer
}

func (c *Client) RequestAgentSecret(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, reason, name string) (grantID string) {
	t.Helper()
	answer := c.AskForAgentSecret(t, key, enrollmentID, reason, name)
	if answer.Status != http.StatusOK || answer.State != "granted" || answer.GrantID == nil || *answer.GrantID == "" {
		t.Fatalf("POST /v1/requests (%s, at %s) = %d %s, want 200 with state granted and a grant id",
			name, c.Addr, answer.Status, answer.Body)
	}
	return *answer.GrantID
}

func (c *Client) GrantValues(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, grantID string) map[string]string {
	t.Helper()
	status, body := c.Session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+grantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/grants/%s/values (at %s) = %d, want 200: %s", grantID, c.Addr, status, body)
	}
	var released struct {
		Values map[string]string `json:"values"`
	}
	if err := json.Unmarshal(body, &released); err != nil {
		t.Fatalf("POST /v1/grants/%s/values (at %s) answered %s (%v), want the grant's values", grantID, c.Addr, body, err)
	}
	return released.Values
}
