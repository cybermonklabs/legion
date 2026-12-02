package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/sjawhar/envoy/internal/cipher/identity"
)

// PlatformTokens verifies a service's platform identity token for the NATS audiences, as
// Deps.ServiceToken, with the identity registry's NATS verifiers (identity.UseNATS): one per
// kind of token the broker sets a NATS audience for. The token's own issuer, read before it is
// verified, picks the verifiers whose Issuer is exactly that string, so a token is never judged
// by a verifier of another issuer. Matching verifiers run in rank order and the first success
// decides the token's kind. Providers that share an issuer must use distinct audiences.
// If all matching verifiers refuse the token, Verify returns the first refusal.
type PlatformTokens struct {
	Verifiers []identity.CallerVerifier
}

// Verify answers the caller raw names once a verifier of its issuer has verified it: the
// account, and when the token was issued and expires. A sound token naming no account its kind
// reads one from (*identity.NoAccountError) is refused in the verifier's brief words.
func (p PlatformTokens) Verify(ctx context.Context, raw string) (identity.Caller, error) {
	issuer, err := unverifiedIssuer(raw)
	if err != nil {
		return identity.Caller{}, err
	}
	var refusal error
	for _, verifier := range p.Verifiers {
		if verifier.Issuer() != issuer {
			continue
		}
		caller, err := verifier.VerifyCaller(ctx, raw)
		if err == nil {
			return caller, nil
		}
		var none *identity.NoAccountError
		if errors.As(err, &none) {
			err = fmt.Errorf("natscallout: %s", none.Brief)
		}
		if refusal == nil {
			refusal = err
		}
	}
	if refusal != nil {
		return identity.Caller{}, refusal
	}
	return identity.Caller{}, fmt.Errorf("natscallout: no NATS audience of this broker takes tokens of the issuer %q", issuer)
}

// unverifiedIssuer is the 'iss' raw names, read without verifying it: it only picks the verifier.
func unverifiedIssuer(raw string) (string, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return "", errors.New("natscallout: the service token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return "", errors.New("natscallout: the service token's claims do not decode")
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return "", errors.New("natscallout: the service token's claims do not decode")
	}
	return claims.Issuer, nil
}
