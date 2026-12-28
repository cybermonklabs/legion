package google

import (
	"context"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

type token struct {
	Identity Identity
	Subject  string
	Expiry   time.Time
	IssuedAt time.Time
}

type tokens struct{ verifier *oidc.Verifier }

func (v tokens) verify(ctx context.Context, raw string) (token, error) {
	var registered jwt.Claims
	var private map[string]any
	claims, err := v.verifier.VerifyClaims(ctx, raw, &registered, &private)
	if err != nil {
		return token{}, err
	}
	verified := token{Identity: ReadIdentity(private), Subject: claims.Subject, Expiry: claims.Expiry}
	if registered.IssuedAt != nil {
		verified.IssuedAt = registered.IssuedAt.Time()
	}
	return verified, nil
}

const (
	noVerifiedAccount = "the Google identity token names no verified account, so it names no caller (ask for it with format=full)"
	noVerifiedEmail   = "the Google identity token carries no verified email"
)

type callerVerifier struct {
	issuer string
	tokens tokens
}

func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	if p.config.Issuer == "" || len(audiences) == 0 {
		return nil
	}
	verifier, _ := oidc.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	return callerVerifier{issuer: p.config.Issuer, tokens: tokens{verifier: verifier}}
}

func (v callerVerifier) Kind() identity.Kind { return Kind }

func (v callerVerifier) TakesIssuer(iss string) bool { return iss == v.issuer }

func (v callerVerifier) VerifyCaller(ctx context.Context, raw string) (identity.Caller, error) {
	verified, err := v.tokens.verify(ctx, raw)
	if err != nil {
		return identity.Caller{}, err
	}
	if verified.Identity.Account == "" || !verified.Identity.EmailVerified {
		return identity.Caller{}, &identity.NoAccountError{Reason: noVerifiedAccount, Brief: noVerifiedEmail}
	}
	return identity.Caller{
		Account: identity.Account{Kind: Kind, Address: verified.Identity.Account}, Subject: verified.Subject,
		IssuedAt: verified.IssuedAt, Expiry: verified.Expiry,
	}, nil
}
