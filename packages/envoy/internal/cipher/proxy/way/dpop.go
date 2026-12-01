// packages/envoy/internal/cipher/proxy/way/dpop.go
// The dpop row's code: a capability the broker mints for a grant and holds (requests.MintedKind),
// so that no process of the command ever holds the access token or the key it is bound to. The
// broker's read of the grant's values mints the grant's token (requests' mintedValues, through
// this row's GrantMinter), the decision's swap puts it in for the placeholder, and the request
// leaves through mintedTransport, which signs the DPoP proof that token is bound to with the pod's
// own key.
package way

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/dpopproof"
)

// CodeNoPlaceholder is the code of a request to a host a dpop block binds that does not carry the
// grant's placeholder as its one Authorization header, DPoP <placeholder>.
const CodeNoPlaceholder = "NO_PLACEHOLDER"

// droppedHeaders are the forwarding headers httputil.ReverseProxy leaves on a request, which a
// request to a host a dpop binding binds loses before it is sent (Out.Drop): with the four
// ReverseProxy drops and the proxy does not set back for this row (Out.NoForwarding), they are the
// six that Dispatch reads a caller's address from (internal/dispatch/routes's forwardingHeaders),
// so a minted capability's request reaches Dispatch with the broker's address and none the command
// wrote.
var droppedHeaders = []string{"X-Real-IP", "Via"}

// dpop is the dpop row's code. key is the pod's DPoP key; tokens and grantKey mint a minted
// grant's token bound to it (Settings.GrantTokens and GrantKey).
type dpop struct {
	key      *ecdsa.PrivateKey
	tokens   GrantTokens
	grantKey string
}

// newDPoP is the dpop row's code: proofs signed with key, which nil refuses for every request, and
// a grant's token minted by tokens bound to grantKey, the RFC 7638 thumbprint of key; nil tokens or
// an empty grantKey mints none.
func newDPoP(key *ecdsa.PrivateKey, tokens GrantTokens, grantKey string) Code {
	return &dpop{key: key, tokens: tokens, grantKey: grantKey}
}

// MintGrantToken mints grant's token for this pod, bound to the pod's key.
func (d *dpop) MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant) (string, error) {
	return d.tokens.MintGrantToken(ctx, grant, d.grantKey)
}

// mints is whether the row was given what minting a grant's token needs.
func (d *dpop) mints() bool { return d.tokens != nil && d.grantKey != "" }

// Claims claims nothing: the request is handled for the slot the proxy chose.
func (*dpop) Claims(c *Call) (string, bool) { return c.Slot, false }

// Admit is the admission of a request to a host whose binding's way is dpop, a minted capability
// (requests.MintedKind, AirlockConnection for its grant's placeholder). c.Grant is the secret the
// request is handled for and its placeholder, the one the proxy decides and swaps the request
// with after. Four rules, each read before any value is minted or any dial is made. An upgrade is
// refused, since the bytes after its answer are no request the airlock reads. The request carries
// the grant's placeholder as its one Authorization header, which the swap replaces with the
// grant's token, so nothing else a command sends there - its own token, a second header beside the
// placeholder - goes on to the service. The row holds a key to sign the proof with. And the
// binding's rules allow the request: the grant's token is minted by the read of its values (the
// proxy's valuesFor, the broker's mintedValues), so a request the binding refuses is refused here,
// before that read, and mints nothing, and the token is minted on the grant's first allowed call.
// That decision is proxyrules.Admit's, every rule of the decision that reads no value, with the
// reason the decision gives; the swap takes the whole decision again with the token.
func (d *dpop) Admit(c *Call) *Refusal {
	if len(c.Request.Header.Values("Upgrade")) != 0 {
		return &Refusal{Status: http.StatusForbidden, Code: CodeProtocolSwitch, Reason: "a request to this host is never an upgrade: the airlock reads each request it carries there"}
	}
	authorization := c.Request.Header.Values("Authorization")
	if !c.HoldsPlaceholder || len(authorization) != 1 || authorization[0] != "DPoP "+c.Grant.Placeholder {
		return &Refusal{Status: http.StatusForbidden, Code: CodeNoPlaceholder, Reason: "a request to this host carries the grant's placeholder as its one Authorization header, DPoP <placeholder>; this one does not, so nothing was sent"}
	}
	if d.key == nil {
		return &Refusal{Status: http.StatusForbidden, Code: CodeNoValue, Reason: "the broker holds no DPoP key for " + c.Grant.Secret + ", so no proof can be made for this request and nothing was sent"}
	}
	if _, why := proxyrules.Admit(c.Rules, c.Grant, c.Decision); why != "" {
		return &Refusal{Status: http.StatusForbidden, Code: CodeNotAllowed, Reason: why}
	}
	return nil
}

// Inject answers the swap's headers, which put the grant's token in, and the request's own query;
// the request leaves through mintedTransport, which signs its proof for the bound host's origin
// whatever address it is sent to, and without any forwarding header the command sent, so Dispatch
// reads the broker's address and never one the command wrote.
func (d *dpop) Inject(_ context.Context, c *Call) (Out, *Refusal) {
	origin := "https://" + c.Host
	return Out{
		Header:   c.Swapped,
		RawQuery: c.Request.URL.RawQuery,
		Transport: func(base http.RoundTripper) http.RoundTripper {
			return &mintedTransport{key: d.key, origin: origin, base: base}
		},
		NoForwarding: true,
		Drop:         droppedHeaders,
	}, nil
}

// mintedTransport is what a request to a host a dpop block's inline binding binds leaves the proxy
// through. The swap has already put the grant's token in for the placeholder (proxyrules.Rewrite);
// this signs the DPoP proof that token is bound to, with the pod's own key (Settings.DPoPKey), and
// hands the request to base.
//
// The proof names origin, which is https:// and the bound host, and the request's path, and
// never the address the request is sent to (dpopproof.Sign): Dispatch checks a proof's htu
// against its own public URL, wherever the request arrives. It replaces any DPoP header the
// command sent (Header.Set), so the command's own proof never reaches Dispatch.
//
// It is the second guard behind the swap, and it costs one comparison: a request whose
// Authorization is not exactly one DPoP <token>, or whose token is still a placeholder, is
// refused with nothing sent, so a swap that ever left the placeholder in, or left a second
// Authorization beside the token, never reaches Dispatch.
type mintedTransport struct {
	// key is the pod's DPoP key; nil refuses every request, since no proof can be made.
	key *ecdsa.PrivateKey
	// origin is https:// and the bound host, the origin every proof names.
	origin string
	// base sends the signed request: the proxy's upstream transport, or the private destination's
	// for its bound host.
	base http.RoundTripper
}

// errMintedAuthorization is mintedTransport's refusal of a request whose Authorization is not one
// DPoP header carrying a token the broker minted.
var errMintedAuthorization = errors.New("the airlock sends a minted capability's request only with one Authorization header, DPoP and the token the broker minted, and this one is not that, so nothing was sent")

// errNoDPoPKey is mintedTransport's refusal when the row was given no key to sign with.
var errNoDPoPKey = errors.New("the broker holds no DPoP key to sign this request with, so nothing was sent")

// RoundTrip signs r's proof and sends a copy of r: the caller's request is left as it was, as
// http.RoundTripper asks.
func (t *mintedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	values := r.Header.Values("Authorization")
	token, scheme := "", false
	if len(values) == 1 {
		token, scheme = strings.CutPrefix(values[0], "DPoP ")
	}
	if !scheme || token == "" || strings.HasPrefix(token, placeholder.Prefix) {
		closeBody(r)
		return nil, errMintedAuthorization
	}
	if t.key == nil {
		closeBody(r)
		return nil, errNoDPoPKey
	}
	proof, err := dpopproof.Sign(t.key, r.Method, t.origin+r.URL.EscapedPath(), "", dpopproof.TokenHash(token))
	if err != nil {
		closeBody(r)
		return nil, err
	}
	signed := r.Clone(r.Context())
	signed.Header.Set("DPoP", proof)
	return t.base.RoundTrip(signed)
}

// closeBody closes a request body a RoundTrip refused, which http.RoundTripper asks of every
// RoundTrip, including one that returns an error.
func closeBody(r *http.Request) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
}
