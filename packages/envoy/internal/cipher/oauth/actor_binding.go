package oauth

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
)

var (
	ErrActorRegistrarNotAllowed  = errors.New("the registrar is not configured for this actor")
	ErrActorBindingInvalid       = errors.New("the binding requires a positive generation, a key thumbprint and a grant naming a person, a project scope and projects")
	ErrActorGrantBeyondAuthority = errors.New("the grant gives more than the registrar holds")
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

// RegisterActorBinding registers b for registrar. under is the policy registrar was checked with
// (registerUnder).
func (p *Provider) RegisterActorBinding(ctx context.Context, under *policy.Set, registrar string, b oauthstore.ActorBinding) (stored oauthstore.ActorBinding, err error) {
	if err := p.actorBindingForRegistrar(registrar, &b); err != nil {
		return oauthstore.ActorBinding{}, err
	}
	thumbprint, err := base64.RawURLEncoding.Strict().DecodeString(b.Thumbprint)
	if err != nil || len(thumbprint) != 32 || b.Person == "" || b.ProjectScope == "" || len(b.Projects) == 0 {
		return oauthstore.ActorBinding{}, ErrActorBindingInvalid
	}
	// The pilot's settings let its registrar grant one person one named project.
	pilot := p.exchange.ActorPilot
	if b.Person != pilot.Person || b.ProjectScope != oauthwire.ProjectScopeNamed || !slices.Equal(b.Projects, []string{pilot.Project}) {
		return oauthstore.ActorBinding{}, ErrActorGrantBeyondAuthority
	}
	var from string
	err = p.registerUnder(ctx, under, func(tx context.Context) error {
		var err error
		stored, from, err = p.store.RegisterActorBinding(tx, b, pilot.Principal())
		return err
	})
	if err == nil && from != "" {
		slog.Warn("broker: the actor binding's registration took the pilot's session name from its holder",
			"session", b.Session, "from", from, "generation", b.Generation)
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

func (p *Provider) isPilotExchange(principal, tokenType string) bool {
	return tokenType == oauthwire.SubjectTokenTypeGoogle && p.isActorPilot(principal)
}

// isPilotSubject reports whether a Google subject token names the pilot's account, as the Google
// provider's lookup reads it, before any provider decides on it.
func (p *Provider) isPilotSubject(tokenType string, subjectToken map[string]any) bool {
	pilot := p.exchange.ActorPilot
	return pilot != nil && tokenType == oauthwire.SubjectTokenTypeGoogle && subjectToken["email"] == pilot.Account
}

// actorBootstrap puts the grant of the pilot's live binding for the presented key in place of the
// grant the exchange decided from the settings, before the exchange checks that grant's person and
// projects, and holds the projects the request named to that grant alone. The mint transaction
// then locks the binding (lockActorBinding).
func (p *Provider) actorBootstrap(ctx context.Context, tokenType string, session *oauthstore.ExchangeSession, decided *oauthwire.Claims) (oauthstore.ActorBinding, error) {
	if !p.isPilotExchange(session.Principal, tokenType) {
		return oauthstore.ActorBinding{}, nil
	}
	pilot := p.exchange.ActorPilot
	if session.GetSubjectToken()["sub"] != pilot.Subject || decided.Session != pilot.Session || decided.Act != nil {
		return oauthstore.ActorBinding{}, actorBindingRefusal()
	}
	b, err := p.store.ActorBindingForSession(ctx, pilot.Session)
	if err != nil {
		return oauthstore.ActorBinding{}, actorBindingReadRefusal(err)
	}
	if !p.pilotHolds(b, session.GetDPoPJWKThumbprint()) {
		return oauthstore.ActorBinding{}, actorBindingRefusal()
	}
	// Registration stores only the setting's one project, so the parsed, sorted request list
	// equals the row's list exactly when it names that project.
	if asked := session.RequestedProjects; len(asked) > 0 && !slices.Equal(asked, b.Projects) {
		return oauthstore.ActorBinding{}, oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: its actor binding grants the projects %s, and the request named %s.",
			oauthwire.JoinProjects(b.Projects), oauthwire.JoinProjects(asked))
	}
	stampActorClaims(decided, b)
	return b, nil
}

// pilotHolds reports whether b binds the key jkt for the actor, registrar, owner and session the
// pilot's settings name.
func (p *Provider) pilotHolds(b oauthstore.ActorBinding, jkt string) bool {
	pilot := p.exchange.ActorPilot
	return b.ActorUID == pilot.ActorUID && b.Registrar == pilot.Registrar && b.Owner == pilot.Owner && b.Session == pilot.Session &&
		b.Thumbprint == jkt
}

// lockActorBinding locks the binding the mint read, in the mint transaction, and refuses the mint
// when an end took the binding since.
func (p *Provider) lockActorBinding(ctx context.Context, id string) (oauthstore.ActorBinding, error) {
	b, err := p.store.LockActorBinding(ctx, id)
	if err != nil {
		return oauthstore.ActorBinding{}, actorBindingReadRefusal(err)
	}
	return b, nil
}

func actorBindingReadRefusal(err error) error {
	if errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		return actorBindingRefusal()
	}
	return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
}

func actorBindingRefusal() error {
	return oauth2.ErrInvalidGrant.WithHint("No live actor binding matches the presented identity and key.")
}

func stampActorClaims(claims *oauthwire.Claims, b oauthstore.ActorBinding) {
	claims.Session, claims.Person, claims.ProjectScope, claims.Projects = b.Session, b.Person, b.ProjectScope, b.Projects
	claims.LegacyProject = ""
	if b.ProjectScope == oauthwire.ProjectScopeNamed && len(b.Projects) == 1 {
		claims.LegacyProject = b.Projects[0]
	}
	claims.ActorUID, claims.Owner, claims.BindingGeneration, claims.BindingID = b.ActorUID, b.Owner, b.Generation, b.ID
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
	ctx := accesscount.Track(r.Context())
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
	b, err := p.store.LiveActorBinding(ctx, id)
	if err != nil {
		p.writeError(ctx, w, nil, actorBindingReadRefusal(err))
		return
	}
	if !p.pilotHolds(b, checked.Thumbprint) || !b.Bootstrapped {
		p.writeError(ctx, w, nil, actorBindingRefusal())
		return
	}
	claims := oauthwire.Claims{Introspectors: p.exchange.introspectorsOf(pilot.Principal())}
	stampActorClaims(&claims, b)
	ask := func(ctx context.Context) error {
		expectProjects(ctx, claims.Projects)
		// A renewal presents no machine token, so no provider's decision asks whether the policy still
		// lists the pilot's account, as the trade that began the binding did (decide). A process that
		// started on a policy without the account has no entry of it, which is the same refusal.
		set, err := p.policySet(ctx)
		if err != nil {
			return err
		}
		if listing, listed := p.exchange.Registry.Policy().Listed(pilot.Principal()); !listed || !machineListed(set, listing) {
			return actorBindingRefusal()
		}
		if err := p.heldRefusal(ctx, claims.Person); err != nil {
			return err
		}
		return p.projectAccess(ctx, oauthwire.SubjectTokenTypeGoogle, pilot.Principal(), claims)
	}
	if err := ask(ctx); err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	at := p.exchange.lifetimeClock().Now()
	request, response, err := p.renewActorBinding(ctx, b.ID, checked.Thumbprint, claims, at, ask)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.tellPath(ctx, request, response, true); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	p.oauth.WriteAccessResponse(ctx, w, request, response)
}

func (p *Provider) renewActorBinding(ctx context.Context, id, jkt string, claims oauthwire.Claims, at time.Time, ask func(context.Context) error) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
	fail := func(err error) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
		return nil, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	tx, err := p.beginUnder(ctx, "", ask)
	if err != nil {
		return nil, nil, err
	}
	defer p.store.Rollback(tx)
	if err := p.holdAccess(tx, claims); err != nil {
		return nil, nil, err
	}
	b, err := p.lockActorBinding(tx, id)
	if err != nil {
		return nil, nil, err
	}
	client, err := p.store.GetClient(tx, oauthwire.ExchangeClientID)
	if err != nil {
		return fail(err)
	}
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username = p.exchange.ActorPilot.Principal(), p.exchange.ActorPilot.Principal()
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
	stateAuthority(response, request, claims)
	if err := p.store.Commit(tx); err != nil {
		return fail(err)
	}
	return request, response, nil
}
