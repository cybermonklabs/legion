package oauth

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"authelia.com/provider/oauth2/handler/rfc8693"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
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

// access-token actors are registered on the client for this profile alone. The library's client
// registration cannot express a permitted pair of actor and subject types.
type exchangeAccessTokenHandler struct {
	*rfc8693.AccessTokenTypeHandler
}

func exchangeAccessTokenTypeFactory(config oauth2.Configurator, storage, strategy any) any {
	return &exchangeAccessTokenHandler{compose.RFC8693AccessTokenTypeFactory(config, storage, strategy).(*rfc8693.AccessTokenTypeHandler)}
}

func (h *exchangeAccessTokenHandler) HandleTokenEndpointRequest(ctx context.Context, request oauth2.AccessRequester) error {
	form := request.GetRequestForm()
	if form.Get("actor_token_type") == tokenTypeAccessToken && form.Get(FormSubjectTokenType) != oauthwire.SubjectTokenTypeRegisteredSession {
		return oauth2.ErrInvalidRequest.WithHint("An access-token actor is accepted only beside a registered-session subject.")
	}
	return h.AccessTokenTypeHandler.HandleTokenEndpointRequest(ctx, request)
}

type registeredSessionHandler struct {
	*rfc8693.ActorTokenValidationHandler
	registry *identity.Registry
	store    *oauthstore.Store
	// introspectorsOf is ExchangeConfig.introspectorsOf: the accounts BROKER_EXCHANGE_INTROSPECTORS
	// binds an entry to, which a delegated token of that entry's subject carries as its own trade's
	// token would.
	introspectorsOf func(principal string) string
}

func (c ExchangeConfig) registeredSessionTypeFactory(_ oauth2.Configurator, storage, _ any) any {
	return &registeredSessionHandler{ActorTokenValidationHandler: &rfc8693.ActorTokenValidationHandler{}, registry: c.Registry, store: storage.(*oauthstore.Store), introspectorsOf: c.introspectorsOf}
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
	entry, account, ok := delegationDaemon(h.registry, actor)
	if !ok {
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
	// The listing is the pod provider's, so only the issuer can be refused here.
	if err := h.registry.Pods().IssuerNamed(verified, evidence.Issuer); err != nil {
		return delegationRefusal(oauthwire.DelegationSubjectIssuerNotNamed,
			fmt.Sprintf("The subject's current entry does not take a pod token of the issuer that verified its registration: %s.", err))
	}
	_, projects, _ := h.registry.Policy().MappedProjects(principal)
	if len(projects) != 1 || projects[0] != entry.Project || subject.Job.Listed() && subject.Job.Scope() != exchange.ProjectScopeNamed {
		return delegationRefusal(oauthwire.DelegationSubjectProjectMismatch, "The verified subject account's current project differs from the daemon's project.")
	}
	if _, err := exchange.ResolveSession(subject.Session, name, principal); err != nil {
		return delegationRefusal(oauthwire.DelegationSubjectSessionMismatch, fmt.Sprintf("The subject session was refused: %s.", err))
	}
	// Restoring the actor's row populated prior with its claims. None of those claims is the
	// subject's authority; only the inherited proof binding and the verified actor record survive.
	session := oauthstore.NewExchangeSession()
	session.SetDPoPJWKThumbprint(prior.GetDPoPJWKThumbprint())
	session.SetActorToken(actor)
	session.SetSubjectToken(map[string]any{"sub": name, "may_act": map[string]any{"sub": actor["sub"]}})
	session.Subject, session.Username = name, principal
	session.Principal, session.Registrar = principal, account
	session.VerifiedIssuer = evidence.Issuer
	session.DelegatingSession = entry.Session
	session.AccessLifetime = delegationLifetime
	session.Extra[ClaimSession] = name
	session.Extra[ClaimPerson] = subject.Person
	service := ""
	if subject.Person == "" {
		service = verified
	}
	session.Extra[ClaimService] = service
	session.Extra[ClaimProjectScope] = oauthwire.ProjectScopeDelegated
	session.Extra[ClaimProjects] = entry.Project
	// The subject entry's binding goes with the token, so only the listed callers that entry is
	// bound to read it back (IntrospectAs), as for a token the subject traded for itself.
	if bound := h.introspectorsOf(principal); bound != "" {
		session.Extra[ClaimIntrospectors] = bound
	}
	request.SetSession(session)
	return nil
}

func delegationDaemon(registry *identity.Registry, claims map[string]any) (entry exchange.Listing, account string, ok bool) {
	principal, _ := claims["sub"].(string)
	account, prefixed := strings.CutPrefix(principal, "account:")
	if !prefixed || account == "" || registry.PodPrincipal(account) != principal {
		return exchange.Listing{}, "", false
	}
	entry, listed := registry.Policy().Listed(principal)
	if !listed || entry.Project == "" || entry.Session != oauthwire.LegionDaemonSessionPrefix+entry.Project || entry.Job.Listed() {
		return exchange.Listing{}, "", false
	}
	if claims["client_id"] != oauthwire.ExchangeClientID || claims[ClaimSession] != entry.Session || claims[ClaimProjectScope] != oauthwire.ProjectScopeNamed || claims[ClaimProjects] != entry.Project || claims[ClaimPerson] != entry.Person {
		return exchange.Listing{}, "", false
	}
	var scopes oauth2.Arguments
	switch value := claims["scope"].(type) {
	case oauth2.Arguments:
		scopes = value
	case []string:
		scopes = value
	}
	if !scopes.ExactOne(oauthwire.ScopeLegionStatus) {
		return exchange.Listing{}, "", false
	}
	for _, name := range []string{"act", ClaimAsOf, ClaimMachine, oauthwire.ClaimCI, "sign_in", oauthwire.ExtraCredentialID, oauthwire.ExtraDispatchScopes} {
		if _, present := claims[name]; present {
			return exchange.Listing{}, "", false
		}
	}
	if service, _ := claims[ClaimService].(string); service != "" {
		return exchange.Listing{}, "", false
	}
	return entry, account, true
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

func actorClaims(request oauth2.AccessRequester) map[string]any {
	if request == nil {
		return nil
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok || session.DefaultSession == nil {
		return nil
	}
	claims := session.AccessTokenClaimsMap()
	claims["client_id"] = request.GetClient().GetID()
	claims["scope"] = request.GetGrantedScopes()
	return claims
}

func (p *Provider) delegationGrant(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	actor, err := p.delegationActor(ctx, r.PostForm.Get("actor_token"))
	if err != nil {
		p.writeDelegationError(w, r, nil, nil, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if invalid := delegationProfile(r.PostForm); invalid != nil {
		p.writeDelegationError(w, r, nil, actor, false, invalid)
		return
	}
	if _, _, ok := delegationDaemon(p.exchange.Registry, actorClaims(actor)); !ok {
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
	if err := p.heldRefusal(ctx, personOf(session)); err != nil {
		if refused := oauth2.ErrorToRFC6749Error(err); refused.ErrorField == oauthwire.MembershipHeld {
			err = delegationRefusal(oauthwire.DelegationSubjectHeld, refused.GetDescription())
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	if err := p.projectAccess(ctx, oauthwire.SubjectTokenTypeRegisteredSession, session); err != nil {
		if errors.Is(err, projectaccess.ErrNotVisible) || errors.Is(err, projectaccess.ErrListRequired) {
			err = delegationRefusal(oauthwire.DelegationSubjectProjectUnseen,
				fmt.Sprintf("The subject's person %s cannot see %s, the project of its current entry.", personOf(session), session.Extra[ClaimProjects]))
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
	if err := p.store.LockDelegationActor(txCtx, p.strategy.AccessTokenSignature(ctx, r.PostForm.Get("actor_token"))); err != nil {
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
	// A delegated grant meets the ordinary claim: the enrolled-key rule is offered to a machine's
	// own personless trade alone (enrolledKeyOffered).
	take, fixed, err := p.claimSession(txCtx, session, "", "")
	if err != nil {
		if errors.Is(err, oauthstore.ErrSessionHeld) {
			err = delegationRefusal(oauthwire.DelegationSubjectNameHeld, "The subject session name is held or reserved by another principal under the ordinary session-name claim rule.")
		}
		p.writeDelegationError(w, r, request, actor, true, err)
		return
	}
	// Only the locked subject claim proves a generation. The daemon's binding and the
	// subject account's configured person are not evidence of the subject's personal binding.
	if take.BindingID != "" {
		signature := p.strategy.AccessTokenSignature(txCtx, response.GetAccessToken())
		if err := p.store.RecordAccessTokenBinding(txCtx, signature, false, take.BindingID, nil); err != nil {
			p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		}
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeDelegationError(w, r, request, actor, true, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	logSessionClaim(session, take, fixed)
	p.oauth.WriteAccessResponse(ctx, w, request, response)
}

func (p *Provider) delegationActorName(actor oauth2.AccessRequester) string {
	claims := actorClaims(actor)
	name, _ := claims[ClaimSession].(string)
	if name == "" {
		return "unverified"
	}
	if exchange.DaemonNamed(name) {
		principal, _ := claims["sub"].(string)
		entry, listed := p.exchange.Registry.Policy().Listed(principal)
		if !listed || entry.Project == "" || entry.Session != name || name != oauthwire.LegionDaemonSessionPrefix+entry.Project {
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
			// Earlier library and profile refusals never reach the binding phase. Authenticate
			// the proof only for this refusal's attribution, without trusting a session string.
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

// DelegationLogSubject is the subject a registered-session delegation's refusal line names for
// form: the session form names under the registered-session subject type when it is a valid
// session name and no daemon's, "invalid" for any other name under that type, and "unavailable"
// when form names no such subject, so a line never carries token bytes.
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
