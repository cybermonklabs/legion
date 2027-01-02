package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"authelia.com/provider/oauth2/token/jwt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	// ErrMachineTokenInvalid is a machine subject token the pane routes refuse: of a type this
	// broker does not exchange, unparseable, of another issuer or audience, badly signed, outside
	// its type's lifetime window, or a single-use token presented again.
	ErrMachineTokenInvalid = errors.New("the machine subject token does not verify")
	// ErrMachineTokenExpired is a machine subject token past its expiry, which the daemon
	// replaces and sends again.
	ErrMachineTokenExpired = errors.New("the machine subject token has expired")
	// ErrMachineRefused is a verified machine subject token the exchange's own decision refuses
	// for its trade naming no session: an identity no entry lists, or one its entry refuses.
	ErrMachineRefused = errors.New("the exchange refuses the machine subject token")
	// ErrPaneRegistrarNotListed is a machine BROKER_PANE_REGISTRARS does not list.
	ErrPaneRegistrarNotListed = errors.New("the machine is not listed to register pane sessions")
)

// VerifyMachineToken verifies raw, a subject token of the type tokenType, exactly as the token
// exchange verifies a subject token (tokenTypes and the library's check of a JWT subject token):
// its signature against the keys of its type's issuer, or of the issuer its iss names for a type
// of several, with an algorithm an issuer publishes keys for; its expiry; its issue time and
// expiry within its type's lifetime window; its issuer; its jti, spent, for a single-use type;
// and its audience (audience). It then answers the exchange's own decision of the token's trade
// naming no session, whose Principal is the machine identity the token proves: the pane routes'
// caller and registrar. A token of an issuer whose key set or discovery document could not be read
// is answered an error wrapping oidc.ErrIssuerUnavailable, which decided nothing.
//
// It answers the token's origin beside them, and leaves it to its caller to ask whether the operator
// has ended it. The times of a Google token are held to googleTokenTimes instead.
func (p *Provider) VerifyMachineToken(ctx context.Context, tokenType, raw string) (claims exchange.Claims, from serviceends.Origin, err error) {
	tt, provider, ok := p.exchange.Registry.TokenType(tokenType)
	if !ok || tt.ActorOnly || !tt.Configured() {
		return exchange.Claims{}, from, fmt.Errorf("%w: the token type %q is not one this broker exchanges", ErrMachineTokenInvalid, tokenType)
	}
	keysCtx := exchangeKeysContext(ctx, p.exchange.KeysWaitArm, readLimit(p.exchange.KeysReadLimit))
	validate := keyFunc(keysCtx, tt.Keys)
	if len(tt.Issuers) > 0 {
		validate = issuersKeyFunc(keysCtx, tt.Issuers)
	}
	parsed, err := jwt.ParseWithClaims(raw, jwt.MapClaims{}, validate)
	var validation *jwt.ValidationError
	switch {
	case errors.As(err, &validation) && (errors.Is(validation.Inner, oidc.ErrKeySet) || errors.Is(validation.Inner, oidc.ErrIssuerUnavailable)):
		return exchange.Claims{}, from, fmt.Errorf("%w: %w", oidc.ErrIssuerUnavailable, validation.Inner)
	case errors.As(err, &validation) && validation.Has(jwt.ValidationErrorExpired):
		return exchange.Claims{}, from, ErrMachineTokenExpired
	case err != nil:
		return exchange.Claims{}, from, fmt.Errorf("%w: %w", ErrMachineTokenInvalid, err)
	}
	token := parsed.Claims.ToMapClaims()
	window := tt.Tolerance
	if window == 0 {
		window = time.Hour
	}
	now, google := time.Now(), tokenType == oauthwire.SubjectTokenTypeGoogle
	if issued, named := numericDate(token, "iat"); named && !google && issued.Add(window).Before(now) {
		return exchange.Claims{}, from, fmt.Errorf("%w: its iat is too far in the past", ErrMachineTokenInvalid)
	}
	expiry, named := numericDate(token, "exp")
	switch {
	case !named:
		return exchange.Claims{}, from, fmt.Errorf("%w: it carries no exp", ErrMachineTokenInvalid)
	case !google && now.Add(window).Before(expiry):
		return exchange.Claims{}, from, fmt.Errorf("%w: its exp is too far in the future", ErrMachineTokenInvalid)
	}
	if iss, _ := token["iss"].(string); tt.Issuer != "" && iss != tt.Issuer {
		return exchange.Claims{}, from, fmt.Errorf("%w: its iss is not %s", ErrMachineTokenInvalid, tt.Issuer)
	}
	if tt.SingleUse {
		jti, _ := token["jti"].(string)
		if jti == "" || p.store.SetTokenExchangeCustomJWT(ctx, jti, expiry) != nil {
			return exchange.Claims{}, from, fmt.Errorf("%w: its jti is missing or was presented before", ErrMachineTokenInvalid)
		}
	}
	if err := p.audience(tt, token); err != nil {
		return exchange.Claims{}, from, fmt.Errorf("%w: %w", ErrMachineTokenInvalid, err)
	}
	origin, err := p.platformOrigin(tokenType, token)
	if err != nil {
		return exchange.Claims{}, from, fmt.Errorf("%w: %w", ErrMachineTokenInvalid, err)
	}
	claims, err = provider.Decide(identity.Trade{TokenType: tokenType, Subject: token, Context: ctx, Token: raw})
	if err != nil {
		return exchange.Claims{}, from, fmt.Errorf("%w: %w", ErrMachineRefused, err)
	}
	return claims, origin.Platform(), nil
}

// numericDate reads the NumericDate claim name of token, as a claim map decoded from JSON holds
// it, and false for a claim that is absent or no number.
func numericDate(token map[string]any, name string) (time.Time, bool) {
	switch value := token[name].(type) {
	case float64:
		return time.Unix(int64(value), 0), true
	case int64:
		return time.Unix(value, 0), true
	case json.Number:
		seconds, err := value.Int64()
		return time.Unix(seconds, 0), err == nil
	}
	return time.Time{}, false
}

// PaneRegistrar reports whether BROKER_PANE_REGISTRARS (ExchangeConfig.PaneRegistrars) lists the
// machine identity whose principal is principal, spelled by its own kind's provider as the
// exchange's decision spells it.
func (p *Provider) PaneRegistrar(principal string) bool {
	for _, account := range p.exchange.PaneRegistrars {
		if provider, known := p.exchange.Registry.Provider(account.Kind); known && provider.Principal(account.Address) == principal {
			return true
		}
	}
	return false
}

// RegisterPaneSession records that the pane of the machine identity machine, a principal
// VerifyMachineToken answered, proving the key whose thumbprint is jkt may trade under session, as
// the machine's write of generation (oauthstore.Store.RegisterPaneSession). The caller holds
// session, jkt and generation to their shape first: the route's decode refuses any other. A
// machine BROKER_PANE_REGISTRARS does not list is refused ErrPaneRegistrarNotListed. A machine
// the committed policy does not list or whose exchange entry names no person or gives a job list
// is refused ErrMachineRefused. A session that is another caller's own, a Legion daemon's,
// a person's pod's, or one an exchange entry fixes is refused exchange.ErrSessionInvalid. Only
// a name none of those refuses is read for who holds it: a live binding that an identity acting for
// another person holds is refused with *oauthstore.PaneSessionHeldError. The store then binds
// the name to the person the machine's entry names, and a name that belongs to another
// person is its *oauthstore.PaneSessionHeldError (oauthstore.Store.RegisterPaneSession); a name
// bound before names were bound to a person belongs to the person its machine's entry names under
// the deciding policy (entryPerson). The registration holds that policy's head through its write.
func (p *Provider) RegisterPaneSession(ctx context.Context, machine string, from serviceends.Origin, session, jkt string, generation int64) (oauthstore.PaneSessionRegistration, error) {
	if !p.PaneRegistrar(machine) {
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: %s is not listed to register pane sessions (BROKER_PANE_REGISTRARS)", ErrPaneRegistrarNotListed, machine)
	}
	listing, listed := p.exchange.Registry.Policy().Listed(machine)
	if !paneEntry(listing, listed) {
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: %s's exchange entry names no person or gives a job list, and a pane's token acts for its entry's person", ErrMachineRefused, machine)
	}
	set, err := p.policySet(ctx)
	if err != nil {
		return oauthstore.PaneSessionRegistration{}, err
	}
	for tries := (policy.Tries{}); tries.Under(set); {
		stored, err := p.registerPaneUnder(ctx, set, listing, from, session, jkt, generation)
		if !errors.Is(err, ErrRegistrationOvertaken) {
			return stored, err
		}
		if set, err = p.repinPolicy(ctx); err != nil {
			return oauthstore.PaneSessionRegistration{}, err
		}
	}
	return oauthstore.PaneSessionRegistration{}, policyUnusable(errPolicyMoved)
}

func (p *Provider) registerPaneUnder(ctx context.Context, set *policy.Set, listing exchange.Listing, from serviceends.Origin, session, jkt string, generation int64) (oauthstore.PaneSessionRegistration, error) {
	machine := listing.Principal
	if !machineListed(set, listing) {
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the committed policy lists %s for no service", ErrMachineRefused, machine)
	}
	switch {
	case exchange.DaemonNamed(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, machine, exchange.DaemonSessionRule)
	case exchange.PersonPodNamed(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, machine, exchange.PersonPodSessionRule)
	case p.fixedSession(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names %s, a session an exchange entry fixes, which only that entry's own exchange is granted", exchange.ErrSessionInvalid, machine, session)
	}
	registrant := oauthstore.PaneRegistrant{
		Machine: machine,
		Origin:  from,
		Person:  listing.Person,
		PersonOf: func(holder string) string {
			return p.entryPerson(set, holder)
		},
	}
	return p.store.RegisterPaneSessionWithFence(ctx, registrant, session, jkt, generation, func(tx context.Context) error {
		if err := holdRegistrationPolicy(tx, set); err != nil {
			return err
		}
		return p.heldForAnotherPerson(tx, set, session, listing.Person)
	})
}

// heldForAnotherPerson answers a *oauthstore.PaneSessionHeldError (Bound) when the live binding of
// session (oauthstore.Store.LiveSessionHolder) is held by an identity acting for a person other
// than person (holdingPerson). A holder acting for no person refuses nothing here, since
// samePersonHolder gives no pane's trade the name from such a holder. The read takes no lock,
// since the registration grants no name: the trade's claim decides who holds it.
func (p *Provider) heldForAnotherPerson(ctx context.Context, set *policy.Set, session, person string) error {
	held, err := p.store.LiveSessionHolder(ctx, session)
	if err != nil || held.Holder == "" {
		return err
	}
	acting := p.holdingPerson(set, held)
	if !anotherPerson(acting, person) {
		return nil
	}
	return &oauthstore.PaneSessionHeldError{Session: session, Holder: held.Holder, Person: acting, Bound: true}
}

func anotherPerson(acting, person string) bool {
	return acting != "" && fold.Login(acting) != fold.Login(person)
}

// holdingPerson answers the person the identity holding a session name's binding acts for,
// as held reads it. For a holder that last claimed the name through a pane's trade it is the
// person the name's pane registration records, or, where it records none, the person its first
// machine's entry supplies under set (entryPerson). For other holders it is the person their
// entry supplies under set, or that of their own or Dispatch sign-in principal (oauthstore.KindOf).
func (p *Provider) holdingPerson(set *policy.Set, held oauthstore.SessionHolding) string {
	if held.Pane {
		if held.Person != "" {
			return held.Person
		}
		return p.entryPerson(set, held.Registrar)
	}
	if person := p.entryPerson(set, held.Holder); person != "" {
		return person
	}
	_, person := oauthstore.KindOf(held.Holder)
	return person
}

// entryPerson answers the person a machine's exchange entry names under set, or "" if the
// machine is unlisted or its entry names no person.
func (p *Provider) entryPerson(set *policy.Set, machine string) string {
	if listing, listed := p.exchange.Registry.Policy().Listed(machine); listed && machineListed(set, listing) {
		return listing.Person
	}
	return ""
}

// ReleasePaneSession marks released the machine identity machine's live registration of session
// at a generation at most generation, and answers 1 when such a registration is released after the
// call and 0 otherwise (oauthstore.Store.ReleasePaneSession). From its commit the exchange admits
// no pane's trade under it. BROKER_PANE_REGISTRARS is not asked: a release admits nothing, so a
// machine taken off the list still releases what it registered.
func (p *Provider) ReleasePaneSession(ctx context.Context, machine, session string, generation int64) (int, error) {
	return p.store.ReleasePaneSession(ctx, machine, session, generation)
}

// paneDecision answers the claims of a pane's trade (oauthwire.SubjectTokenTypePaneSession), or
// its refusal. Such a trade carries no token: its subject_token names the machine M of the box's
// daemon, as the registration answered it, its session parameter the session S, and its DPoP
// proof, which the library has already checked, the key K the pane holds, whose thumbprint is
// presented. It is admitted only when M's live, unreleased pane registration of S is bound to K
// (oauthstore.Store.PaneSessionRegistered), which only M's daemon, presenting M's own machine
// token, can have written (POST /v1/oauth/exchange/pane-sessions), only while an exchange entry
// lists M under the trade's captured policy, names a person and gives no job list, and only when
// no exchange entry fixes S. When the name records the person it belongs to, the entry must name
// that person. Registrations that predate recorded ownership can still trade without that check.
// Its claims are a sandbox session's, built from
// that entry as the entry's own decision grants it
// (exchange.Claims.Grant): the session S, held under M's principal, the entry's person, the named
// scope and the entry's project, and never LegionStatus or IssueCreate, which only M's own session
// carries, nor an Instance or a launcher credential. So a pane holds neither M's machine token nor
// any way to mint M's own session's token. A trade that asks for read narrows as every other trade
// does (decide), and an actor token beside it is handled as beside a pod's token, since the
// pane-session type names no actor.
//
// It refuses an unregistered session, a released one, a registration bound to another key, an
// entry that no longer qualifies or names another person than the one the session records, a
// session an exchange entry fixes and a legion-daemon: name with 400 invalid_grant and the same
// error description, which names no session, so a caller cannot tell them apart. A trade proved
// with a key other than the registration's also logs a WARN line naming M, S and both thumbprints,
// since that refusal is the one the key exists to make. It refuses a request for projects the
// entry does not give as the entry's own trade refuses it (exchange.Claims.Grant), and answers a
// store failure with a server error. The trade's later steps, its claim of S among them, refuse in
// their own words.
func (p *Provider) paneDecision(ctx context.Context, request oauth2.Requester, presented string, projects []string) (exchange.Claims, error) {
	form := request.GetRequestForm()
	machine, session := form.Get("subject_token"), form.Get(oauthwire.FormSession)
	refused := oauth2.ErrInvalidGrant.WithHint("No live pane session registration admits this trade's session for this machine and the key this trade proved: a pane trades only under the session its box's daemon registered for its key.")
	if presented == "" || machine == "" || !exchange.ValidSession(session) || exchange.DaemonNamed(session) || p.fixedSession(session) {
		return exchange.Claims{}, refused
	}
	bound, person, err := p.store.PaneSessionRegistered(ctx, machine, session)
	switch {
	case err != nil:
		return exchange.Claims{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	case bound == "":
		return exchange.Claims{}, refused
	case bound != presented:
		slog.Warn("broker: the token exchange refused a pane's trade proved with a key other than the one its registration is bound to",
			"machine", machine, "session", session, "bound_thumbprint", bound, "presented_thumbprint", presented)
		return exchange.Claims{}, refused
	}
	set, err := p.policySet(ctx)
	if err != nil {
		return exchange.Claims{}, err
	}
	listing, listed := p.exchange.Registry.Policy().Listed(machine)
	if !paneEntry(listing, listed) || !machineListed(set, listing) || (person != "" && fold.Login(person) != fold.Login(listing.Person)) {
		return exchange.Claims{}, refused
	}
	claims := exchange.Claims{Session: session, Principal: machine}
	if err := claims.Grant(machine, machine, listing.Person, listing.Project, listing.Job, projects); err != nil {
		return exchange.Claims{}, oauth2.ErrInvalidRequest.WithHintf("The pane's trade was refused: %s.", err).WithWrap(err).WithDebugError(err)
	}
	return claims, nil
}

// fixedSession reports whether an exchange entry fixes session (exchange.Set.Reservations), the
// list the exchange reserves for each entry's own trade. A pane, which trades under its machine's
// principal, is never granted such a name, also once its entry's hold on it has lapsed.
func (p *Provider) fixedSession(session string) bool {
	_, fixed := p.reservations[session]
	return fixed
}

// paneEntry reports whether listing, the exchange entry of a pane registrar's machine, is one whose
// panes may trade: listed, naming a person, whom a pane's token acts for, and no job list, whose
// token names a service a pane is not.
func paneEntry(listing exchange.Listing, listed bool) bool {
	return listed && listing.Person != "" && !listing.Job.Listed()
}

// samePersonHolder answers the holder of the live binding of the session name a pane's trade claims
// when it is another identity acting for the pane's person (holdingPerson), since a machine acting
// for a pane session name's person may register it (oauthstore.Store.RegisterPaneSession) and so
// its panes trade under it. The trade takes the name from that holder only while the holder last
// claimed it through a pane's trade (oauthstore.ExchangeClaim.SamePerson and Pane), which the store
// checks under the binding's row lock, so this take leaves a name the same principal holds through
// its pod's trade where it is. It answers "" for every other trade and holder, so it takes no name
// from a holder acting for another person or for none; the claim's own take of a name an account
// BROKER_SESSION_ACCOUNT_PAIRS pairs with the trade's principal holds is not this one. A pane's
// trade of a name an exchange entry fixes never reaches it: paneDecision refuses that trade first.
// A lapsed binding needs no take, since the claim takes it whoever holds it.
func (p *Provider) samePersonHolder(ctx context.Context, subjectTokenType, principal string, decided oauthwire.Claims) (string, error) {
	if subjectTokenType != oauthwire.SubjectTokenTypePaneSession || decided.Person == "" {
		return "", nil
	}
	held, err := p.store.LiveSessionHolder(ctx, decided.Session)
	if err != nil {
		return "", oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if held.Holder == "" || held.Holder == principal {
		return "", nil
	}
	set, err := p.policySet(ctx)
	if err != nil {
		return "", err
	}
	if person := p.holdingPerson(set, held); person == "" || fold.Login(person) != fold.Login(decided.Person) {
		return "", nil
	}
	return held.Holder, nil
}

// paneSessionHandler claims a pane's trade (oauthwire.SubjectTokenTypePaneSession) for the
// library, whose actor-token check refuses a subject token type no token type handler recorded a
// subject token for. It records the subject token as the machine it names and decides nothing:
// the token is no token to verify, and exchangeGrant decides the trade once the library has
// checked its DPoP proof (paneDecision). Every other type it leaves to its own handler.
type paneSessionHandler struct {
	*rfc8693.ActorTokenValidationHandler
}

func paneSessionTypeFactory(oauth2.Configurator, any, any) any {
	return &paneSessionHandler{ActorTokenValidationHandler: &rfc8693.ActorTokenValidationHandler{}}
}

func (h *paneSessionHandler) HandleTokenEndpointRequest(_ context.Context, request oauth2.AccessRequester) error {
	form := request.GetRequestForm()
	if form.Get(FormSubjectTokenType) != oauthwire.SubjectTokenTypePaneSession {
		return nil
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		return oauth2.ErrServerError.WithDebug("The pane-session trade has no exchange session.")
	}
	session.SetSubjectToken(map[string]any{"sub": form.Get("subject_token")})
	return nil
}
