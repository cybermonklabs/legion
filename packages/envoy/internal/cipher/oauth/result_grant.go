package oauth

import (
	"context"
	"net/url"
	"strconv"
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

func resultTrade(claims oauthwire.Claims) bool {
	return claims.ProjectScope == oauthwire.ProjectScopeResults
}

func (p *Provider) resultGrantLifetime() time.Duration {
	if p.airlock != nil && p.airlock.GrantLifetime > 0 {
		return p.airlock.GrantLifetime
	}
	return min(resultGrantMaxLifetime, p.accessLifetime)
}

func (p *Provider) writeResultGrant(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession, claims oauthwire.Claims) (string, oauthstore.MintedGrant, error) {
	held, err := placeholder.Mint(placeholder.MintedPrefix(oauthwire.AirlockResultsWord))
	if err != nil {
		return "", oauthstore.MintedGrant{}, err
	}
	expires := time.Now().Add(p.resultGrantLifetime()).UTC().Truncate(time.Microsecond)
	session.SetExpiresAt(oauth2.AccessToken, expires)
	grant := oauthstore.MintedGrant{
		ID: uuid.NewString(), PlaceholderSHA256: placeholder.Hash(held),
		Subject: session.Subject, Session: claims.Session, Principal: session.Principal,
		Scopes: []string(request.GetGrantedScopes()), Claims: claims,
		EntryDigest: p.airlock.EntryDigest, ExpiresAt: expires,
	}
	if err := p.store.CreateResultGrant(ctx, grant); err != nil {
		return "", oauthstore.MintedGrant{}, err
	}
	return held, grant, nil
}

func (p *Provider) grantResult(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession, claims oauthwire.Claims) (map[string]any, error) {
	if p.airlock == nil {
		return nil, oauth2.ErrServerError.WithHint("This broker's proxy binds no " + oauthwire.AirlockResultsName + ", so it grants no result entry's run a placeholder.")
	}
	held, grant, err := p.writeResultGrant(ctx, request, session, claims)
	if err != nil {
		return nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	answer := map[string]any{
		"access_token":         held,
		"issued_token_type":    oauthwire.TokenTypeProxyPlaceholder,
		"token_type":           "N_A",
		"expires_in":           int64(time.Until(grant.ExpiresAt).Round(time.Second) / time.Second),
		oauthwire.ExtraGrantID: oauthwire.AirlockResultsWord + ":" + grant.ID,
		oauthwire.ExtraProxy: oauthwire.AirlockRelease{
			ProxyURL: p.airlock.ProxyURL, CACertificate: p.airlock.proxyRoots(), ProxyPassword: held,
			Names: map[string]oauthwire.AirlockName{oauthwire.AirlockResultsName: {
				Value: held, Slots: map[string]string{resultValueSlot: held}, Hosts: p.airlock.ResultHosts,
			}},
		},
	}
	if claims := grant.Claims.CI; claims != nil {
		if run, err := oauthwire.ParseCIRun(*claims); err == nil {
			answer[oauthwire.ExtraResultRun] = oauthwire.ResultRun{
				Repository: run.Repository, CheckRunID: strconv.FormatInt(run.CheckRun, 10),
			}
		}
	}
	return answer, nil
}
