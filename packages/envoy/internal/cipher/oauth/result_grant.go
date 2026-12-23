package oauth

import (
	"context"
	"maps"
	"net/url"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
)

const resultGrantMaxLifetime = 15 * time.Minute

const resultValueSlot = "value"

type AirlockSettings struct {
	ProxyURL      string
	ProxyRoots    func() string
	ResultHosts   []string
	EntryDigest   string
	GrantLifetime time.Duration
}

func (s *AirlockSettings) proxyRoots() string {
	if s.ProxyRoots == nil {
		return ""
	}
	return s.ProxyRoots()
}

func asksForPlaceholder(form url.Values) bool {
	return form.Get(formRequestedTokenType) == oauthwire.TokenTypeProxyPlaceholder
}

func placeholderDecision(form url.Values, claims exchange.Claims) error {
	if claims.Scope == exchange.ProjectScopeResults && !asksForPlaceholder(form) {
		return oauth2.ErrInvalidRequest.WithHintf("A result entry's run gets no access token: it asks for %s=%s, and the broker's proxy holds its capability; run the write under `agent-secrets result-grant`.",
			formRequestedTokenType, oauthwire.TokenTypeProxyPlaceholder)
	}
	return nil
}

func resultTrade(session *oauthstore.ExchangeSession) bool {
	word, _ := session.Extra[ClaimProjectScope].(string)
	return word == oauthwire.ProjectScopeResults
}

func (p *Provider) resultGrantLifetime() time.Duration {
	if p.airlock != nil && p.airlock.GrantLifetime > 0 {
		return p.airlock.GrantLifetime
	}
	return min(resultGrantMaxLifetime, p.accessLifetime)
}

func (p *Provider) writeResultGrant(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession, password string) (oauthstore.MintedGrant, error) {
	name, _ := session.Extra[ClaimSession].(string)
	expires := time.Now().Add(p.resultGrantLifetime()).UTC().Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, expires)
	grant := oauthstore.MintedGrant{
		ID: uuid.NewString(), PlaceholderSHA256: placeholder.Hash(password),
		Subject: session.Subject, Session: name, Principal: session.Principal,
		Scopes: []string(request.GetGrantedScopes()), Extra: maps.Clone(session.Extra),
		EntryDigest: p.airlock.EntryDigest, ExpiresAt: expires,
	}
	if err := p.store.CreateResultGrant(ctx, grant); err != nil {
		return oauthstore.MintedGrant{}, err
	}
	return grant, nil
}

func (p *Provider) grantResult(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession) (map[string]any, error) {
	if p.airlock == nil {
		return nil, oauth2.ErrServerError.WithHint("This broker's proxy binds no " + oauthwire.AirlockResultsName + ", so it grants no result entry's run a placeholder.")
	}
	held, err := placeholder.Mint(placeholder.MintedPrefix(oauthwire.AirlockResultsWord))
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	password := placeholder.ProxyPasswordForMintedPlaceholder(held)
	if password == "" {
		return nil, oauth2.ErrServerError.WithHint("The broker could not make a result proxy password.")
	}
	grant, err := p.writeResultGrant(ctx, request, session, password)
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return map[string]any{
		"access_token":         held,
		"issued_token_type":    oauthwire.TokenTypeProxyPlaceholder,
		"token_type":           "N_A",
		"expires_in":           int64(time.Until(grant.ExpiresAt).Round(time.Second) / time.Second),
		oauthwire.ExtraGrantID: oauthwire.AirlockResultsWord + ":" + grant.ID,
		oauthwire.ExtraProxy: oauthwire.AirlockRelease{
			ProxyURL: p.airlock.ProxyURL, CACertificate: p.airlock.proxyRoots(), ProxyPassword: password,
			Names: map[string]oauthwire.AirlockName{oauthwire.AirlockResultsName: {
				Value: held, Slots: map[string]string{resultValueSlot: held}, Hosts: p.airlock.ResultHosts,
			}},
		},
	}, nil
}
