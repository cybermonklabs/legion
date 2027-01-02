package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	hoauth2 "authelia.com/provider/oauth2/handler/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/legionclaim"
)

const delegationLifetime = 15 * time.Minute

func delegationRefusal(code, message string) *Refusal {
	return &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_grant", Code: code, Message: message}
}

func delegationProfile(form url.Values) *Refusal {
	invalid := func(field string) *Refusal {
		return &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_request", Code: oauthwire.DelegationRequestInvalid,
			Message: fmt.Sprintf("The %s field does not match the registered-session delegation profile.", field)}
	}
	for name, values := range form {
		if len(values) != 1 {
			return invalid(name)
		}
		switch name {
		case "grant_type", "client_id", "subject_token", FormSubjectTokenType, "actor_token", "actor_token_type", formRequestedTokenType, oauthwire.FormSession:
		default:
			return invalid(name)
		}
	}
	for _, field := range []struct{ name, value string }{
		{"grant_type", string(oauth2.GrantTypeTokenExchange)},
		{"client_id", oauthwire.ExchangeClientID},
		{FormSubjectTokenType, oauthwire.SubjectTokenTypeRegisteredSession},
	} {
		if form.Get(field.name) != field.value {
			return invalid(field.name)
		}
	}
	if !exchange.ValidSession(form.Get("subject_token")) || exchange.DaemonNamed(form.Get("subject_token")) {
		return invalid("subject_token")
	}
	if value, present := form["actor_token_type"]; present && value[0] != tokenTypeAccessToken {
		return invalid("actor_token_type")
	}
	if value, present := form[formRequestedTokenType]; present && value[0] != tokenTypeAccessToken {
		return invalid(formRequestedTokenType)
	}
	if value, present := form[oauthwire.FormSession]; present && value[0] != form.Get("subject_token") {
		return invalid(oauthwire.FormSession)
	}
	return nil
}

type exchangeAccessTokenHandler struct {
	*rfc8693.AccessTokenTypeHandler
}

func exchangeAccessTokenTypeFactory(config oauth2.Configurator, storage, strategy any) any {
	handler := compose.RFC8693AccessTokenTypeFactory(config, storage, strategy).(*rfc8693.AccessTokenTypeHandler)
	now := strategy.(*codeStrategy).accessTokenNow
	if now == nil {
		return &exchangeAccessTokenHandler{handler}
	}
	handler.CoreStrategy = accessTokenExchangeStrategy{CoreStrategy: handler.CoreStrategy, now: now, lifespan: handler.AccessTokenLifespan}
	return &accessTokenExchangeHandler{exchangeAccessTokenHandler: &exchangeAccessTokenHandler{handler}, now: now}
}

func (h *exchangeAccessTokenHandler) HandleTokenEndpointRequest(ctx context.Context, request oauth2.AccessRequester) error {
	form := request.GetRequestForm()
	if form.Get("actor_token_type") == tokenTypeAccessToken && form.Get(FormSubjectTokenType) != oauthwire.SubjectTokenTypeRegisteredSession {
		return oauth2.ErrInvalidRequest.WithHint("An access-token actor is accepted only beside a registered-session subject.")
	}
	return h.AccessTokenTypeHandler.HandleTokenEndpointRequest(ctx, request)
}

type accessTokenExchangeStrategy struct {
	hoauth2.CoreStrategy
	now      func() time.Time
	lifespan time.Duration
}

func (s accessTokenExchangeStrategy) GenerateAccessToken(ctx context.Context, request oauth2.Requester) (string, string, error) {
	request.GetSession().SetExpiresAt(oauth2.AccessToken, s.now().UTC().Add(s.lifespan))
	return s.CoreStrategy.GenerateAccessToken(ctx, request)
}

type accessTokenExchangeHandler struct {
	*exchangeAccessTokenHandler
	now func() time.Time
}

func (h *accessTokenExchangeHandler) PopulateTokenEndpointResponse(ctx context.Context, request oauth2.AccessRequester, response oauth2.AccessResponder) error {
	return h.exchangeAccessTokenHandler.PopulateTokenEndpointResponse(ctx, request, accessTokenResponder{AccessResponder: response, request: request, now: h.now})
}

type registeredSessionHandler struct {
	*rfc8693.ActorTokenValidationHandler
	registry          *identity.Registry
	store             *oauthstore.Store
	exchangeFromRoles bool

	introspectorsOf func(principal string) []string
}

func (c ExchangeConfig) registeredSessionTypeFactory(_ oauth2.Configurator, storage, _ any) any {
	return &registeredSessionHandler{ActorTokenValidationHandler: &rfc8693.ActorTokenValidationHandler{}, registry: c.Registry, store: storage.(*oauthstore.Store), introspectorsOf: c.introspectorsOf, exchangeFromRoles: c.ExchangeFromRoles}
}

func (h *registeredSessionHandler) HandleTokenEndpointRequest(ctx context.Context, request oauth2.AccessRequester) error {
	if request.GetRequestForm().Get(FormSubjectTokenType) != oauthwire.SubjectTokenTypeRegisteredSession {
		return nil
	}
	prior, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		return oauth2.ErrServerError.WithDebug("The registered-session trade has no exchange session.")
	}
	actor := prior.GetActorToken()
	token, read := restoredActorToken(prior, actor)
	entry, account, ok := delegationDaemon(h.registry, token)
	if !read || !ok {
		return delegationRefusal(oauthwire.DelegationActorNotADaemon, "The actor must be the current entry's own live ordinary Legion daemon token.")
	}
	name := request.GetRequestForm().Get("subject_token")
	evidence, found, err := h.store.ReadDelegationRegistration(ctx, name, account)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if !found {
		return delegationRefusal(oauthwire.DelegationSubjectNotRegistered, "This daemon's account has no permanent registration of the subject session.")
	}
	if evidence == nil {
		return delegationRefusal(oauthwire.DelegationSubjectEvidenceMissing, "Register this session again with a verified pod token: its permanent registration has no verified pod account and issuer.")
	}
	verified := evidence.Account
	principal := h.registry.PodPrincipal(verified)
	subject, listed := h.registry.Policy().Listed(principal)
	if !listed || principal == "" {
		return delegationRefusal(oauthwire.DelegationSubjectAccountUnlisted, "No current exchange entry lists the subject's verified pod account.")
	}
	if err := issuerNamed(h.registry, verified, evidence.Issuer); err != nil {
		return delegationRefusal(oauthwire.DelegationSubjectIssuerNotNamed,
			fmt.Sprintf("The subject's current entry does not take a pod token of the issuer that verified its registration: %s.", err))
	}
	_, projects, _ := h.registry.Policy().MappedProjects(principal)
	if len(projects) != 1 || projects[0] != entry.Project || subject.Job.Listed() && subject.Job.Scope() != exchange.ProjectScopeNamed {
		return delegationRefusal(oauthwire.DelegationSubjectProjectMismatch, "The verified subject account's current project differs from the daemon's project.")
	}
	if h.exchangeFromRoles && subject.Person != token.claims.Person && false {
		return delegationRefusal(oauthwire.DelegationSubjectProjectMismatch, "The verified subject account's current entry acts for another person than the daemon's token, which acts for the owner Dispatch names of the daemon's project.")
	}
	if _, err := subject.Session.Resolve(name, principal); err != nil {
		return delegationRefusal(oauthwire.DelegationSubjectSessionMismatch, fmt.Sprintf("The subject session was refused: %s.", err))
	}
	session := oauthstore.NewExchangeSession()
	session.SetDPoPJWKThumbprint(prior.GetDPoPJWKThumbprint())
	session.Origin = prior.Origin
	session.SetActorToken(actor)
	session.SetSubjectToken(map[string]any{"sub": name, "may_act": map[string]any{"sub": token.subject}})
	session.Subject, session.Username = name, principal
	session.Principal, session.Registrar = principal, account
	session.VerifiedIssuer = evidence.Issuer
	session.DelegatingSession = string(entry.Session)
	session.AccessLifetime = delegationLifetime
	service := ""
	if subject.Person == "" {
		service = verified
	}
	session.Decided = oauthwire.Claims{
		Session: name, Person: subject.Person, Service: service,
		ProjectScope: oauthwire.ProjectScopeDelegated, Projects: []string{entry.Project},
		Introspectors: h.introspectorsOf(principal), LegionOwner: legionOwner(h.registry, token.subject),
	}
	session.SetClaims(session.Decided)
	request.SetSession(session)
	return nil
}

// delegationActorToken is what the registered-session profile judges an actor token by: the
// library's own fields of the token (its subject, its client and the scopes it was granted) and the
// broker's claims on its session, read through the one reader (oauthstore.ExchangeSession.Claims).
type delegationActorToken struct {
	subject  string
	clientID string
	scopes   oauth2.Arguments
	claims   oauthwire.Claims
}

// podsOf is the pod provider whose issuer the URL issuer is (identity.Registry.PodsOf), or, for a
// URL no pod provider names, the first pod provider, the Kubernetes one, whose rule then judges
// that URL. It is nil only on a broker that serves no pod provider.
func podsOf(registry *identity.Registry, issuer string) identity.PodProvider {
	if pods, ok := registry.PodsOf(issuer); ok {
		return pods
	}
	return registry.Pods()
}

// issuerNamed reports whether the current entry of the verified pod account takes a pod token of
// the issuer whose URL a registration's evidence recorded, by the rule of that issuer's provider
// (podsOf).
func issuerNamed(registry *identity.Registry, account, issuer string) error {
	pods := podsOf(registry, issuer)
	if pods == nil {
		return errors.New("this broker serves no pod provider")
	}
	return pods.IssuerNamed(account, issuer)
}

// restoredActorToken reads the actor token the library restored into session, the trade's own
// session, with actor the claims map the library built of it, which alone holds the token's client
// and granted scopes. It is false where a claim on the session does not read in the form the broker
// writes it in (*oauthwire.ClaimsError): such a token is no daemon's, rather than one whose
// malformed claim reads as absent.
func restoredActorToken(session *oauthstore.ExchangeSession, actor map[string]any) (delegationActorToken, bool) {
	claims, err := session.Claims()
	if err != nil {
		return delegationActorToken{}, false
	}
	token := delegationActorToken{subject: session.GetSubject(), claims: claims}
	token.clientID, _ = actor["client_id"].(string)
	switch value := actor["scope"].(type) {
	case oauth2.Arguments:
		token.scopes = value
	case []string:
		token.scopes = value
	}
	return token, true
}

// delegationActorTokenOf reads an introspected actor token (delegationActor): false for none, for
// one whose session is no exchange session, and for one whose claims do not read in the form the
// broker writes them in.
func delegationActorTokenOf(request oauth2.AccessRequester) (delegationActorToken, bool) {
	if request == nil {
		return delegationActorToken{}, false
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok || session.DefaultSession == nil {
		return delegationActorToken{}, false
	}
	claims, err := session.Claims()
	if err != nil {
		return delegationActorToken{}, false
	}
	return delegationActorToken{
		subject: session.GetSubject(), clientID: request.GetClient().GetID(), scopes: request.GetGrantedScopes(), claims: claims,
	}, true
}

// delegationDaemon reports whether token is the current entry's own ordinary Legion daemon token
// (its callers have already found it live): its subject the daemon's pod account, listed for one
// project under the daemon's session name; its claims the named token of that session for that one
// project and that entry's person, with no service, act, cut, machine, run, launcher credential or
// Dispatch scopes; and the exchange client's legion-status scope alone.
func delegationDaemon(registry *identity.Registry, token delegationActorToken) (entry exchange.Listing, account string, ok bool) {
	principal := token.subject
	account, prefixed := strings.CutPrefix(principal, "account:")
	if !prefixed || account == "" || registry.PodPrincipal(account) != principal {
		return exchange.Listing{}, "", false
	}
	entry, ok = legionDaemonEntry(registry, principal)
	if !ok {
		return exchange.Listing{}, "", false
	}
	claims := token.claims
	if token.clientID != oauthwire.ExchangeClientID || claims.Session != string(entry.Session) || claims.ProjectScope != oauthwire.ProjectScopeNamed ||
		!slices.Equal(claims.Projects, []string{entry.Project}) || claims.Person != entry.Person {
		return exchange.Listing{}, "", false
	}
	if !token.scopes.ExactOne(oauthwire.ScopeLegionStatus) {
		return exchange.Listing{}, "", false
	}
	if claims.Act != nil || claims.AsOf != "" || claims.Machine != "" || claims.CI != nil || claims.CredentialID != "" ||
		claims.DispatchScopes != nil || claims.Service != "" {
		return exchange.Listing{}, "", false
	}
	return entry, account, true
}

func legionDaemonEntry(registry *identity.Registry, principal string) (exchange.Listing, bool) {
	entry, listed := registry.Policy().Listed(principal)
	return entry, listed && entry.Project != "" && string(entry.Session) == oauthwire.LegionDaemonSessionPrefix+entry.Project && !entry.Job.Listed()
}

func legionOwner(registry *identity.Registry, daemon string) string {
	entry, ok := legionDaemonEntry(registry, daemon)
	if !ok {
		return ""
	}
	return "legion-" + legionclaim.ProjectToken(entry.Project)
}

// legionOwnerOf is legionOwner of daemon for a session over projects, and "" under a role front
// that decides the exchange family (ExchangeConfig.ExchangeFromRoles) where the daemon's entry is
// of another project than the session's one project, so that entry never names another project's
// daemon as the session's owner.
func legionOwnerOf(config ExchangeConfig, daemon string, projects []string) string {
	owner := legionOwner(config.Registry, daemon)
	if !config.ExchangeFromRoles || owner == "" {
		return owner
	}
	if entry, _ := legionDaemonEntry(config.Registry, daemon); !slices.Equal(projects, []string{entry.Project}) {
		return ""
	}
	return owner
}

func (p *Provider) delegationActor(ctx context.Context, token string) (oauth2.AccessRequester, error) {
	if token == "" || p.strategy.Enigma.Validate(ctx, token) != nil {
		return nil, nil
	}
	kind, request, err := p.oauth.IntrospectToken(ctx, token, oauth2.AccessToken, oauthstore.NewExchangeSession())
	if err != nil {
		if notLive(err) {
			return nil, nil
		}
		return nil, brokerFailure(err)
	}
	if kind != oauth2.AccessToken {
		return nil, nil
	}
	return request, nil
}

func (p *Provider) delegationGrant(w http.ResponseWriter, r *http.Request) {
	ctx := accesscount.Track(r.Context())
	actor, err := p.delegationActor(ctx, r.PostForm.Get("actor_token"))
	if err != nil {
		p.writeDelegationError(w, r, nil, nil, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if invalid := delegationProfile(r.PostForm); invalid != nil {
		p.writeDelegationError(w, r, nil, actor, false, invalid)
		return
	}
	token, read := delegationActorTokenOf(actor)
	if _, _, ok := delegationDaemon(p.exchange.Registry, token); !read || !ok {
		p.writeDelegationError(w, r, nil, actor, false,
			delegationRefusal(oauthwire.DelegationActorNotADaemon, "The actor must be the current entry's own live ordinary Legion daemon token."))
		return
	}
	if r.PostForm.Get("actor_token_type") == "" {
		p.writeDelegationError(w, r, nil, actor, false, &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_request", Code: oauthwire.DelegationRequestInvalid,
			Message: "The actor_token_type field must name an access token when actor_token is present."})
		return
	}
	if len(r.Header.Values(oauthwire.HeaderDPoPHolder)) != 0 {
		p.writeDelegationError(w, r, nil, actor, false, &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_request", Code: oauthwire.DelegationRequestInvalid,
			Message: "The DPoP-Holder header is not part of registered-session delegation; use the daemon token's own key."})
		return
	}
	if err := p.reserveSessions(ctx); err != nil {
		p.writeDelegationError(w, r, nil, actor, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	request, err := p.oauth.NewAccessRequest(ctx, r, oauthstore.NewExchangeSession())
	noteClient(ctx, request)
	if err != nil {
		p.writeDelegationError(w, r, request, actor, false, err)
		return
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok || session.DelegatingSession == "" {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithDebug("The registered-session handler made no delegation decision."))
		return
	}
	expectProjects(ctx, session.Decided.Projects)
	if err := p.heldRefusal(ctx, session.Decided.Person); err != nil {
		if refused := oauth2.ErrorToRFC6749Error(err); refused.ErrorField == oauthwire.MembershipHeld {
			err = delegationRefusal(oauthwire.DelegationSubjectHeld, refused.GetDescription())
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	if err := p.projectAccess(ctx, oauthwire.SubjectTokenTypeRegisteredSession, session.Principal, session.Decided); err != nil {
		if errors.Is(err, projectaccess.ErrNotVisible) || errors.Is(err, projectaccess.ErrListRequired) {
			err = delegationRefusal(oauthwire.DelegationSubjectProjectUnseen,
				fmt.Sprintf("The subject's person %s cannot see %s, the project of its current entry.", session.Decided.Person, strings.Join(session.Decided.Projects, " ")))
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	session.StartAccessLifetime(p.exchange.lifetimeClock().Now())
	txCtx, err := p.store.BeginTX(ctx)
	if err != nil {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = p.store.Rollback(txCtx)
		}
	}()
	actorSignature := p.strategy.AccessTokenSignature(ctx, r.PostForm.Get("actor_token"))
	if err := p.store.HoldDelegationActor(txCtx, actorSignature); err != nil {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if err := p.holdAccess(txCtx, session.Decided); err != nil {
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	if err := p.store.LockDelegationActor(txCtx, actorSignature); err != nil {
		if errors.Is(err, oauth2.ErrNotFound) {
			err = delegationRefusal(oauthwire.DelegationActorNotADaemon, "The actor's own Legion daemon token is no longer live.")
			actor = nil
		} else {
			err = oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	locked, found, err := p.store.LockDelegationRegistration(txCtx, session.Subject, session.Registrar)
	if err != nil {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if !found || locked == nil || p.exchange.Registry.PodPrincipal(locked.Account) != session.Principal || locked.Issuer != session.VerifiedIssuer {
		p.writeDelegationError(w, r, request, actor, true,
			oauth2.ErrTemporarilyUnavailable.WithHint("The subject's permanent registration changed during delegation; try again."))
		return
	}
	response, err := p.oauth.NewAccessResponse(txCtx, request)
	if err != nil {
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	take, fixed, err := p.claimSession(txCtx, session, session.Decided, "", "", "", false)
	if err != nil {
		if errors.Is(err, oauthstore.ErrSessionHeld) {
			err = delegationRefusal(oauthwire.DelegationSubjectNameHeld, "The subject session name is held or reserved by another principal under the ordinary session-name claim rule.")
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	logSessionClaim(session.Decided.Session, session.Principal, session.Registrar, "", take, fixed)
	stateAuthority(response, request, session.Decided)
	p.tellLogin(ctx, session.Decided)
	p.oauth.WriteAccessResponse(ctx, w, request, response)
}

// delegationActorName is the name a delegation refusal's line gives its actor once the request's
// proof is checked: the actor token's session, or "unverified" for a token whose claims do not read,
// that names no session, or that names a daemon's session its listed entry does not hold.
func (p *Provider) delegationActorName(actor oauth2.AccessRequester) string {
	token, read := delegationActorTokenOf(actor)
	name := token.claims.Session
	if !read || name == "" {
		return "unverified"
	}
	if exchange.DaemonNamed(name) {
		principal := token.subject
		entry, listed := p.exchange.Registry.Policy().Listed(principal)
		if !listed || entry.Project == "" || string(entry.Session) != name || name != oauthwire.LegionDaemonSessionPrefix+entry.Project {
			return "unverified"
		}
	}
	return name
}

func (p *Provider) writeDelegationError(w http.ResponseWriter, r *http.Request, request, actor oauth2.AccessRequester, proofChecked bool, err error) {
	ctx := r.Context()
	var refused *Refusal
	isRefusal := errors.As(err, &refused)
	rfc := oauth2.ErrorToRFC6749Error(err)
	name := "unverified"
	if actor != nil && rfc.ErrorField != "invalid_dpop_proof" && (isRefusal || rfc.CodeField < http.StatusInternalServerError || proofChecked) {
		if !proofChecked {
			proofs := r.Header.Values("DPoP")
			var proofErr error
			if len(proofs) != 1 || proofs[0] == "" {
				proofErr = oauth2.ErrInvalidDPoPProof.WithHint("The delegation request requires one DPoP proof.")
			} else {
				proof, checkErr := p.holderProofs.ValidateDPoPProof(ctx, r.Method, oauth2.RequestURL(r), proofs[0], p.holderNonce)
				proofErr = checkErr
				if checkErr == nil {
					bound, _ := actor.GetSession().(oauth2.DPoPBoundSession)
					if bound == nil || bound.GetDPoPJWKThumbprint() == "" || bound.GetDPoPJWKThumbprint() != proof.Thumbprint {
						proofErr = oauth2.ErrInvalidDPoPProof.WithHint("The DPoP proof key does not match the actor token's key.")
					}
				}
			}
			if proofErr != nil {
				err, isRefusal = proofErr, false
				rfc = oauth2.ErrorToRFC6749Error(err)
			} else {
				proofChecked = true
			}
		}
		if proofChecked {
			name = p.delegationActorName(actor)
		}
	}
	code := rfc.ErrorField
	if isRefusal {
		code = refused.Code
	}
	if errors.Is(err, oauthstore.ErrUnstorableText) {
		code = "REQUEST_INVALID"
	}
	slog.Warn("broker: registered-session delegation refused", "code", code, "actor", name, "subject", DelegationLogSubject(r.PostForm))
	if isRefusal {
		WriteRefusal(w, refused)
		return
	}
	p.writeError(ctx, w, request, err)
}

func DelegationLogSubject(form url.Values) string {
	types := form[FormSubjectTokenType]
	if len(types) != 1 || types[0] != oauthwire.SubjectTokenTypeRegisteredSession {
		return "unavailable"
	}
	if subject := form.Get("subject_token"); exchange.ValidSession(subject) && !exchange.DaemonNamed(subject) {
		return subject
	}
	return "invalid"
}
