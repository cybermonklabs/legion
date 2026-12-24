package oauth

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var (
	ErrActorRegistrarNotAllowed = errors.New("the registrar is not configured for this actor")
	ErrActorBindingInvalid      = errors.New("the binding requires a positive generation and a key thumbprint")
)

func (p *Provider) actorBindingForRegistrar(registrar string, b *oauthstore.ActorBinding) error {
	pilot := p.exchange.ActorPilot
	if pilot == nil || pilot.Registrar != registrar || pilot.ActorUID != b.ActorUID || pilot.Session != b.Session {
		return ErrActorRegistrarNotAllowed
	}
	b.Registrar, b.Owner = registrar, pilot.Owner
	if b.Generation <= 0 || b.Generation > 1<<53-1 {
		return ErrActorBindingInvalid
	}
	return nil
}

func (p *Provider) RegisterActorBinding(ctx context.Context, registrar string, b oauthstore.ActorBinding) (oauthstore.ActorBinding, error) {
	if err := p.actorBindingForRegistrar(registrar, &b); err != nil {
		return oauthstore.ActorBinding{}, err
	}
	thumbprint, err := base64.RawURLEncoding.Strict().DecodeString(b.Thumbprint)
	if err != nil || len(thumbprint) != 32 {
		return oauthstore.ActorBinding{}, ErrActorBindingInvalid
	}
	stored, from, err := p.store.RegisterActorBinding(ctx, b, p.exchange.ActorPilot.Principal())
	if from != "" {
		slog.Warn("broker: the actor binding's registration took the pilot's session name from its holder",
			"session", b.Session, "from", from, "to", p.exchange.ActorPilot.Principal(), "generation", b.Generation)
	}
	return stored, err
}

func (p *Provider) EndActorBinding(ctx context.Context, registrar string, b oauthstore.ActorBinding) error {
	if err := p.actorBindingForRegistrar(registrar, &b); err != nil {
		return err
	}
	return p.store.EndActorBinding(ctx, b)
}

// isActorPilot reports whether principal is the configured pilot's. The pilot's credential comes
// only from its live actor binding (actorBootstrap), so the pane paths, which ask for none, refuse it.
func (p *Provider) isActorPilot(principal string) bool {
	pilot := p.exchange.ActorPilot
	return pilot != nil && principal == pilot.Principal()
}

// isActorPilotSession reports whether session is the configured pilot's. Only the pilot's own
// exchange gets a credential under it, so the pane paths refuse it to every registrar and every
// pane, also once the pilot's hold on the name has lapsed.
func (p *Provider) isActorPilotSession(session string) bool {
	pilot := p.exchange.ActorPilot
	return pilot != nil && session == pilot.Session
}

func (p *Provider) isPilotExchange(principal, tokenType string) bool {
	return tokenType == oauthwire.SubjectTokenTypeGoogle && p.isActorPilot(principal)
}

func (p *Provider) actorBootstrap(ctx context.Context, tokenType string, session *oauthstore.ExchangeSession, decided oauthwire.Claims) (oauthstore.ActorBinding, error) {
	if !p.isPilotExchange(session.Principal, tokenType) {
		return oauthstore.ActorBinding{}, nil
	}
	pilot := p.exchange.ActorPilot
	if session.GetSubjectToken()["sub"] != pilot.Subject || decided.Session != pilot.Session || decided.Person != pilot.Person ||
		len(decided.Projects) != 1 || decided.Projects[0] != pilot.Project || decided.ProjectScope != oauthwire.ProjectScopeNamed || decided.Act != nil {
		return oauthstore.ActorBinding{}, actorBindingRefusal()
	}
	return p.lockActorBinding(ctx, session.GetDPoPJWKThumbprint())
}

func (p *Provider) lockActorBinding(ctx context.Context, jkt string) (oauthstore.ActorBinding, error) {
	pilot := p.exchange.ActorPilot
	b, err := p.store.ActorBindingForSession(ctx, pilot.Session)
	if err != nil && !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		return oauthstore.ActorBinding{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if err != nil || b.ActorUID != pilot.ActorUID || b.Registrar != pilot.Registrar || b.Owner != pilot.Owner || b.Thumbprint != jkt {
		return oauthstore.ActorBinding{}, actorBindingRefusal()
	}
	return b, nil
}

func actorBindingRefusal() error {
	return oauth2.ErrInvalidGrant.WithHint("No live actor binding matches the presented identity and key.")
}

func stampActorClaims(claims *oauthwire.Claims, b oauthstore.ActorBinding) {
	if b.ID != "" {
		claims.ActorUID, claims.Owner, claims.BindingGeneration = b.ActorUID, b.Owner, b.Generation
	}
}

func (p *Provider) trackActorResponse(ctx context.Context, b oauthstore.ActorBinding, response oauth2.AccessResponder) error {
	if err := p.store.TrackActorToken(ctx, b, p.strategy.AccessTokenSignature(ctx, response.GetAccessToken())); err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	response.SetExtra("binding_id", b.ID)
	response.SetExtra("owner", b.Owner)
	response.SetExtra("binding_generation", b.Generation)
	return nil
}

// RenewActorBinding requires only a new proof for this binding's URL. Its ID selects a generation;
// it is not a credential. A registration that has never exchanged the Google token cannot renew.
func (p *Provider) RenewActorBinding(w http.ResponseWriter, r *http.Request, target, id string) {
	pilot := p.exchange.ActorPilot
	if pilot == nil {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 {
		p.writeError(ctx, w, nil, oauth2.ErrInvalidDPoPProof)
		return
	}
	checked, err := p.holderProofs.ValidateDPoPProof(ctx, r.Method, target, proofs[0], p.holderNonce)
	if err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	ctx, err = p.pinIssuer(ctx)
	if err != nil {
		p.writeError(r.Context(), w, nil, err)
		return
	}
	claims := oauthwire.Claims{Session: pilot.Session, Person: pilot.Person, ProjectScope: oauthwire.ProjectScopeNamed,
		Projects: []string{pilot.Project}, LegacyProject: pilot.Project, Introspectors: p.exchange.introspectorsOf(pilot.Principal())}
	if err := p.heldRefusal(ctx, claims.Person); err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	if err := p.projectAccess(ctx, oauthwire.SubjectTokenTypeGoogle, pilot.Principal(), claims); err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	at := p.exchange.lifetimeClock().Now()
	request, response, err := p.renewActorBinding(ctx, id, checked.Thumbprint, claims, at)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	p.oauth.WriteAccessResponse(ctx, w, request, response)
}

func (p *Provider) renewActorBinding(ctx context.Context, id, jkt string, claims oauthwire.Claims, at time.Time) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
	fail := func(err error) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
		return nil, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return fail(err)
	}
	defer p.store.Rollback(tx)
	b, err := p.lockActorBinding(tx, jkt)
	if err != nil {
		return nil, nil, err
	}
	if b.ID != id || !b.Bootstrapped {
		return nil, nil, actorBindingRefusal()
	}
	client, err := p.store.GetClient(tx, oauthwire.ExchangeClientID)
	if err != nil {
		return fail(err)
	}
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username = p.exchange.ActorPilot.Principal(), p.exchange.ActorPilot.Principal()
	stampActorClaims(&claims, b)
	session.SetClaims(claims)
	session.SetDPoPJWKThumbprint(jkt)
	session.SetExpiresAt(oauth2.AccessToken, at.Add(p.accessLifetime))
	request := oauth2.NewAccessRequest(session)
	request.Client = client
	request.RequestedAt = at.UTC().Truncate(time.Second)
	token, _, err := p.strategy.GenerateAccessToken(tx, request)
	if err != nil {
		return fail(err)
	}
	if err := p.store.CreateAccessTokenSession(tx, p.strategy.AccessTokenSignature(tx, token), request); err != nil {
		return fail(err)
	}
	response := oauth2.NewAccessResponse()
	response.SetAccessToken(token)
	response.SetTokenType("DPoP")
	response.SetExpiresIn(session.GetExpiresAt(oauth2.AccessToken).Sub(time.Now()))
	response.SetExtra("issued_token_type", tokenTypeAccessToken)
	if err := p.trackActorResponse(tx, b, response); err != nil {
		return nil, nil, err
	}
	if err := p.store.Commit(tx); err != nil {
		return fail(err)
	}
	return request, response, nil
}
