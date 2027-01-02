package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/wire"
)

// EndLost ends the tokens and the stored grants that losses name (oauthstore.Store.EndLost).
func (p *Provider) EndLost(ctx context.Context, losses []wire.AccessLoss) error {
	return p.store.EndLost(ctx, losses)
}

func (p *Provider) MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error) {
	if jkt == "" {
		return "", errors.New("oauth: a minted grant's token is minted only bound to the pod's DPoP key")
	}
	ctx, err := p.pinIssuer(ctx)
	if err != nil {
		return "", err
	}
	client, err := p.store.GetClient(ctx, oauthwire.ExchangeClientID)
	if err != nil {
		return "", err
	}
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username = grant.Subject, grant.Principal
	session.Origin = oauthstore.Origin{Own: oauthstore.OwnGrant}
	session.SetClaims(grant.Claims)
	session.SetDPoPJWKThumbprint(jkt)
	session.SetExpiresAt(oauth2.AccessToken, grant.ExpiresAt)
	request := oauth2.NewRequest()
	request.Client = client
	request.Session = session
	request.RequestedAt = time.Now().UTC().Truncate(time.Second)
	request.SetRequestedScopes(grant.Scopes)
	for _, scope := range grant.Scopes {
		request.GrantScope(scope)
	}
	token, signature, err := p.strategy.GenerateAccessToken(ctx, request)
	if err != nil {
		return "", err
	}
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return "", err
	}
	defer func() { _ = p.store.Rollback(tx) }()
	if err := p.store.HoldGrant(tx, grant); err != nil {
		return "", err
	}
	if err := p.store.CreateAccessTokenSession(tx, signature, request); err != nil {
		return "", err
	}
	if err := p.store.Commit(tx); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(token))
	slog.Info("broker: minted a grant's token", "grant", grant.ID, "session", grant.Session,
		"token_sha256", hex.EncodeToString(sum[:]), "jkt", jkt, "expires_at", grant.ExpiresAt.UTC().Format(time.RFC3339))
	return token, nil
}
