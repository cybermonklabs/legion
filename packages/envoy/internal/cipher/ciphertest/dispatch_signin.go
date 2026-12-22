package ciphertest

import (
	"crypto/ecdsa"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/testwait"
)

// WithoutDispatchSignIn wires the broker as BROKER_DISPATCH_SIGNIN unset does: every step of a
// Dispatch sign-in, its device request, approval, device code grant, refresh and trade, is
// refused DISPATCH_SIGNIN_OFF, and every other login is served as ever. Without it a Rig serves
// the Dispatch sign-in, as a broker started with BROKER_DISPATCH_SIGNIN=on does.
func WithoutDispatchSignIn() Option {
	return func(c *rigConfig) { c.dispatchSignInOff = true }
}

// ReplicaWithoutDispatchSignIn starts a second broker beside this Rig's, on its database and with
// its wiring but with BROKER_DISPATCH_SIGNIN unset, as the setting's rollback leaves replicas of
// both while it rolls, and answers that replica's base URL. Its provider shares the store's
// signing secret, so it serves every login and token of the Rig's, and its machine-login service
// holds the Rig's URL as the audience a login's request object names; its own URL is the address
// its token endpoint holds a DPoP proof to, so a proof sent to it names that URL. Every step of a
// Dispatch sign-in it is asked, an approval, a device code grant, a refresh and a trade, is
// refused DISPATCH_SIGNIN_OFF.
func (r *Rig) ReplicaWithoutDispatchSignIn(t *testing.T) string {
	t.Helper()
	options := append(slices.Clone(r.providerOptions), func(c *providerConfig) { c.dispatchSignIn = false })
	provider := NewOAuthProvider(t, r.Store, r.podIssuer, options...)
	logins := *r.deps.MachineLogin
	logins.OAuth = provider
	mux := http.NewServeMux()
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	deps := r.deps
	deps.PublicURL = srv.URL
	deps.OAuth, deps.MachineLogin, deps.DeviceLogin, deps.TokenHooks = provider, &logins, logins.LoginDevice, logins.TokenHooks()
	api.Register(mux, deps)
	return srv.URL
}

// DispatchSignIn makes a Dispatch sign-in of a new machine that asks for asked, sorted and named
// once each, as `dispatch login --device --scope` asks for them, has the Rig's operator approve it
// with approved, as Dispatch's machine-login page relays the boxes its person ticked (an empty,
// non-nil slice approves no scope), redeems its device code, and trades the sign-in's token for a
// token of the machine's own session, as each session on that machine does. It answers the
// machine's key, to which the traded token is bound, and that token, and fails t at each step the
// broker does not take.
func (r *Rig) DispatchSignIn(t *testing.T, asked, approved []string) (*ecdsa.PrivateKey, string) {
	t.Helper()
	key := NewSigningKey(t)
	jkt, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		t.Fatalf("thumbprint: %v", err)
	}
	request, err := record.Sign(key, r.URL, []record.AuthorizationDetail{
		{Type: "launcher_credential", Identifier: "example-host-devbox", Actions: slices.Compact(slices.Sorted(slices.Values(asked)))},
	}, "a Dispatch session", r.Operator, nil, time.Now())
	if err != nil {
		t.Fatalf("sign the Dispatch sign-in's request object: %v", err)
	}
	var device struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
	}
	status, body := postForm(t, r.URL+"/v1/oauth/device_authorization", url.Values{
		"client_id": {oauthwire.ClientID}, "scope": {oauthwire.ScopeDispatch},
		"request": {request}, "dpop_jkt": {jkt},
	})
	if err := json.Unmarshal(body, &device); err != nil || status != http.StatusOK || device.UserCode == "" {
		t.Fatalf("the Dispatch sign-in's device authorization = %d %s, want 200 with a code (%v)", status, body, err)
	}
	var looked struct {
		RecordID string `json:"record_id"`
	}
	status, body = r.UI(t, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": device.UserCode})
	if err := json.Unmarshal(body, &looked); err != nil || status != http.StatusOK || looked.RecordID == "" {
		t.Fatalf("the lookup of the Dispatch sign-in's code = %d %s, want 200 with its record (%v)", status, body, err)
	}
	status, body = r.UI(t, http.MethodPost, "/v1/credential-requests/"+looked.RecordID+"/approve",
		map[string]any{"approver": r.Operator, "code": device.UserCode, "scopes": approved})
	if status != http.StatusOK {
		t.Fatalf("the approval of the Dispatch sign-in with %v = %d %s, want 200", approved, status, body)
	}
	issued := TokenForm(t, r.URL, key, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "client_id": {oauthwire.ClientID},
		"scope": {oauthwire.ScopeDispatch}, "device_code": {device.DeviceCode},
	})
	if issued.Status != http.StatusOK || issued.AccessToken == "" {
		t.Fatalf("the Dispatch sign-in's device code grant = %d %s, want 200 with an access token", issued.Status, issued.Body)
	}
	traded := TokenForm(t, r.URL, key, url.Values{
		"grant_type": {"urn:ietf:params:oauth:grant-type:token-exchange"}, "client_id": {oauthwire.ExchangeClientID},
		"subject_token": {issued.AccessToken}, "subject_token_type": {oauthwire.SubjectTokenTypeAccessToken},
		"session": {"device-session-" + jkt},
	})
	if traded.Status != http.StatusOK || traded.AccessToken == "" {
		t.Fatalf("the trade of the Dispatch sign-in's token = %d %s, want 200 with an access token", traded.Status, traded.Body)
	}
	return key, traded.AccessToken
}

// postForm posts form to target and answers the status and the body, failing t only where no
// answer came.
func postForm(t *testing.T, target string, form url.Values) (int, []byte) {
	t.Helper()
	req, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("POST %s: %v", target, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read the answer of POST %s: %v", target, err)
	}
	return resp.StatusCode, body
}
