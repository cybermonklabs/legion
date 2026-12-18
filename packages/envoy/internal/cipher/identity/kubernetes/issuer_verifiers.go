package kubernetes

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/oidc"
)

// issuerVerifiers is one oidc verifier of the same audiences for each of the provider's issuers,
// on that issuer's key set, in the order BROKER_K8S_OIDC_ISSUER lists them.
type issuerVerifiers []issuerVerifier

// issuerVerifier is one issuer of an issuerVerifiers and its verifier.
type issuerVerifier struct {
	issuer   oidc.NamedIssuer
	verifier *oidc.Verifier
}

// verifier is the verifiers of audiences on each issuer's key set (issuerReads.keys), judging exp
// on the config's clock (Config.Clock), nil where the provider trusts no cluster or the list is
// empty.
func (p *Provider) verifier(audiences []string) issuerVerifiers {
	if len(p.config.Issuers) == 0 || len(audiences) == 0 {
		return nil
	}
	verifiers := make(issuerVerifiers, 0, len(p.config.Issuers))
	for _, issuer := range p.config.Issuers {
		// NewWithKeysForOn refuses only an empty list, which is checked above.
		verifier, _ := oidc.NewWithKeysForOn(issuer.URL, audiences, p.issuers.keys(issuer), p.config.Clock)
		verifiers = append(verifiers, issuerVerifier{issuer: issuer, verifier: verifier})
	}
	return verifiers
}

// VerifyClaims checks raw against the issuer whose URL its iss is (oidc.UnverifiedIssuer), read
// without trusting it, and answers that issuer beside the claims, unmarshalling the verified
// payload into each of into. A token that does not decode is oidc.ErrMalformed, and one whose iss
// is the URL of none of them oidc.ErrIssuer; neither reads a key. Every claim the answer carries
// is read from the payload that issuer's signature covers.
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
