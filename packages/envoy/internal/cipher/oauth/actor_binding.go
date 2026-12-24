package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

var (
	ErrActorRegistrarNotAllowed = errors.New("the registrar is not configured for this actor")
	ErrActorBindingInvalid      = errors.New("the binding requires a positive generation and a key thumbprint")
)

var actorRoleName = regexp.MustCompile(`^[a-z][a-z0-9-]{0,127}$`)
var actorSessionName = regexp.MustCompile(`^[A-Za-z0-9_-]{1,256}$`)

func (p *Provider) actorBindingForRegistrar(registrar string, b *oauthstore.ActorBinding) error {
	if configured, ok := p.exchange.ActorRegistrars[registrar]; ok {
		if b.ActorUID == "" || len(b.ActorUID) > 256 || strings.TrimSpace(b.ActorUID) != b.ActorUID {
			return ErrActorBindingInvalid
		}
		b.Registrar, b.Owner = registrar, configured.Owner
		switch b.CredentialKind {
		case "launcher":
			if b.Session != "" || b.Role != "" || b.LauncherGeneration != 0 {
				return ErrActorBindingInvalid
			}
			b.Session = fmt.Sprintf("legion-launcher-%x", sha256.Sum256([]byte(b.Owner+"\x00"+b.ActorUID)))
		case "role":
			if !actorRoleName.MatchString(b.Role) || !actorSessionName.MatchString(b.Session) ||
				strings.HasPrefix(b.Session, "legion-launcher-") || b.LauncherGeneration <= 0 || b.LauncherGeneration > 1<<53-1 {
				return ErrActorBindingInvalid
			}
			b.CredentialProjects = []string{configured.Project}
		default:
			return ErrActorBindingInvalid
		}
	} else {
		pilot := p.exchange.ActorPilot
		if pilot == nil || pilot.Registrar != registrar || pilot.ActorUID != b.ActorUID || pilot.Session != b.Session ||
			b.CredentialKind != "" || b.Role != "" || b.LauncherGeneration != 0 {
			return ErrActorRegistrarNotAllowed
		}
		b.Registrar, b.Owner = registrar, pilot.Owner
	}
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
	return p.store.RegisterActorBinding(ctx, b)
}

func (p *Provider) EndActorBinding(ctx context.Context, registrar string, b oauthstore.ActorBinding) error {
	if err := p.actorBindingForRegistrar(registrar, &b); err != nil {
		return err
	}
	return p.store.EndActorBinding(ctx, b)
}

func (p *Provider) isPilotExchange(principal, tokenType string) bool {
	pilot := p.exchange.ActorPilot
	return pilot != nil && tokenType == oauthwire.SubjectTokenTypeGoogle && principal == pilot.Principal()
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
	if err != nil || b.ActorUID != pilot.ActorUID || b.Registrar != pilot.Registrar || b.Owner != pilot.Owner ||
		b.Thumbprint != jkt || b.BootstrapRoute == "actor" || !bindingLive(b, p.exchange.lifetimeClock().Now()) {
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
		claims.BootstrapRoute = b.BootstrapRoute
		if b.CredentialKind == "launcher" || b.CredentialKind == "role" {
			claims.BindingKind = b.CredentialKind
		}
	}
}

func (p *Provider) trackActorResponse(ctx context.Context, b oauthstore.ActorBinding, response oauth2.AccessResponder) error {
	if err := p.store.TrackActorToken(ctx, b, p.strategy.AccessTokenSignature(ctx, response.GetAccessToken()), b.BootstrapRoute); err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	response.SetExtra("binding_id", b.ID)
	response.SetExtra("owner", b.Owner)
	response.SetExtra("binding_generation", b.Generation)
	if b.CredentialKind == "launcher" || b.CredentialKind == "role" {
		response.SetExtra("binding_kind", b.CredentialKind)
	}
	return nil
}

// MintActorBootstrap is called only by the dedicated listener after verifying the actor assertion.
func (p *Provider) MintActorBootstrap(w http.ResponseWriter, r *http.Request, target, uid string) {
	p.exchangeActorProof(w, r, target, uid, "")
}

// RenewActorBinding requires a new proof of the first-bound key for this binding's URL.
// It never accepts an actor assertion or requires an identity token.
func (p *Provider) RenewActorBinding(w http.ResponseWriter, r *http.Request, target, id string) {
	if len(r.Header.Values(oauthwire.ActorBootstrapHeader)) != 0 || len(r.Header.Values("Authorization")) != 0 {
		p.writeError(r.Context(), w, nil, actorBindingRefusal())
		return
	}
	p.exchangeActorProof(w, r, target, "", id)
}

func (p *Provider) exchangeActorProof(w http.ResponseWriter, r *http.Request, target, uid, id string) {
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
	request, response, err := p.mintActorBinding(ctx, uid, id, checked.Thumbprint)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	p.oauth.WriteAccessResponse(ctx, w, request, response)
}

func bindingLive(b oauthstore.ActorBinding, at time.Time) bool {
	return b.ExpiresAt == nil || at.Before(*b.ExpiresAt)
}

// bindingClaims reads the narrow credential policy of the registered generation.
func (p *Provider) bindingClaims(b oauthstore.ActorBinding) (string, oauthwire.Claims, error) {
	switch b.CredentialKind {
	case "launcher":
		// A launcher is not a session and must not inherit any session grant.
		if b.CredentialPerson == "" && len(b.CredentialProjects) == 0 {
			if strings.HasPrefix(b.Session, "legion-launcher-") {
				registrar, ok := p.exchange.ActorRegistrars[b.Registrar]
				if !ok || registrar.Owner != b.Owner {
					return "", oauthwire.Claims{}, actorBindingRefusal()
				}
				principal := "kubernetes:" + b.Registrar
				return principal, oauthwire.Claims{Introspectors: []string{principal}}, nil
			}
			return "actor/" + b.ActorUID, oauthwire.Claims{}, nil
		}
	case "role":
		registrar, ok := p.exchange.ActorRegistrars[b.Registrar]
		if ok && registrar.Owner == b.Owner && b.CredentialPerson == "" && actorSessionName.MatchString(b.Session) &&
			len(b.CredentialProjects) == 1 && b.CredentialProjects[0] == registrar.Project {
			return "actor/" + b.ActorUID, oauthwire.Claims{Session: b.Session,
				Projects: b.CredentialProjects, ProjectScope: oauthwire.ProjectScopeNamed}, nil
		}
	case "session":
		if b.Session != "" && b.CredentialPerson != "" && oauthwire.ValidProjects(b.CredentialProjects) == nil {
			return "actor/" + b.ActorUID, oauthwire.Claims{Session: b.Session, Person: b.CredentialPerson,
				Projects: b.CredentialProjects, ProjectScope: oauthwire.ProjectScopeNamed}, nil
		}
	case "":
		// Pre-bootstrap registrations came only from the configured Google pilot. Read its
		// reviewed grant, without permitting another registrar or another session to inherit it.
		pilot := p.exchange.ActorPilot
		if pilot != nil && b.Session != "" && b.Session == pilot.Session && b.ActorUID == pilot.ActorUID &&
			b.Registrar == pilot.Registrar && b.Owner == pilot.Owner {
			return pilot.Principal(), oauthwire.Claims{Session: pilot.Session, Person: pilot.Person, ProjectScope: oauthwire.ProjectScopeNamed,
				Projects: []string{pilot.Project}, LegacyProject: pilot.Project, Introspectors: p.exchange.introspectorsOf(pilot.Principal())}, nil
		}
	}
	return "", oauthwire.Claims{}, actorBindingRefusal()
}

func (p *Provider) mintActorBinding(ctx context.Context, uid, id, jkt string) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
	fail := func(err error) (oauth2.AccessRequester, oauth2.AccessResponder, error) {
		return nil, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return fail(err)
	}
	defer p.store.Rollback(tx)
	var b oauthstore.ActorBinding
	if uid != "" {
		b, err = p.store.ActorBindingForProof(tx, uid, jkt)
	} else {
		b, err = p.store.ActorBindingForRenewal(tx, id)
	}
	if err != nil && !errors.Is(err, oauthstore.ErrActorBindingUnavailable) {
		return fail(err)
	}
	at := p.exchange.lifetimeClock().Now()
	// A role's first proof-bound mint is a renewal of the daemon's registration,
	// not an actor bootstrap. The store has already locked its live parent.
	validRoute := b.CredentialKind == "role" && uid == "" ||
		b.CredentialKind != "role" && b.Bootstrapped == (uid == "")
	if err != nil || !bindingLive(b, at) || b.Thumbprint != jkt || !validRoute {
		return nil, nil, actorBindingRefusal()
	}
	if uid != "" {
		b.BootstrapRoute = "actor"
	}
	principal, claims, err := p.bindingClaims(b)
	if err != nil {
		return nil, nil, err
	}
	if err := p.heldRefusal(tx, claims.Person); err != nil {
		return nil, nil, err
	}
	if err := p.projectAccess(tx, oauthwire.SubjectTokenTypeGoogle, principal, claims); err != nil {
		return nil, nil, err
	}
	client, err := p.store.GetClient(tx, oauthwire.ExchangeClientID)
	if err != nil {
		return fail(err)
	}
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username = principal, principal
	stampActorClaims(&claims, b)
	session.SetClaims(claims)
	session.SetDPoPJWKThumbprint(jkt)
	expiry := at.Add(p.accessLifetime)
	if b.ExpiresAt != nil && b.ExpiresAt.Before(expiry) {
		expiry = *b.ExpiresAt
	}
	session.SetExpiresAt(oauth2.AccessToken, expiry)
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
