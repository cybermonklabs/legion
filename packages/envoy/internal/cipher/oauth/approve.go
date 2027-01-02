package oauth

import (
	"context"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

const formRequestedTokenType = "requested_token_type"

const ApproveGrantMaxLifetime = 15 * time.Minute

const (
	ApproveName = "DISPATCH_APPROVE_TOKEN"
	ApproveWord = "approve"
)

// ApproveSettings is how the broker serves the approve capability. Entry is its entry under the set
// a trade is decided under, false where that set serves none, since the profile generation this
// process switches to can move or drop it; it takes the nil set of a provider with no policy.
type ApproveSettings struct {
	Entry      func(set *policy.Set) (MintedEntry, bool)
	ProxyURL   string
	ProxyRoots func() string
}

func (s *ApproveSettings) proxyRoots() string {
	if s.ProxyRoots == nil {
		return ""
	}
	return s.ProxyRoots()
}

func (p *Provider) approveGrantLifetime() time.Duration {
	if p.accessLifetime > 0 && p.accessLifetime < ApproveGrantMaxLifetime {
		return p.accessLifetime
	}
	return ApproveGrantMaxLifetime
}

func (p *Provider) grantApprove(ctx context.Context, session *oauthstore.ExchangeSession, claims oauthwire.Claims, subjectTokenType, credentialID string) (map[string]any, error) {
	set, err := p.policySet(ctx)
	if err != nil {
		return nil, err
	}
	var entry MintedEntry
	served := p.approve != nil
	if served {
		entry, served = p.approve.Entry(set)
	}
	if !p.signIn(subjectTokenType) || !served || credentialID == "" {
		return nil, oauth2.ErrInvalidRequest.WithHint("Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it.")
	}
	held, err := placeholder.Mint(placeholder.MintedPrefix(ApproveWord))
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	claims.Projects = nil
	now := time.Now().UTC().Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, now.Add(p.approveGrantLifetime()))
	expires := session.GetExpiresAt(oauth2.AccessToken).Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, expires)
	grant, err := p.store.CreateApproveGrant(ctx, oauthstore.MintedGrant{
		ID: uuid.NewString(), Subject: session.Subject, Session: claims.Session, Principal: session.Principal,
		Scopes: []string{oauthwire.ScopeApprove}, Claims: claims, ExpiresAt: expires, EntryDigest: entry.Digest,
	}, credentialID, held)
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return map[string]any{
		"access_token":         held,
		"issued_token_type":    oauthwire.TokenTypeProxyPlaceholder,
		"token_type":           "N_A",
		"expires_in":           int64(max(0, expires.Sub(now)) / time.Second),
		oauthwire.ExtraGrantID: ApproveWord + ":" + grant.ID,
		oauthwire.ExtraProxy: oauthwire.AirlockRelease{
			ProxyURL: p.approve.ProxyURL, CACertificate: p.approve.proxyRoots(), ProxyPassword: held,
			Names: map[string]oauthwire.AirlockName{ApproveName: {Value: held, Slots: map[string]string{"value": held}, Hosts: entry.Hosts}},
		},
	}, nil
}
