package google

import (
	"context"
	"time"

	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/rolefront"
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

	workloadPrincipalReason = "the Google identity token names a workload principal, which acts only through the role front's mapping of its projected Kubernetes token, never with a Google-issued credential"
	workloadPrincipalCaller = "the Google identity token is a workload principal's, which acts only through the role front"

	noSubjectReason = "the Google identity token names no subject (sub), and under an enforcing role front a caller is named by its subject, never by its email alone"
	noSubjectCaller = "the Google identity token names no subject"
)

type callerVerifier struct {
	issuer string
	tokens tokens
	front  rolefront.Front
}

func (p *Provider) CallerVerifier(audiences []string) identity.CallerVerifier {
	if p.config.Issuer == "" || len(audiences) == 0 {
		return nil
	}
	verifier, _ := oidc.NewWithKeysFor(p.config.Issuer, audiences, p.config.Keys)
	return callerVerifier{issuer: p.config.Issuer, tokens: tokens{verifier: verifier}, front: p.config.RoleFront}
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
	if err := identity.RefuseWorkloadCredential(v.front, verified.Identity.Account); err != nil {
		return identity.Caller{}, &identity.NoAccountError{Reason: workloadPrincipalReason, Brief: workloadPrincipalCaller}
	}
	if err := identity.RefuseNoSubject(v.front, verified.Subject); err != nil {
		return identity.Caller{}, &identity.NoAccountError{Reason: noSubjectReason, Brief: noSubjectCaller}
	}
	return identity.Caller{
		Account: identity.Account{Kind: Kind, Address: verified.Identity.Account}, Subject: verified.Subject,
		IssuedAt: verified.IssuedAt, Expiry: verified.Expiry,
	}, nil
}
