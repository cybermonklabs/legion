package approval

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/oauthrefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc"
)

const (
	codeInvalidClient       = "invalid_client"
	codeUnauthorizedClient  = "unauthorized_client"
	codeRedirectURIMismatch = "redirect_uri_mismatch"
	codeInvalidGrant        = "invalid_grant"
	codeIssuerUnreachable   = "issuer_unreachable"
	codeBadIssuer           = "bad_issuer"
	codeBadAudience         = "bad_audience"
	codeBadSignature        = "bad_signature"
	codeBadNonce            = "bad_nonce"
	codeNotInDomain         = "not_in_domain"
	codeEmailNotVerified    = "email_not_verified"
)

func signInFailureCode(err error) string {
	switch {
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		return codeIssuerUnreachable
	case oauthrefusal.Refusal(err) != "":
		switch code := oauthrefusal.Refusal(err); code {
		case codeInvalidClient, codeUnauthorizedClient, codeRedirectURIMismatch, codeInvalidGrant:
			return code
		}
	case errors.Is(err, oidc.ErrIssuer):
		return codeBadIssuer
	case errors.Is(err, oidc.ErrAudience):
		return codeBadAudience
	case errors.Is(err, oidc.ErrSignature):
		return codeBadSignature
	case errors.Is(err, oidc.ErrNonce):
		return codeBadNonce
	case errors.Is(err, oidc.ErrNotInDomain):
		return codeNotInDomain
	case errors.Is(err, oidc.ErrEmailNotVerified):
		return codeEmailNotVerified
	}
	return ""
}

func (p *Page) recordSignIn(ctx context.Context) {
	if err := p.cfg.Store.RecordSignIn(ctx, time.Now()); err != nil {
		slog.Warn("approval: the sign-in status was not written", "fact", "the last sign-in", "error", err)
	}
}

func (p *Page) recordFailedSignIn(ctx context.Context, err error) {
	code := signInFailureCode(err)
	if code == "" {
		slog.Warn("approval: a failed sign-in that no status code names, so the sign-in status still reports the last one that was named", "error", err)
		return
	}
	if err := p.cfg.Store.RecordFailedSignIn(ctx, code, time.Now()); err != nil {
		slog.Warn("approval: the sign-in status was not written", "fact", "the last failed sign-in", "error", err)
	}
}

func (p *Page) recordDecision(ctx context.Context) {
	if err := p.cfg.Store.RecordDecision(ctx, time.Now()); err != nil {
		slog.Warn("approval: the sign-in status was not written", "fact", "the last decision", "error", err)
	}
}
