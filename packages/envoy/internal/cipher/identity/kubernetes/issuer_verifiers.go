package kubernetes

import (
	"context"
	"fmt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type issuerVerifiers []issuerVerifier

type issuerVerifier struct {
	issuer   oidc.NamedIssuer
	verifier *oidc.Verifier
}

func (p *Provider) verifier(audiences []string) issuerVerifiers {
	if len(p.config.Issuers) == 0 || len(audiences) == 0 {
		return nil
	}
	verifiers := make(issuerVerifiers, 0, len(p.config.Issuers))
	for _, issuer := range p.config.Issuers {
		verifier, _ := oidc.NewWithKeysForOn(issuer.URL, audiences, p.issuers.keys(issuer), p.config.Clock)
		verifiers = append(verifiers, issuerVerifier{issuer: issuer, verifier: verifier})
	}
	return verifiers
}

func (v issuerVerifiers) VerifyClaims(ctx context.Context, raw string, into ...any) (oidc.Claims, oidc.NamedIssuer, error) {
	iss, err := oidc.UnverifiedIssuer(raw)
	if err != nil {
		return oidc.Claims{}, oidc.NamedIssuer{}, fmt.Errorf("%w: %v", oidc.ErrMalformed, err)
	}
	for _, entry := range v {
		if entry.issuer.URL == iss {
			claims, err := entry.verifier.VerifyClaims(ctx, raw, into...)
			return claims, entry.issuer, err
		}
	}
	return oidc.Claims{}, oidc.NamedIssuer{}, fmt.Errorf("%w: %q, which no issuer of BROKER_K8S_OIDC_ISSUER names", oidc.ErrIssuer, iss)
}
