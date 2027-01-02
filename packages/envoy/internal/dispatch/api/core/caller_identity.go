package core

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/oidc"
)

// GitHubCaller is the caller kind of every call to GitHub a row of the route table makes
// (githubrate.WithCaller), which the rate reading and the GitHub series on /metrics count the
// process's own calls by, unless a narrower kind tags the call: the results read's (ResultsCaller).
const GitHubCaller = "api"

// errCredentialExpired is the cause WhileCallerResolves cancels a socket's context with once the
// credential its upgrade carried has expired (identity.ErrCredentialExpired). ygo reads CloseCode
// off the cause and sends the document socket's peer that close frame, and the live socket reads
// the cause itself (liveSocket.write).
var ErrCredentialExpired error = credentialExpired{}

// credentialExpired is that cause's type: an error whose CloseCode ygo sends.
type credentialExpired struct{}

func (credentialExpired) Error() string {
	return "the credential this socket was opened with has expired; the page opens it again with a fresh one"
}

// CloseCode is the close frame ygo sends the document socket's peer: the document socket's code
// for a socket whose admission no longer stands, on which the provider reconnects and the
// reconnect is admitted again (contracts.DocumentAdmissionRevokedCloseCode).
func (credentialExpired) CloseCode() (int, string) {
	return contracts.DocumentAdmissionRevokedCloseCode, contracts.DocumentAdmissionRevokedCloseReason
}

// signInLogin is the person the request's sign-in resolves to (Identity.Login): the sign-in
// cookie, or under DISPATCH_IDENTITY=iap the request's IAP assertion. It reads no Authorization
// header. With no identity configured it is 500 IDENTITY_ERROR. It is the one read of a sign-in
// that the API's caller (optionalActor) and the document socket's credential check
// (documentSocketStillResolves) make, and it is a span of the request's time on
// authentication under the browser credential it reads (authTime): inside a caller's own span it
// adds nothing, and on a check's request, which carries none, it times nothing. It names the
// credential before it refuses a server with no identity, so that upgrade's time is observed too.
// It repeats TimeSignIn's span rather than calling it, which names the credential and calls Login
// on one Identity it is given.
func (s *Server) SignInLogin(r *http.Request) (string, error) {
	timed := AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	timed.Name(CredentialSignIn, s.Deps.Identity, r)
	if s.Deps.Identity == nil {
		return "", Errorf(apicode.IdentityError, "identity service unavailable")
	}
	return s.Deps.Identity.Login(r)
}

func (s *Server) OptionalActor(r *http.Request) (actor model.Actor, human bool, err error) {
	if caller, ok := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); ok {
		return caller.Actor, caller.Human, caller.Err
	}
	err = s.AskCredential(r, func() error {
		actor, human, err = s.presentedActor(r)
		return err
	})
	if err == nil {
		HoldCaller(r.Context(), actor, human)
	}
	return actor, human, err
}

func (s *Server) presentedActor(r *http.Request) (model.Actor, bool, error) {
	timed := AuthTimeOf(r.Context())
	timed.Start()
	defer timed.Stop()
	presented, token := PresentedCredential(&s.Deps, r)
	timed.Name(presented, s.Deps.Identity, r)
	switch presented {
	case CredentialBrokerToken:
		return s.BrokerTokenActor(r)
	case credentialNoBearer:
		return model.Actor{}, false, Errorf(apicode.Unauthorized, "invalid bearer token")
	case credentialSharedToken:
		accesslog.Note(r.Context(), accesslog.KindSharedToken, "")
		// A credential that holds no scope, not the absence of one: the deployment's one
		// shared token is nobody's, so it acts as no person.
		return model.Actor{Credential: ScopelessCredential}, false, nil
	case CredentialServiceToken:
		return s.ServiceTokenActor(r, token)
	case CredentialPersonalToken:
		actor, err := s.personalTokenActor(r.Context(), token)
		if err != nil {
			return model.Actor{}, false, err
		}
		if actor.Owner == nil {
			return model.Actor{}, false, Errorf(apicode.Unauthorized, "invalid bearer token")
		}
		var tokenID string
		if actor.Credential != nil {
			tokenID = actor.Credential.TokenID
		}
		accesslog.NoteToken(r.Context(), accesslog.KindToken, *actor.Owner, tokenID)
		return actor, false, nil
	}
	// What is left is credentialSignIn: no Authorization header, or a blank one.
	login, err := s.SignInLogin(r)
	if err != nil {
		return model.Actor{}, false, err
	}
	accesslog.Note(r.Context(), accesslog.KindUser, login)
	// A person at a browser is the person, so their cookie holds every scope and names no agent
	// that acted for them. The cookie proved the login, so the actor is Proven.
	return signedInPerson(login), true, nil
}

// PresentedCredential names the credential r presents to a server of deps, with the bearer token it
// carries where optionalActor reads one, in the order optionalActor resolves them, on r's timer. It
// is the one place that order is written: optionalActor resolves a request by it, the read-only gate
// resolves a personal token before the route does by it (resolvePersonalToken), and a refusal of a
// credential's kind is observed by it (NameCredential), so none of them can disagree about which
// credential a request presents. It reads r's Authorization header and compares its bearer with the
// shared token's values (auth.MatchesSharedAgentToken, which logs a value on its way out), and asks
// no store, no sign-in and no verifier.
func PresentedCredential(deps *Deps, r *http.Request) (credentialKind, string) {
	defer AuthTimeOf(r.Context()).Span()()
	if _, presented := ciphertoken.Presented(r); presented {
		return CredentialBrokerToken, ""
	}
	token, present := auth.BearerToken(r)
	switch {
	case !present:
		return CredentialSignIn, ""
	case token == "":
		return credentialNoBearer, ""
	case auth.MatchesSharedAgentToken(r, token, deps.AgentTokens):
		return credentialSharedToken, ""
	case deps.OIDC != nil && oidc.LooksLikeJWT(token):
		return CredentialServiceToken, token
	}
	return CredentialPersonalToken, token
}

func (s *Server) CredentialOf(r *http.Request) (credentialKind, string) {
	return PresentedCredential(&s.Deps, r)
}

// The three credentials every request of their kind shares. Each is a fact of the deployment
// rather than of one request — a browser's cookie holds every scope (model.Scopes: person,
// approve, p0, settings and issue-create), the shared agent token holds none, and a verified
// service-account token of the one bare issuer URL holds none with ServiceAccount set — and the
// cookie's is on the dashboard's hottest path, so allocating any of them per request would be
// waste. Nothing writes a Credential or appends to its Scopes: Holds reads, ActScopes copies the
// slice header onto the act it records, and tokenScopes builds a set of its own.
var (
	ScopelessCredential      = &model.Credential{}
	serviceAccountCredential = &model.Credential{ServiceAccount: true}
)

// serviceTokenClaims are the verified claims beyond oidc.Claims read from a Kubernetes projected
// service-account token to key its database-time charge: its jti, else the bound pod's uid
// under kubernetes.io.
type serviceTokenClaims struct {
	JTI        string `json:"jti"`
	Kubernetes struct {
		Pod struct {
			UID string `json:"uid"`
		} `json:"pod"`
	} `json:"kubernetes.io"`
}

// tokenID is the token's own key for database-time charging: its verified jti, else its bound
// pod's uid, or "" when the token carries neither.
func (c serviceTokenClaims) tokenID() string {
	return cmp.Or(strings.TrimSpace(c.JTI), strings.TrimSpace(c.Kubernetes.Pod.UID))
}

// verifyServiceToken verifies raw with verifier and reads its registered and Kubernetes projected
// token claims from the verified payload, with the name of the issuer that took it
// (ServiceTokenVerifier).
func verifyServiceToken(ctx context.Context, verifier ServiceTokenVerifier, raw string) (string, oidc.Claims, serviceTokenClaims, error) {
	var extra serviceTokenClaims
	issuer, claims, err := verifier.VerifyClaims(ctx, raw, &extra)
	if err != nil {
		return "", oidc.Claims{}, serviceTokenClaims{}, err
	}
	return issuer, claims, extra, nil
}

// ServiceTokenActor authenticates a JWT-shaped bearer as a Kubernetes pod's
// projected service-account token. A rejected token is a 401 of its own: it
// never falls through to the personal-token lookup, so OIDC_TOKEN_INVALID tells
// an operator the token was verified and refused rather than simply unknown. A
// token the verifier could not judge because its issuer has not been discovered
// is a 503 OIDC_ISSUER_UNAVAILABLE, never a 401: the caller retries rather than
// reads its token as refused. While any service-account list has an entry, a verified token is
// accepted only on a route whose caller kind names the list that holds it (callerKindFacts.services).
// Dispatch records the actor's subject alone, so a named issuer's token must match a listed issuer
// and subject even when the lists are empty: two trusted clusters can run accounts of one name.
func (s *Server) ServiceTokenActor(r *http.Request, token string) (model.Actor, bool, error) {
	issuer, claims, extra, err := verifyServiceToken(r.Context(), s.Deps.OIDC, token)
	if errors.Is(err, oidc.ErrIssuerUnavailable) {
		return model.Actor{}, false, DependencyRefusal(r.Context(), err, Errorf(apicode.OIDCIssuerUnavailable,
			"the service-account token issuer cannot be reached; try again in a minute"), nil)
	}
	if err != nil {
		reason := oidc.Reason(err)
		// The class only. The error carries the token's own unverified iss and
		// aud, which an unauthenticated caller chooses: optionalActor runs
		// before any authorization, so logging them lets anyone write what they
		// like into the operator's log on every request.
		slog.Warn("dispatch: service-account token rejected", "reason", reason)
		return model.Actor{}, false, Errorf(apicode.OIDCTokenInvalid,
			"service-account token rejected (%s)", reason)
	}
	accesslog.NoteToken(r.Context(), accesslog.KindService, serviceCaller(issuer, claims.Subject), extra.tokenID())
	if !s.mountServesServiceToken(r.Context(), issuer, claims.Subject) {
		return model.Actor{}, false, ErrServiceTokenOffItsRoute
	}
	// A credential that holds no scope, not the absence of one: a pod's projected token proves a
	// workload and no person, so it acts as nobody.
	credential := serviceAccountCredential
	if issuer != "" {
		credential = &model.Credential{ServiceAccount: true, ServiceAccountIssuer: issuer}
	}
	return model.Actor{Service: &claims.Subject, Credential: credential}, false, nil
}

func mountedServiceLists(ctx context.Context) []ServiceList {
	route, mounted := MountedRoute(ctx)
	if !mounted {
		return []ServiceList{serviceListNone}
	}
	if !route.HasCases() {
		return []ServiceList{CallerKindFactsOf(route.Caller.Kind).Services}
	}
	var lists []ServiceList
	for _, entry := range route.Entries {
		lists = append(lists, CallerKindFactsOf(entry.Route.Caller.Kind).Services)
	}
	return lists
}

// DecidesServiceTokens reports whether the mounted route decides a service account's token before
// any of its layers: where the deployment names any account, and where a list of the route refuses
// every account while it is empty.
func (s *Server) DecidesServiceTokens(ctx context.Context) bool {
	lists := s.ServiceSubjectLists()
	return lists.AnySubject() || slices.ContainsFunc(mountedServiceLists(ctx), func(served ServiceList) bool { return lists[served].HeldWhenEmpty })
}

func (s *Server) mountServesServiceToken(ctx context.Context, issuer, subject string) bool {
	lists := s.ServiceSubjectLists()
	return slices.ContainsFunc(mountedServiceLists(ctx), func(served ServiceList) bool { return servesServiceToken(served, lists, issuer, subject) })
}

// HoldServiceAccountToEntry refuses a service account that the address of a route with cases
// admitted for another of them, as the entry's own address refuses it.
func (s *Server) HoldServiceAccountToEntry(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, decided := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller)
		if decided && caller.Err == nil && caller.Actor.Service != nil && caller.Actor.Credential != nil && caller.Actor.Credential.ServiceAccount &&
			!s.mountServesServiceToken(r.Context(), caller.Actor.Credential.ServiceAccountIssuer, *caller.Actor.Service) {
			s.WriteAuthenticationError(w, r, ErrServiceTokenOffItsRoute)
			return
		}
		next(w, r)
	}
}

// serviceCaller is the caller the access-log line names for a verified service-account token: its
// subject, after the name of its issuer and a slash where DISPATCH_OIDC_ISSUER names its issuers,
// so two trusted clusters' service accounts of one name are two callers on the line.
func serviceCaller(issuer, subject string) string {
	if issuer == "" {
		return subject
	}
	return issuer + "/" + subject
}

func (s *Server) RecordedActor(r *http.Request, caller model.Actor, present bool, supplied *model.Actor) (model.Actor, error) {
	actor, noted, err := s.ResolveRecordedActor(r, caller, present, supplied)
	if err != nil {
		return model.Actor{}, err
	}
	if err := s.WriteAsSession(r, caller, noted, supplied); err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func NoteActorSession(r *http.Request, noted string, supplied *model.Actor) {
	if noted == "" {
		return
	}
	accesslog.Note(r.Context(), accesslog.KindSession, noted)
	if named := apiform.NamedSession(supplied); named != "" {
		accesslog.NoteActingSession(r.Context(), named)
	}
}

func (s *Server) ResolveRecordedActor(r *http.Request, caller model.Actor, present bool, supplied *model.Actor) (model.Actor, string, error) {
	if present {
		return caller.Recorded(), "", nil
	}
	actor, noted, err := s.ResolveBearerSession(r, caller, supplied)
	if err != nil {
		return model.Actor{}, "", err
	}
	return actor.Recorded(), noted, nil
}

// credentialProvesSession is whether the request's credential proved a session of its own - a
// broker-issued token, which the broker binds to one session - rather than a caller that must
// name its session in the body.
func CredentialProvesSession(authenticated model.Actor) bool {
	return authenticated.Kind == "session" && authenticated.ID != ""
}

// actorNamesWriter is whether a request body names a writer at all: an actor carrying a kind or
// an id, either of which is the caller saying who writes. A body that names neither leaves the
// writer to the credential.
func ActorNamesWriter(supplied *model.Actor) bool {
	return supplied != nil && (strings.TrimSpace(supplied.ID) != "" || strings.TrimSpace(supplied.Kind) != "")
}

// ActScopes is the scopes an act records of credential: the ones of model.Scopes, which an act's
// reader may ask about (ActorAct.Holds; DISPATCH_SCOPES and ActorActSchema in @legion/contracts).
// An act records the credential's whole set, so the act of a personal token that holds p0 records
// p0, though no reader of a recorded act asks for it: they ask for approve alone.
// legion-status, which a Legion daemon's own broker token holds and holds alone, proves that token
// for the records a daemon writes of an issue, its step records, its plans, its role holders and
// the step_session of its own project's handoffs (isIssueDaemon). It is not a grant an act
// carries, so such a credential's act records no scope.
// No credential holds it beside another
// scope (model.Credential), so every other credential's scopes are recorded whole, with no copy.
func ActScopes(credential *model.Credential) []string {
	if credential.Holds(model.ScopeLegionStatus) {
		return nil
	}
	return credential.Scopes
}

// BearerSessionActor resolves the session a bearer caller acts as, records that it is in use, and charges
// the request's database time to it or, for a delegated token, to the session that acts for its subject. A
// caller that may discard the answer takes ResolveBearerSession, which records and charges nothing. A
// check that makes no request takes SessionActorOf.
func (s *Server) BearerSessionActor(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, noted, err := s.ResolveBearerSession(r, authenticated, supplied)
	if err != nil {
		return model.Actor{}, err
	}
	if err := s.WriteAsSession(r, authenticated, noted, supplied); err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func (s *Server) ResolveBearerSession(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, string, error) {
	actor, noted, err := s.ResolveSessionOfAnyLength(r, authenticated, supplied)
	if err == nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		err = apiform.RefuseLongWriter(actor, graphstore.MaxAddressBytes)
	}
	if err != nil {
		return model.Actor{}, "", err
	}
	return actor, noted, nil
}

func (s *Server) ResolveSessionOfAnyLength(r *http.Request, authenticated model.Actor, supplied *model.Actor) (model.Actor, string, error) {
	actor, err := sessionActorOfAnyLength(r.Context(), s.Database(), authenticated, supplied)
	if err != nil {
		return model.Actor{}, "", err
	}
	if CredentialProvesSession(authenticated) {
		return actor, notedSession(actor.ID, authenticated.Credential), nil
	}
	apiform.WarnLoneCR(r.Context(), "actor.id", actor.ID)
	return actor, strings.TrimSpace(actor.ID), nil
}

func SessionActorOf(ctx context.Context, q Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	actor, err := sessionActorOfAnyLength(ctx, q, authenticated, supplied)
	if err == nil {
		err = apiform.RefuseLongWriter(actor, graphstore.MaxAddressBytes)
	}
	if err != nil {
		return model.Actor{}, err
	}
	return actor, nil
}

func sessionActorOfAnyLength(ctx context.Context, q Queryer, authenticated model.Actor, supplied *model.Actor) (model.Actor, error) {
	supplied = actorWithOriginLineFeeds(supplied)
	if CredentialProvesSession(authenticated) {
		named := ActorNamesWriter(supplied)
		if named && (supplied.Kind != "session" || strings.TrimSpace(supplied.ID) != authenticated.ID) {
			return model.Actor{}, Errorf(apicode.ActorSessionMismatch,
				"this request's credential acts for a session of its own, and its actor names another writer; GET /api/v1/whoami names the credential's session")
		}
		actor := authenticated.Recorded()
		if supplied != nil {
			actor.Origin = supplied.Origin
		}
		// A delegated actor already names the daemon that acted for its subject.
		if actor.Act == nil && actor.Owner != nil && *actor.Owner != "" && authenticated.Credential != nil &&
			authenticated.Credential.Session == authenticated.ID {
			actor.Act = &model.ActorAct{
				Session:       authenticated.ID,
				SessionProven: true,
				Scopes:        ActScopes(authenticated.Credential),
			}
		}
		return actor, nil
	}
	if supplied == nil || supplied.Kind != "session" || strings.TrimSpace(supplied.ID) == "" {
		return model.Actor{}, Errorf(apicode.ActorKind, "bearer callers require actor.kind session")
	}
	if err := refuseSessionOfAnotherPerson(ctx, q, authenticated.Owner, supplied.ID); err != nil {
		return model.Actor{}, err
	}
	return model.Actor{
		Kind:    "session",
		ID:      supplied.ID,
		Origin:  supplied.Origin,
		Owner:   authenticated.Owner,
		Service: authenticated.Service,
	}, nil
}

func refuseSessionOfAnotherPerson(ctx context.Context, q Queryer, person *string, session string) error {
	if person == nil {
		return nil
	}
	login, named := model.CanonicalLogin(*person), strings.TrimSpace(session)
	if login == "" || named == "" {
		return nil
	}
	if NamesDaemonSession(named) {
		return Errorf(apicode.ActorSessionMismatch,
			"the session this request names is a Legion daemon's, which no person's token may name as its own; GET /api/v1/whoami names the person this request's credential acts for")
	}
	defer AuthTimeOf(ctx).Span()()
	another, err := access.SessionOfAnotherPerson(ctx, q, named, login)
	if err != nil {
		return err
	}
	if another {
		return Errorf(apicode.ActorSessionMismatch,
			"the session this request names acts for another person, whose credential proved it; GET /api/v1/whoami names the person this request's credential acts for")
	}
	return nil
}

// NamesDaemonSession is whether session is a Legion daemon's. Its name holds the key of a project
// that the caller may not see, so a route asks it before it asks whether the caller sees the session:
// every such name gets one answer, whether or not its project or its daemon exists.
func NamesDaemonSession(session string) bool {
	return strings.HasPrefix(strings.TrimSpace(session), LegionDaemonSessionPrefix)
}

func PathSessionPersonRefusal(ctx context.Context, q Queryer, acting model.Actor, session string) error {
	if acting.Act == nil {
		return nil
	}
	return refuseSessionOfAnotherPerson(ctx, q, &acting.ID, session)
}

// actorWithOriginLineFeeds is supplied, a body's actor, with each member of its origin written
// with line feeds alone (pmdoc.LineFeeds): supplied itself where no member holds a carriage
// return, else a copy, so the actor the body decoded is left as it was. The id stays as sent.
func actorWithOriginLineFeeds(supplied *model.Actor) *model.Actor {
	if supplied == nil || supplied.Origin == nil {
		return supplied
	}
	origin := supplied.Origin
	lined := *origin
	lined.Host, lined.Machine, lined.Cwd = lineending.ToLF(origin.Host), lineending.ToLF(origin.Machine), lineending.ToLF(origin.Cwd)
	lined.Tmux, lined.Pane, lined.SessionTitle = lineending.ToLF(origin.Tmux), lineending.ToLF(origin.Pane), lineending.ToLF(origin.SessionTitle)
	if lined == *origin {
		return supplied
	}
	// Copied to the heap only here: taking lined's address would move it there on every call.
	actor := *supplied
	actor.Origin = new(lined)
	return &actor
}

// writeAuthenticationError answers a caller that did not resolve: 401 NO_IDENTITY, or 503
// SIGNIN_UNAVAILABLE for a person whose lapsed confirmation the sign-in issuer could not renew,
// with the code and message identity.Refusal gives each, as identity.WriteError renders them;
// anything else as writeHandlerError does. Only identity's own sentinels reach identity.Refusal,
// so a service-account token's issuer outage (ServiceTokenActor's OIDC_ISSUER_UNAVAILABLE) never
// reads as the sign-in issuer's.
func (s *Server) WriteAuthenticationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, identity.ErrNoIdentity) || errors.Is(err, identity.ErrSignInUnavailable) {
		accesslog.ClosedByClient(w, err)
		code, message := identity.Refusal(err)
		WriteError(w, r, code, message)
		return
	}
	s.WriteHandlerError(w, r, err)
}

// WriteSignInRefusal answers a request whose signed-in person could not be read, in form. A failure of the server is
// logged with its cause, unless the request's own client left.
func WriteSignInRefusal(w http.ResponseWriter, r *http.Request, form refusalform.Form, err error) {
	if !accesslog.ClosedByClient(w, err) {
		if code, _ := identity.Refusal(err); code.V1Status() >= http.StatusInternalServerError {
			slog.Warn("dispatch: caller lookup failed", append([]any{"route", accesslog.RouteOf(r.Context()), "code", code.V1Name()}, apirefusal.LogFields(err)...)...)
		}
	}
	identity.WriteError(w, r, form, err)
}

func writeSignInUnavailable(w http.ResponseWriter, r *http.Request, err error) bool {
	if !errors.Is(err, identity.ErrSignInUnavailable) {
		return false
	}
	code, message := identity.Refusal(err)
	WriteError(w, r, code, message)
	return true
}

func (s *Server) RequireActor(w http.ResponseWriter, r *http.Request, supplied *model.Actor) (model.Actor, bool) {
	caller, human, ok := s.AdmittedCaller(w, r)
	if !ok {
		return model.Actor{}, false
	}
	actor, err := s.RecordedActor(r, caller, human, supplied)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return model.Actor{}, false
	}
	return actor, true
}

// resolvePersonalToken is r with its personal token resolved through optionalActor and carried on
// its context (resolvedCallerKey), its refusal included, where nothing has decided r's caller yet,
// the server has a store, and r presents a personal token as optionalActor reads it
// (PresentedCredential); any other r is answered as it is. optionalActor answers a later call with what
// this carried, so the token is looked up once a request, as a DPoP proof is presented once. A
// server with no store holds no personal token, so it resolves none here, and a row that takes no
// credential answers as it did before the gate rather than reach for a store it lacks.
//
// It resolves no other credential, though optionalActor would resolve any: none other can be
// read-only and undecided here, and resolving one would change the rows that take no credential
// (GET /api/v1, GET /api/v2, GET /api/v2/block-schema), which never
// resolve their caller. A sign-in is read from the store, and some sign-ins record their person
// (Deps.Identity); the shared token and a service-account token name their caller on the
// access-log line, and the second is verified.
func (s *Server) resolvePersonalToken(r *http.Request) *http.Request {
	if _, decided := r.Context().Value(ResolvedCallerKey{}).(ResolvedCaller); decided || s.Deps.Store == nil {
		return r
	}
	if presented, _ := PresentedCredential(&s.Deps, r); presented != CredentialPersonalToken {
		return r
	}
	return s.WithResolvedCaller(r)
}

// withResolvedCaller is r carrying its caller as optionalActor resolves it, its refusal included
// (resolvedCallerKey): optionalActor answers a later call with what this carried, and every layer
// behind and the handler read that result.
func (s *Server) WithResolvedCaller(r *http.Request) *http.Request {
	actor, human, err := s.OptionalActor(r)
	return r.WithContext(context.WithValue(r.Context(), ResolvedCallerKey{}, ResolvedCaller{Actor: actor, Human: human, Err: err}))
}
