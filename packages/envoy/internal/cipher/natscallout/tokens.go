package natscallout

import (
	"context"
	"errors"
	"fmt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

type PlatformTokens struct {
	Verifiers []identity.CallerVerifier
}

// Verify answers the caller raw names once the verifier that takes its issuer has verified it:
// the account, the name of the issuer that signed it, and when the token was issued and expires.
// The issuer is read before that, with every space removed, as the verifiers read raw
// (idtoken.UnverifiedIssuer), and only picks the verifier. A sound token naming no account its kind
// reads one from (*identity.NoAccountError) is refused in the verifier's brief words.
func (p PlatformTokens) Verify(ctx context.Context, raw string) (identity.Caller, error) {
	issuer, err := idtoken.UnverifiedIssuer(raw)
	if err != nil {
		return identity.Caller{}, fmt.Errorf("natscallout: the service token's claims do not decode: %w", err)
	}
	for _, verifier := range p.Verifiers {
		if !verifier.TakesIssuer(issuer) {
			continue
		}
		caller, err := verifier.VerifyCaller(ctx, raw)
		var none *identity.NoAccountError
		if errors.As(err, &none) {
			return identity.Caller{}, fmt.Errorf("natscallout: %s", none.Brief)
		}
		if err != nil {
			return identity.Caller{}, err
		}
		return caller, nil
	}
	return identity.Caller{}, fmt.Errorf("natscallout: no NATS audience of this broker takes tokens of the issuer %q", issuer)
}
