package oauth

import (
	"context"
	"errors"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
)

// issuerConfig is the library configuration the HMAC strategy reads its keys through: the
// provider's own *oauth2.Config, which Compose still takes for every other setting, with its two
// key getters answering from the ring snapshot the request's context carries
// (oauthstore.Store.PinIssuer) rather than from a field of the configuration. So no key is read
// at composition, and every token and code a request generates or checks uses the one snapshot its
// entry pinned.
type issuerConfig struct {
	*oauth2.Config
}

// GetGlobalSecret is the signer of the snapshot ctx carries.
func (*issuerConfig) GetGlobalSecret(ctx context.Context) ([]byte, error) {
	return oauthstore.IssuerSecret(ctx)
}

// GetRotatedGlobalSecrets is every other key of the snapshot ctx carries that still verifies.
func (*issuerConfig) GetRotatedGlobalSecrets(ctx context.Context) ([][]byte, error) {
	return oauthstore.RotatedIssuerSecrets(ctx)
}

// pinIssuer pins the ring for one entry of the provider (oauthstore.Store.PinIssuer). Every entry
// that generates or checks a token or a code calls it first, before the library reads a key: the
// library answers a key getter's failure as an inactive token at introspection and as
// invalid_request at a refresh, so an unreadable ring is refused here, as the broker being
// unavailable, and never reaches it. The context it answers also carries the policy the entry is
// decided under (pinPolicy).
func (p *Provider) pinIssuer(ctx context.Context) (context.Context, error) {
	return p.store.PinIssuer(p.pinPolicy(ctx))
}

// issuerRefusal is err as the OAuth error the token, device and revocation endpoints answer it
// with, where err is the issuer ring's: an unreadable ring (*oauthstore.IssuerUnavailableError)
// is temporarily_unavailable, 503, and an issuance the generation fence refused
// (*oauthstore.IssuerGenerationError) is server_error, 500. Neither is a verdict on the grant or
// the token, and a client sends a new request, with a new DPoP proof. Any other err is returned as
// it is.
func issuerRefusal(err error) error {
	var unavailable *oauthstore.IssuerUnavailableError
	var refused *oauthstore.IssuerGenerationError
	switch {
	case errors.As(err, &unavailable):
		return oauth2.ErrTemporarilyUnavailable.WithWrap(err).WithDebugError(err)
	case errors.As(err, &refused):
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return err
}

// userCodeMatchKey carries ApproveDevice's userCodeMatch to the library's user authorization.
type userCodeMatchKey struct{}

// userCodeMatch is the one device code row ApproveDevice matched code to, by its user code
// signature under whichever key of the ring that row's code was signed by.
type userCodeMatch struct {
	code      string
	signature string
}

// userCodeSignatures is code's user code signature under each key of the ring snapshot ctx
// carries, which the lookup of a typed code and the reservation of a new one match against.
func (s *codeStrategy) userCodeSignatures(ctx context.Context, code string) ([]string, error) {
	return oauthstore.SignWithEveryIssuerKey(ctx, func(under context.Context) (string, error) {
		return s.HMACCoreStrategy.RFC8628UserCodeSignature(under, code)
	})
}

// RFC8628UserCodeSignature is the library's user code signature, the HMAC of code under the
// signer, except for the code ApproveDevice matched: that one is answered with the matched row's
// own signature, so the library's user authorization finds the row ApproveDevice's lookup found,
// under whichever retained key signed it. It changes no key: the tokens the approved code is
// redeemed for are signed by the redeeming request's own pinned signer.
func (s *codeStrategy) RFC8628UserCodeSignature(ctx context.Context, code string) (string, error) {
	if match, ok := ctx.Value(userCodeMatchKey{}).(userCodeMatch); ok && match.code == code {
		return match.signature, nil
	}
	return s.HMACCoreStrategy.RFC8628UserCodeSignature(ctx, code)
}
