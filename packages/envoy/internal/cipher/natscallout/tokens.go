package natscallout

import (
	"context"
	"errors"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type PlatformTokens struct {
	Verifiers []identity.CallerVerifier
}

func (p PlatformTokens) Verify(ctx context.Context, raw string) (identity.Caller, error) {
	issuer, err := oidc.UnverifiedIssuer(raw)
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
