package oauth

import (
	"context"
	"maps"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

const formRequestedTokenType = "requested_token_type"

const ApproveGrantMaxLifetime = 15 * time.Minute

const (
	ApproveName = "DISPATCH_APPROVE_TOKEN"
	ApproveWord = "approve"
)

type ApproveSettings struct {
	EntryDigest string
	ProxyURL    string
	ProxyRoots  func() string
	Host        string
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

func (p *Provider) grantApprove(ctx context.Context, session *oauthstore.ExchangeSession, subjectTokenType, credentialID string) (map[string]any, error) {
	if !p.signIn(subjectTokenType) || p.approve == nil || credentialID == "" {
		return nil, oauth2.ErrInvalidRequest.WithHint("Only a person's sign-in is traded for the approve capability's proxy placeholder, on a broker that serves it.")
	}
	held, err := placeholder.Mint(placeholder.MintedPrefix(ApproveWord))
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	password := placeholder.ProxyPasswordForMintedPlaceholder(held)
	if password == "" {
		return nil, oauth2.ErrServerError.WithHint("The broker could not make an approval proxy password.")
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, now.Add(p.approveGrantLifetime()))
	expires := session.GetExpiresAt(oauth2.AccessToken).Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, expires)
	extra := maps.Clone(session.Extra)
	delete(extra, ClaimProjects)
	sessionName, _ := extra[ClaimSession].(string)
	grant, err := p.store.CreateApproveGrant(ctx, oauthstore.MintedGrant{
		ID: uuid.NewString(), Subject: session.Subject, Session: sessionName, Principal: session.Principal,
		Scopes: []string{oauthwire.ScopeApprove}, Extra: extra, ExpiresAt: expires, EntryDigest: p.approve.EntryDigest,
	}, credentialID, password)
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
			ProxyURL: p.approve.ProxyURL, CACertificate: p.approve.proxyRoots(), ProxyPassword: password,
			Names: map[string]oauthwire.AirlockName{ApproveName: {Value: held, Slots: map[string]string{"value": held}, Hosts: []string{p.approve.Host}}},
		},
	}, nil
}
