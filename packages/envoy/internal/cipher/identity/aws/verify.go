package aws

import (
	"context"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	noRole      = "the AWS token names no role of the account that issued it, so it names no caller (ask sts:GetWebIdentityToken for it with the SubjectMode AWSIdentity, as the role itself)"
	noRoleBrief = "the AWS token names no role of its account"
)

type stsClaims struct {
	STS struct {
		Account     string `json:"aws_account"`
		SubjectMode string `json:"subject_mode"`
	} `json:"https://sts.amazonaws.com/"`
}

func (c stsClaims) role(subject string) string {
	parts := rolePattern.FindStringSubmatch(subject)
	if parts == nil || parts[1] != c.STS.Account {
		return ""
	}
	if c.STS.SubjectMode != "" && c.STS.SubjectMode != "AWSIdentity" {
		return ""
	}
	return subject
}

type callerVerifier struct {
	issuer   string
	verifier *oidc.Verifier
}

// CallerVerifier verifies a role's token for one of audiences. It reads the role from the subject, and
// so it refuses a token of the SubjectMode OriginIdentity, whose subject an outside sign-in chose.
func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	verifier, err := oidc.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	if p.config.Issuer == "" || err != nil {
		return nil
	}
	return callerVerifier{issuer: p.config.Issuer, verifier: verifier}
}

func (v callerVerifier) Kind() identity.Kind { return Kind }

func (v callerVerifier) TakesIssuer(iss string) bool { return iss == v.issuer }

func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	var registered jwt.Claims
	var private stsClaims
	claims, err := v.verifier.VerifyClaims(ctx, raw, &registered, &private)
	if err != nil {
		return identity.Caller{}, err
	}
	role := private.role(claims.Subject)
	if role == "" {
		return identity.Caller{}, &identity.NoAccountError{Reason: noRole, Brief: noRoleBrief}
	}
	caller := identity.Caller{Account: identity.Account{Kind: Kind, Address: role}, Subject: claims.Subject, Expiry: claims.Expiry}
	if registered.IssuedAt != nil {
		caller.IssuedAt = registered.IssuedAt.Time()
	}
	return caller, nil
}
