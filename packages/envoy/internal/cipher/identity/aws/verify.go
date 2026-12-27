package aws

import (
	"context"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

const stsClaim = "https://sts.amazonaws.com/"

const (
	noRole      = "the STS web identity token's https://sts.amazonaws.com/ principal_id is no IAM role's ARN, so it names no caller"
	noRoleBrief = "the STS web identity token names no IAM role"
)

// ReadRole reads the IAM role a verified STS web identity token names: the principal_id of its
// https://sts.amazonaws.com/ claim, which STS sets to the ARN of the role whose session asked for
// the token, never the session's own, whatever the token's sub holds. A principal_id that is
// absent, no string or no role's ARN in AccountForm is refused with an identity.NoAccountError.
func ReadRole(claims map[string]any) (string, error) {
	sts, _ := claims[stsClaim].(map[string]any)
	role, _ := sts["principal_id"].(string)
	if !rolePattern.MatchString(role) {
		return "", &identity.NoAccountError{Reason: noRole, Brief: noRoleBrief}
	}
	return role, nil
}

type callerVerifier struct {
	issuer   string
	verifier *oidc.Verifier
}

// CallerVerifier verifies a service's STS web identity token for one of audiences, and is nil
// where no issuer or no audience is set.
func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	if p.config.Issuer == "" || len(audiences) == 0 {
		return nil
	}
	verifier, _ := oidc.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	return callerVerifier{issuer: p.config.Issuer, verifier: verifier}
}

func (v callerVerifier) Kind() identity.Kind { return Kind }

func (v callerVerifier) TakesIssuer(iss string) bool { return iss == v.issuer }

func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	var registered jwt.Claims
	var private map[string]any
	claims, err := v.verifier.VerifyClaims(ctx, raw, &registered, &private)
	if err != nil {
		return identity.Caller{}, err
	}
	role, err := ReadRole(private)
	if err != nil {
		return identity.Caller{}, err
	}
	caller := identity.Caller{Account: identity.Account{Kind: Kind, Address: role}, Subject: claims.Subject, Expiry: claims.Expiry}
	if registered.IssuedAt != nil {
		caller.IssuedAt = registered.IssuedAt.Time()
	}
	return caller, nil
}
