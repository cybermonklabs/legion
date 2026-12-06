package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"log/slog"
	"maps"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
)

// MintGrantToken mints the token this broker pod puts into each allowed request of a grant of a
// capability the broker mints and holds (requests.MintedKind, the airlock proxy's mintedTransport):
// an access token of the exchange client holding the grant's decision whole - its principal as
// subject and username, its granted scopes and its extra claims - bound to the pod key whose RFC
// 7638 thumbprint jkt is, and ending when the grant ends, so a token the broker no longer serves is
// no longer live at introspection. It is stored as every access token is, by its signature, so the
// token's text is in no table, and it is minted on the pod that serves the request: no other pod
// holds the key it is bound to, so a token minted elsewhere could not be used there.
//
// It is a mint like every trade's (R1). It writes the grant's own project onto the token by the
// rule decide writes it by (ownProject), so a results token, which is its project's own, carries
// it whether or not the grant was written before the claim existed, and an approve grant's token
// carries none. It reads the state of every project the token lists as every trade does
// (projectStates): before this process's first read of a listed project it refuses
// temporarily_unavailable, a results token's mint included; after a read it mints a results token
// whatever the state, and refuses an approve grant's token while a listed project reads closing or
// private. Its transaction holds the token to that read (holdGate): the shared count lock of each
// listed project, the age of an answer Dispatch gave in this mint, which is read once more if it
// has aged, and for an identity outside the projects the broker's fence.
func (p *Provider) MintGrantToken(ctx context.Context, grant oauthstore.MintedGrant, jkt string) (string, error) {
	if jkt == "" {
		return "", errors.New("oauth: a minted grant's token is minted only bound to the pod's DPoP key")
	}
	client, err := p.store.GetClient(ctx, oauthwire.ExchangeClientID)
	if err != nil {
		return "", err
	}
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username = grant.Subject, grant.Principal
	session.Extra = maps.Clone(grant.Extra)
	if session.Extra == nil {
		session.Extra = map[string]any{}
	}
	own := p.ownProject(session.Extra, grant.Principal)
	stored, _ := session.Extra[ClaimProjects].(string)
	projects, err := oauthwire.ParseProjects(stored)
	if err != nil {
		return "", oauth2.ErrServerError.WithWrap(err).WithDebugf("the grant's projects %q do not parse: %v", stored, err)
	}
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
	gate, err := p.projectStates(ctx, projects, own)
	if err == nil {
		err = p.storeGrantToken(ctx, signature, request, gate)
	}
	if err == errProjectAnswerAged {
		// The first transaction has rolled back. Never ask Dispatch while it holds a lock.
		gate, err = p.projectStates(projectaccess.Fresh(ctx), projects, own)
		if err == nil {
			if err = p.storeGrantToken(ctx, signature, request, gate); err == errProjectAnswerAged {
				err = dispatchUnreachable(err)
			}
		}
	}
	if err != nil {
		return "", err
	}
	// The token's SHA-256 and the thumbprint of the key it is bound to, never the token: what an
	// audit compares a string found anywhere with, to say whether it is a token this broker minted.
	sum := sha256.Sum256([]byte(token))
	slog.Info("broker: minted a grant's token", "grant", grant.ID, "session", grant.Session,
		"token_sha256", hex.EncodeToString(sum[:]), "jkt", jkt, "expires_at", grant.ExpiresAt.UTC().Format(time.RFC3339))
	return token, nil
}

// storeGrantToken stores the access token of signature for request in one transaction that
// holdGate holds to gate, and commits it. errProjectAnswerAged means the transaction rolled back
// and the caller may read Dispatch again.
func (p *Provider) storeGrantToken(ctx context.Context, signature string, request oauth2.Requester, gate projectGate) error {
	txCtx, err := p.store.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer p.store.Rollback(txCtx)
	if err := p.store.CreateAccessTokenSession(txCtx, signature, request); err != nil {
		return err
	}
	if err := p.holdGate(txCtx, gate); err != nil {
		return err
	}
	return p.store.Commit(txCtx)
}
