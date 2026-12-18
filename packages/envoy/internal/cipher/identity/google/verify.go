package google

import (
	"context"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc/idtoken"
)

// token is one verified Google identity token: the identity claims it carries (ReadIdentity, the
// one reading of Google's claim shapes) and the times its registered claims give it. IssuedAt is
// zero when the token has no iat claim.
type token struct {
	Identity Identity
	Subject  string
	Expiry   time.Time
	IssuedAt time.Time
}

// tokens verifies Google identity tokens against one OIDC verifier and reads the email and Compute
// Engine claims from the verified token.
type tokens struct{ verifier *idtoken.Verifier }

// verify verifies raw's issuer, audience, signature and expiry and reads the identity claims of
// the verified token: the account, whether the address is verified, and the Compute Engine
// instance it was minted on when it carries one. It refuses nothing of its own — a token naming no
// account, an unverified address and a token minted on no instance are each a value it answers,
// since what each means is its caller's rule — so every error it returns is an OIDC verifier error
// or a malformed token. Every claim it answers is read from the payload the verified signature
// covers (idtoken.Verifier.VerifyClaims), never from the token's text.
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

// noVerifiedAccount is the refusal of a sound token that names no verified account: the email
// claim is what names a Google caller. noVerifiedEmail is the same refusal as the NATS auth
// service logs it.
const (
	noVerifiedAccount = "the Google identity token names no verified account, so it names no caller (ask for it with format=full)"
	noVerifiedEmail   = "the Google identity token carries no verified email"
)

// callerVerifier is a machine's Google identity token as an API or NATS caller's: the account is
// its verified email address.
type callerVerifier struct {
	issuer string
	tokens tokens
}

// CallerVerifier verifies a caller's Google identity token of any audience audiences lists, on
// the issuer's one key set; nil on a provider that trusts no issuer and for an empty list, each
// of which would verify nothing.
func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	if p.config.Issuer == "" || len(audiences) == 0 {
		return nil
	}
	// NewWithKeysFor refuses only an empty list, which is checked above.
	verifier, _ := idtoken.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	return callerVerifier{issuer: p.config.Issuer, tokens: tokens{verifier: verifier}}
}

func (v callerVerifier) Kind() identity.Kind { return Kind }

// TakesIssuer reports whether iss is BROKER_GOOGLE_OIDC_ISSUER as written: Google's tokens name
// accounts.google.com with and without a scheme, and the verifier takes only the spelling it holds.
func (v callerVerifier) TakesIssuer(iss string) bool { return iss == v.issuer }

// VerifyCaller answers the token's verified email address as its account, and
// *identity.NoAccountError for a sound token naming none or an unverified one.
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
