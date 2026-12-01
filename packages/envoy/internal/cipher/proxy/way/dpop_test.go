// packages/envoy/internal/cipher/proxy/way/dpop_test.go
//
// The dpop row's code: its admission before any value is read, the transport it wraps the request
// in and the forwarding headers it drops, and the token it mints for a minted grant, bound to the
// pod's key.
package way

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

// The bound host the row's rows are served on, and the one minted grant: the token the broker
// minted for it, and a path its block allows.
const (
	boundHost   = "example.com"
	mintedName  = "TEST_MINTED_TOKEN"
	mintedToken = "the-token-the-broker-minted-for-the-grant"
	mintedPath  = "/api/v1/projects/ACME/results"
)

// mintedPlaceholder is a minted grant's placeholder in the shape the broker mints them.
var mintedPlaceholder = placeholder.MintedPrefix("testkind") + "QqRrSsTtUuVvWwXxYyZz0123456789ab"

// recordingRoundTripper counts what it was handed, keeps the last, and sends nothing.
type recordingRoundTripper struct {
	sent int
	last *http.Request
}

func (r *recordingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	r.sent++
	r.last = req
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: http.NoBody, Request: req}, nil
}

// TestTheMintedTransportSendsNoPlaceholder: the transport behind a dpop host refuses, sending
// nothing, a request whose Authorization is not one DPoP <token> or whose token is a placeholder,
// a second guard behind the swap; it signs and sends a request carrying the grant's token.
func TestTheMintedTransportSendsNoPlaceholder(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	base := &recordingRoundTripper{}
	transport := &mintedTransport{key: key, origin: "https://" + boundHost, base: base}
	for _, authorization := range [][]string{nil, {"DPoP " + mintedPlaceholder}, {"Bearer " + mintedToken}, {"DPoP " + mintedToken, "DPoP " + mintedToken}} {
		request, err := http.NewRequest(http.MethodPost, "https://"+boundHost+mintedPath, nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header["Authorization"] = authorization
		if _, err := transport.RoundTrip(request); err == nil || base.sent != 0 {
			t.Fatalf("Authorization %q: err = %v and %d sent, want a refusal and nothing sent", authorization, err, base.sent)
		}
	}
	request, err := http.NewRequest(http.MethodPost, "https://"+boundHost+mintedPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "DPoP "+mintedToken)
	if _, err := transport.RoundTrip(request); err != nil || base.sent != 1 || base.last.Header.Get("DPoP") == "" || request.Header.Get("DPoP") != "" {
		t.Fatalf("the grant's token: err = %v, %d sent; want it sent signed, and the caller's request left as it was", err, base.sent)
	}
}

// mintedRules is the rules of a dpop block for mintedName: its inline binding, of way dpop, bound
// to boundHost.
func mintedRules() proxyrules.Rules {
	return proxyrules.Rules{
		Kinds: []proxyrules.Kind{{Name: "testkind", Hosts: []string{boundHost}, Ways: []string{proxyrules.WayDPoP}}},
		Names: []proxyrules.Binding{{Name: mintedName, Kind: "testkind", Way: proxyrules.WayDPoP}},
	}
}

// mintedCall is a Call of a POST to the allowed path carrying the grant's placeholder as its one
// Authorization header, decided as the proxy reads it.
func mintedCall() *Call {
	request := httptest.NewRequest(http.MethodPost, "https://"+boundHost+mintedPath, nil)
	request.Header.Set("Authorization", "DPoP "+mintedPlaceholder)
	return &Call{
		Request:          request,
		Rules:            mintedRules(),
		Grant:            proxyrules.Grant{Secret: mintedName, Placeholder: mintedPlaceholder},
		Slot:             "value",
		HoldsPlaceholder: true,
		Host:             boundHost,
		Decision: &proxyrules.Request{
			ConnectHost: boundHost, ConnectPort: 443, SNI: boundHost, HostHeader: boundHost,
			Method: http.MethodPost, Path: mintedPath, RawPath: mintedPath,
			Headers: [][2]string{{"Authorization", "DPoP " + mintedPlaceholder}},
		},
	}
}

// TestAdmitRefusesAnUpgradeAWrongAuthorizationNoKeyAndARefusedRequest: the row's admission refuses,
// before any value is read and in this order, an upgrade, an Authorization that is not the grant's
// one DPoP placeholder, a row given no key, and a request the binding's rules refuse; the request
// beside them, which breaks none of the four, is admitted.
func TestAdmitRefusesAnUpgradeAWrongAuthorizationNoKeyAndARefusedRequest(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name   string
		key    *ecdsa.PrivateKey
		change func(c *Call)
		code   string
		reason string
	}{
		{
			name:   "an upgrade",
			key:    key,
			change: func(c *Call) { c.Request.Header.Set("Upgrade", "websocket") },
			code:   CodeProtocolSwitch,
			reason: "a request to this host is never an upgrade: the airlock reads each request it carries there",
		},
		{
			name:   "an Authorization that is not the grant's DPoP placeholder",
			key:    key,
			change: func(c *Call) { c.Request.Header.Set("Authorization", "Bearer "+mintedPlaceholder) },
			code:   CodeNoPlaceholder,
			reason: "a request to this host carries the grant's placeholder as its one Authorization header, DPoP <placeholder>; this one does not, so nothing was sent",
		},
		{
			name:   "no key",
			change: func(*Call) {},
			code:   CodeNoValue,
			reason: "the broker holds no DPoP key for " + mintedName + ", so no proof can be made for this request and nothing was sent",
		},
		{
			name:   "a request the binding's rules refuse",
			key:    key,
			change: func(c *Call) { c.Decision.HostHeader = "other.example" },
			code:   CodeNotAllowed,
			reason: "host header mismatch",
		},
		{name: "a request that breaks none of them", key: key, change: func(*Call) {}},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := mintedCall()
			row.change(c)
			refusal := newDPoP(row.key, nil, "").Admit(c)
			if row.code == "" {
				if refusal != nil {
					t.Fatalf("Admit = %+v; want the request admitted", refusal)
				}
				return
			}
			if refusal == nil || refusal.Status != http.StatusForbidden || refusal.Code != row.code || refusal.Reason != row.reason {
				t.Fatalf("Admit = %+v; want 403 %s %q", refusal, row.code, row.reason)
			}
		})
	}
}

// TestInjectWrapsTheTransportAndDropsTheForwardingHeaders: the request leaves with the swap's
// headers, none of the command's forwarding headers and neither of the two ReverseProxy leaves, and
// through a transport that hands the proxy's one DPoP proof naming the bound host's origin and the
// request's path.
func TestInjectWrapsTheTransportAndDropsTheForwardingHeaders(t *testing.T) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c := mintedCall()
	c.Swapped = http.Header{"Authorization": {"DPoP " + mintedToken}}
	out, refusal := newDPoP(key, nil, "").Inject(context.Background(), c)
	if refusal != nil {
		t.Fatalf("Inject refused %+v", refusal)
	}
	if !out.NoForwarding || !slices.Equal(out.Drop, []string{"X-Real-IP", "Via"}) {
		t.Errorf("Out.NoForwarding = %v, Out.Drop = %v; want true and [X-Real-IP Via]", out.NoForwarding, out.Drop)
	}
	if out.Header.Get("Authorization") != "DPoP "+mintedToken {
		t.Errorf("Out.Header = %v; want the swap's", out.Header)
	}
	if out.Transport == nil {
		t.Fatal("Out.Transport is nil; want the minted transport")
	}
	base := &recordingRoundTripper{}
	sent, err := http.NewRequest(http.MethodPost, "https://10.0.0.5:8766"+mintedPath, nil)
	if err != nil {
		t.Fatal(err)
	}
	sent.Header.Set("Authorization", "DPoP "+mintedToken)
	if _, err := out.Transport(base).RoundTrip(sent); err != nil || base.sent != 1 {
		t.Fatalf("the wrapped transport: err = %v, %d sent; want the request sent once", err, base.sent)
	}
	proofs := base.last.Header.Values("DPoP")
	if len(proofs) != 1 {
		t.Fatalf("the base was handed %d DPoP headers; want one", len(proofs))
	}
	signed, err := jose.ParseSigned(proofs[0], []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		t.Fatalf("the DPoP header is no proof: %v", err)
	}
	payload, err := signed.Verify(&key.PublicKey)
	if err != nil {
		t.Fatalf("the proof does not verify against the row's key: %v", err)
	}
	var claims map[string]any
	if err := json.Unmarshal(payload, &claims); err != nil {
		t.Fatal(err)
	}
	if claims["htu"] != "https://"+boundHost+mintedPath || claims["ath"] != dpopproof.TokenHash(mintedToken) {
		t.Errorf("the proof's claims = %v; want htu https://%s%s, the bound host's origin and not the address it was sent to, and the token's hash", claims, boundHost, mintedPath)
	}
}

// recordingTokens is a GrantTokens that records what it was asked and answers one token.
type recordingTokens struct {
	asked []string
}

func (r *recordingTokens) MintGrantToken(_ context.Context, grant oauthstore.MintedGrant, jkt string) (string, error) {
	r.asked = append(r.asked, grant.ID+" "+jkt)
	return mintedToken, nil
}

// TestTheRowMintsAGrantsTokenBoundToItsGrantKey: the row's minter asks its GrantTokens once for the
// grant, bound to the grant key it was given, and answers that token; a row given no GrantTokens,
// or an empty grant key, mints none.
func TestTheRowMintsAGrantsTokenBoundToItsGrantKey(t *testing.T) {
	tokens := &recordingTokens{}
	code := newDPoP(nil, tokens, "the-pod-thumbprint").(*dpop)
	if !code.mints() {
		t.Fatal("mints() = false for a row given tokens and a grant key; want true")
	}
	token, err := code.MintGrantToken(context.Background(), oauthstore.MintedGrant{ID: "grant-1"})
	if err != nil || token != mintedToken {
		t.Fatalf("MintGrantToken = %q, %v; want %q", token, err, mintedToken)
	}
	if !slices.Equal(tokens.asked, []string{"grant-1 the-pod-thumbprint"}) {
		t.Errorf("GrantTokens was asked %v; want once, for grant-1 bound to the-pod-thumbprint", tokens.asked)
	}
	if newDPoP(nil, nil, "the-pod-thumbprint").(*dpop).mints() {
		t.Error("mints() = true for a row given no GrantTokens; want false")
	}
	if newDPoP(nil, tokens, "").(*dpop).mints() {
		t.Error("mints() = true for a row given an empty grant key; want false")
	}
}
