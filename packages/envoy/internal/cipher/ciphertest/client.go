// packages/envoy/internal/cipher/ciphertest/client.go

package ciphertest

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A Client's requests have one bound, the test binary's deadline less testwait's margin
// (testwait.Context): a broker a loaded machine slows is waited for, and one that never answers
// fails its test there, with the wait's own line. No span of its own stands between them, since
// such a span says only how fast the machine was: the broker's own request deadline
// (cmd/cipherd's requestDeadline, 45 s) is what bounds a handler, and a dial that cannot connect
// fails at once whatever the deadline.
//
// A device-code exchange is one token request, bounded by the binary's deadline less testwait's
// margin like every other request. The broker answers authorization_pending at once if the code
// has not been approved.

// Client drives one broker over genuine HTTP: every URL it builds, signs and sends names
// PublicURL, while every connection it opens goes to one process's real bound address. It is what
// a Rig's own Req/UI pair is for an in-process broker, for the tests that drive broker processes
// instead, and for the one case a Rig cannot express at all — two processes serving one database,
// where a record signed once has to be acceptable to either.
type Client struct {
	// PublicURL is the broker's BROKER_PUBLIC_URL: the value every DPoP proof's htu, every
	// session or launcher proof's htu, and every signed request object's audience names. It is
	// never the address the connection goes to.
	PublicURL string
	// Addr is the host:port this client's connections actually go to, named in a failure so a
	// message about two processes says which one answered.
	Addr string
	// UIToken is the bearer this client puts on the routes Dispatch's server calls: the token of
	// an account the broker's BROKER_API_ACCOUNTS lists, from an issuer it trusts. The broker a
	// Client drives mints and verifies no token this package knows, so the caller sets it, as it
	// sets DPoP; a client that never calls such a route needs none.
	UIToken string
	// DPoP wraps this client's OAuth connections in DPoP proofs signed by a machine's key, which
	// the device authorization, the device-code exchange and every refresh carry:
	// cipherclient.NewDPoPTransport in every caller. It is a field a caller sets rather than an
	// import of internal/cipherclient because that package's own tests import this one, and Go allows
	// no package to import one whose tests import it back. A client whose OAuth steps are never
	// used needs none; one whose are fails with the name of the field to set.
	DPoP func(key *ecdsa.PrivateKey, base http.RoundTripper) http.RoundTripper

	// transport dials Addr whatever host a URL names; the DPoP transports an OAuth exchange needs
	// are layered over this one, so they are pinned to the same process.
	transport http.RoundTripper
	http      *http.Client
}

// NewClient drives a broker reachable at addr as though it were reachable at publicURL: its
// transport dials addr whatever host a URL names, so every URL it builds — and so every proof's
// htu and every request object's audience — can name publicURL, which need not resolve to
// anything.
//
// That indirection is the whole reason this type exists. The broker authenticates against the URL
// it believes it is published at, never the one the client dialled: api/server.go's authenticate
// verifies a proof against deps.PublicURL plus the request's path, and api/handlers_oauth.go's
// atPublicURL rewrites every OAuth request to BROKER_PUBLIC_URL before the provider checks its
// DPoP proof. In production the pods of one broker Deployment all carry the same
// BROKER_PUBLIC_URL, their Service's, and a load balancer sends each request to one pod or
// another — which is exactly what makes a device code, a refresh token or a signed record minted
// through one pod redeemable through the next. A client per process, each pinned to that
// process's own bound address and all of them naming the one public URL, is that load balancer.
// Giving each process a public URL of its own would instead make everything signed for one of
// them refused by the other, and would prove nothing about the deployment this test stands for.
func NewClient(t *testing.T, publicURL, addr string) *Client {
	t.Helper()
	transport := &http.Transport{
		// Proxy is deliberately nil rather than http.ProxyFromEnvironment: a proxy variable in
		// the environment would send these requests somewhere other than the one process this
		// client exists to be pinned to, and publicURL resolves nowhere, so the failure would be
		// a DNS error naming a host no test chose.
		// The dial takes the request's own context, and no span of its own: a connection refused
		// fails at once, and one the machine is slow to make is waited for.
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

// Req issues method against path on the broker this client is pinned to, with an optional body
// (marshaled to JSON) and headers, returning the status and the body bytes. Like Rig.Req it
// asserts no status itself: a caller does that, so a mismatch names the actual body.
func (c *Client) Req(t *testing.T, method, path string, headers map[string]string, body any) (int, []byte) {
	t.Helper()
	return request(t, testwait.Context(t), c.http, c.PublicURL, method, path, headers, body, " (at "+c.Addr+")")
}

// UI is Req as the listed caller of the routes Dispatch's server calls: it presents UIToken, the
// credential Dispatch's own server presents in production.
func (c *Client) UI(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return c.Req(t, method, path, map[string]string{"Authorization": "Bearer " + c.UIToken}, body)
}

// Session is Req carrying a session proof: key signing for enrollmentID over the method and the
// public URL's own path, which is what the broker reconstructs and verifies against.
func (c *Client) Session(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.Sign(key, enrollmentID, method, c.PublicURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.Sign: %v", err)
	}
	return c.Req(t, method, path, map[string]string{"Proof": p}, body)
}

// Launcher is Req carrying a launcher proof: the machine key that holds launcherID signing for it,
// which is how a launcher credential authenticates an enrollment.
func (c *Client) Launcher(t *testing.T, key *ecdsa.PrivateKey, launcherID, method, path string, body any) (int, []byte) {
	t.Helper()
	p, err := proof.SignLauncher(key, launcherID, method, c.PublicURL+path, time.Now())
	if err != nil {
		t.Fatalf("proof.SignLauncher: %v", err)
	}
	return c.Req(t, method, path, map[string]string{"Proof": p}, body)
}

// NewSigningKey is a fresh P-256 key: what a machine, its launcher credential and each of its
// sessions sign with, and the only key shape the broker's proofs and request objects take.
func NewSigningKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	return key
}

// deviceClient is the OAuth client a machine logs in with: this broker's device authorization and
// token endpoints under its public URL, over a transport that both pins the connection to this
// client's process and signs a DPoP proof of key for every request, as the helper's own does.
// Each request it sends is bounded by the test binary's deadline (onDeadline).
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

// onDeadline sends a request that carries no deadline of its own on ctx, the test binary's
// deadline less testwait's margin. x/oauth2's device authorization builds its request without the
// context it is handed and only reads the client out of that context (retrieveDeviceAuth, in
// deviceauth.go of x/oauth2 v0.38.0), so without this a broker that never answers a login would
// hold the test past its binary's deadline. RedeemDeviceCode builds the token request with its
// context and keeps that deadline.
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

// DeviceLogin asks this broker for a device code for a machine of person on host, as the helper's
// `machine login` does: a machine-login request object signed by key and naming person as the
// login hint, plus that key's thumbprint as dpop_jkt, so only the holder of the key can redeem the
// code the operator approves.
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

// ApproveMachineLogin approves the pending machine login whose confirmation code is code, as the
// operator does on Dispatch's machine-login page — look the login up by the code the person typed,
// then approve that record naming person as the approver — and answers the launcher credential the
// approval minted.
func (c *Client) ApproveMachineLogin(t *testing.T, person, code string) (credentialID string) {
	t.Helper()
	return decideMachineLogin(t, c.UI, person, code, true, " (at "+c.Addr+")")
}

// DeviceToken sends one request to exchange a device code for the machine's token pair, over a
// DPoP transport signing with key. It returns the broker's refusal to the caller, so a test can
// check what the loser of a race to redeem one code was told.
func (c *Client) DeviceToken(t *testing.T, key *ecdsa.PrivateKey, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	t.Helper()
	config, ctx := c.deviceClient(t, key)
	return RedeemDeviceCode(ctx, config, da)
}

// RedeemDeviceCode sends one device-code token request, the form x/oauth2's DeviceAccessToken
// sends, on the *http.Client ctx carries under oauth2.HTTPClient, and answers what the broker
// said. It is the one body a test sends a device code's token request with (the helpers of
// dispatch://INFRA-6807 take it too). Every caller approves the code first unless the test checks
// a refusal: authorization_pending and slow_down come back at once as *oauth2.RetrieveError, where
// x/oauth2 would poll on, and a second request for one code within the broker's five-second
// polling interval is answered slow_down.
//
// It reads the answer as x/oauth2's token exchange reads a JSON body, since the broker's token
// endpoint answers in JSON alone: a refusal is the *oauth2.RetrieveError its callers read, with the
// status, the body and the error fields, and a token keeps the whole answer as its Extra, where
// credential_id is.
func RedeemDeviceCode(ctx context.Context, config *oauth2.Config, da *oauth2.DeviceAuthResponse) (*oauth2.Token, error) {
	form := url.Values{
		"client_id":   {config.ClientID},
		"grant_type":  {"urn:ietf:params:oauth:grant-type:device_code"},
		"device_code": {da.DeviceCode},
	}
	if len(config.Scopes) > 0 {
		form.Set("scope", strings.Join(config.Scopes, " "))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, config.Endpoint.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	client, ok := ctx.Value(oauth2.HTTPClient).(*http.Client)
	if !ok {
		client = http.DefaultClient
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	response.Body.Close()
	if err != nil {
		return nil, fmt.Errorf("oauth2: cannot fetch token: %w", err)
	}

	failed := response.StatusCode < 200 || response.StatusCode > 299
	var answer struct {
		AccessToken      string      `json:"access_token"`
		TokenType        string      `json:"token_type"`
		RefreshToken     string      `json:"refresh_token"`
		ExpiresIn        json.Number `json:"expires_in"`
		ErrorCode        string      `json:"error"`
		ErrorDescription string      `json:"error_description"`
		ErrorURI         string      `json:"error_uri"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		if failed {
			return nil, &oauth2.RetrieveError{Response: response, Body: body}
		}
		return nil, fmt.Errorf("oauth2: cannot parse token JSON: %w", err)
	}
	if failed || answer.ErrorCode != "" {
		return nil, &oauth2.RetrieveError{
			Response: response, Body: body, ErrorCode: answer.ErrorCode,
			ErrorDescription: answer.ErrorDescription, ErrorURI: answer.ErrorURI,
		}
	}
	if answer.AccessToken == "" {
		return nil, errors.New("oauth2: server response missing access_token")
	}
	token := &oauth2.Token{
		AccessToken: answer.AccessToken, TokenType: answer.TokenType, RefreshToken: answer.RefreshToken,
	}
	if answer.ExpiresIn != "" {
		token.ExpiresIn, err = answer.ExpiresIn.Int64()
		if err != nil {
			return nil, fmt.Errorf("oauth2: cannot parse expires_in: %w", err)
		}
		if token.ExpiresIn > 0 {
			token.Expiry = time.Now().Add(time.Duration(token.ExpiresIn) * time.Second)
		}
	}
	var extra map[string]any
	if err := json.Unmarshal(body, &extra); err != nil {
		return nil, fmt.Errorf("oauth2: cannot parse token JSON: %w", err)
	}
	return token.WithExtra(extra), nil
}

// Refresh redeems token's refresh token for a fresh pair, over the same DPoP transport, as the
// helper does once its access token has expired. The token it presents is a copy expired a minute
// ago, which is how x/oauth2 is told to refresh rather than hand the access token back. It answers
// the error for the reason DeviceToken does: the loser of a refresh race is what a row reads.
func (c *Client) Refresh(t *testing.T, key *ecdsa.PrivateKey, token *oauth2.Token) (*oauth2.Token, error) {
	t.Helper()
	stale := *token
	stale.Expiry = time.Now().Add(-time.Minute)
	config, ctx := c.deviceClient(t, key)
	return config.TokenSource(ctx, &stale).Token()
}

// EnrollSession enrolls a session under the launcher credential, proving the credential with the
// machine key that holds it, and answers the enrollment and the fresh key that session signs with.
// A credential that enrolls is a credential still live, which is what a row asserting a machine
// login survived a race checks.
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

// AgentSecretAnswer is what POST /v1/requests answered one session's ask for one name: the status
// and the body itself, so a failure message names what the broker actually said, and the fields a
// row reads the policy's own verdict from.
type AgentSecretAnswer struct {
	// Status and Body are the HTTP answer exactly as it came back.
	Status int
	Body   string
	// State is "granted", "pending" (a person must decide it) or "denied"; GrantID is the grant
	// an outright release named and is nil otherwise; Approver is who the policy asked instead
	// and is nil when it asked nobody. All three are zero unless Status was 200.
	State    string
	GrantID  *string
	Approver *string
}

// AskForAgentSecret opens an agent_secret request for one name from the session, signed by its own
// key, and answers what the broker said without asserting any of it.
//
// It exists beside RequestAgentSecret for the rows whose observation IS the verdict: a retag that
// narrows a secret turns what was an outright grant into an approval request to the secret's new
// owner, and a row proving the retag reached a second process has to read which of the two came
// back. RequestAgentSecret, which fails t on anything but a grant, could only report that
// something other than a grant happened.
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

// RequestAgentSecret opens an agent_secret request for one name from the session, signed by its
// own key, and answers the grant the broker gave it. It fails t unless the request was granted
// outright, with no approval asked for: its rows ask only for an agent-tier secret the session's
// own person owns, which the policy releases at once, so a pending answer means the fixture's
// secret is not the one the row believes it is.
func (c *Client) RequestAgentSecret(t *testing.T, key *ecdsa.PrivateKey, enrollmentID, reason, name string) (grantID string) {
	t.Helper()
	answer := c.AskForAgentSecret(t, key, enrollmentID, reason, name)
	if answer.Status != http.StatusOK || answer.State != "granted" || answer.GrantID == nil || *answer.GrantID == "" {
		t.Fatalf("POST /v1/requests (%s, at %s) = %d %s, want 200 with state granted and a grant id",
			name, c.Addr, answer.Status, answer.Body)
	}
	return *answer.GrantID
}

// GrantValues reads the values the grant releases to the session that holds it.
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
