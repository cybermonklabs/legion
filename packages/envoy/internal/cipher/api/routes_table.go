package api

import (
	"maps"
	"net/http"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/approval"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/wire"
)

type routeAuth int

const (
	authNone routeAuth = iota
	authLauncher
	authProof
	authRenewProof
	authAccount
	authService
	authEdgeListener
	authSignIn
	authOperator
	authSessionMove
	authHoldRead
	authAccountOrOperator
)

// caller is who server.authenticate proved a request came from. Which field is set follows from
// the route's authentication, and only the adapter for that authentication reads it; its
// normalized form, which the answer's record names, is principal.
type caller struct {
	launcher   enroll.Credential
	enrollment string
	// enrollmentOperator is the operator column of the session proof's enrollment row, as the
	// proof's verification read it (proof.Subject.Enrollment.Operator), "" for none: the person the
	// hold step asks about (refuseHeldProof). It is the column as written, not session.Person,
	// which BROKER_POD_OPERATORS can remap for a pod (requests.Machine.operatorOf).
	enrollmentOperator string
	// session is the session a session proof's enrollment is, normalized as the policy reads it
	// from the row the proof's verification read (requests.Machine.ProvedSession): its actual
	// session, person, service and projects.
	session requests.SessionPrincipal
	// account is the caller BROKER_API_ACCOUNTS gives the service whose ServiceAccount token
	// authenticated the request: its name, which a handler that acts logs, and the powers that
	// name carries, which authenticate checks against the route's before the handler runs.
	account Account
	// proved is the account that token proved, the key BROKER_API_ACCOUNTS lists the caller
	// under, which introspectorAuth hands its handler and principal records.
	proved identity.Account
	// service is the login the ServiceAccount token that authenticated the request made,
	// machine.Service.VerifyServiceToken's own answer: the service that account logs in as,
	// the account whose token it presented, and the pod that token was bound to, empty for one
	// bound to none. serviceAuth hands the whole of it to the handler and says why all three
	// travel together.
	service machine.ServiceAccount
	// signIn is the broker sign-in session a request to the approval page carries, the zero
	// approval.Session when it carries none that is live.
	signIn approval.Session
	// operator is the account of the NATS writer hold's operator, the operator entry of
	// BROKER_NATS_SERVICES whose platform token authenticated the request.
	operator   string
	holdReader string
	// path is the operator or the move tool, whose platform token authenticated a request for a
	// session's mail path.
	path pathCaller
	// edge is the edge-listener entry of BROKER_NATS_SERVICES whose account the identity token
	// that authenticated the request names: the projects it may ask about.
	edge EdgeListener
}

// power is one authority over the broker a caller of an accountAuth route may hold: one bit, so
// a set of them is one value and an Account stays comparable. Every such route declares the one
// it needs and every caller name answers the ones it has, so a caller listed for one power never
// reaches a route that needs another.
type power uint

const (
	// noPower is the empty set, which no caller holds and no route may declare: a row that names
	// no power reaches nothing (may refuses it), and TestEveryAccountRouteDeclaresItsPower fails
	// on one.
	noPower power = 0
	// readsTokensBack is reading the broker's own access tokens back (RFC 7662).
	// Routes declaring it spend DefaultIntrospectionLimit before caller verification.
	// A resource server needs this and nothing else.
	readsTokensBack power = 1 << iota
	// relaysDecisions is reading what a person has to decide and relaying the decisions
	// themselves — approvals, denials, dismissals of an expired request and both revocations by
	// approver — and ending one of the broker's own access tokens (RFC 7009), which is that same
	// authority over a credential someone holds. It is an approval credential over every
	// person's secrets, so Dispatch's server alone holds it.
	relaysDecisions
	// readsGrantLog is reading every audit row of a closed period: the whole grant log, each row
	// naming the session that asked, the person behind it, the service the broker verified, the
	// secrets and the decision. A quarterly access review needs it to answer "who held what, and
	// who said yes" from the broker's own record rather than from anyone's recollection. It
	// grants nothing: it decides no request, releases no secret value and writes no row, so a
	// caller holding it alone can read the broker's history and change none of it.
	readsGrantLog
	// githubAppOperations is asking the broker to make a GitHub App operation (POST
	// /v1/github/app-operations): one fixed request to GitHub's API as the App the caller's binding
	// names, signed by the broker, whose answer is the caller's. Which operations a caller may name
	// is its row of appOperations, beside this; no operation mints a token, changes the App or its
	// webhook, or hands over the App's JSON Web Token.
	githubAppOperations
	// setsGroups is telling the broker who is a member of each group (PUT /v1/groups): the whole
	// set the broker keeps in its store (groups.Directory). A caller that wrote itself into a group
	// would be a member of it, so once the broker decides by that set this is an approval authority
	// over every group-owned secret, and the sync that reads the identity provider alone holds it,
	// under a name of its own, group-sync, which holds nothing else.
	setsGroups
	// servesSessions is telling the broker that the caller is about to serve a session on its old mail
	// path (oauthwire.FormServes), which stores that path for a session without one. It is a word of a
	// request that readsTokensBack already admits, so the handler asks for it and no route declares it.
	servesSessions
)

// Account is a caller of the accountAuth routes: the name BROKER_API_ACCOUNTS gives its
// ServiceAccount, the powers that name carries, and the names of the issuers its token is taken
// from. Only AccountFor builds one with powers, so a wiring site cannot invent a caller's
// authority, and the zero Account reaches no such route.
type Account struct {
	// Name is what the caller calls as, the identity a handler logs when it acts.
	Name   string
	powers power
	// Issuers is the names, in BROKER_K8S_OIDC_ISSUER, of the issuers a Kubernetes caller's token
	// is taken from, as its entry names them or, where it names none, the first issuer alone;
	// none for a Google caller.
	Issuers []string
	// Repositories is the repositories this account's App operations may name, owner/name or
	// owner/* patterns, as BROKER_GITHUB_APP_REPOSITORIES's entry for the account gives them: an
	// operation naming a repository none of them matches is 403 APP_REPOSITORY_NOT_PERMITTED. None
	// leaves the account's operations unscoped. It is the account's and not its caller name's,
	// since one name, legion-daemond, is every project's daemon, and each may name only its own
	// project's repositories.
	Repositories []string
}

// may reports whether this caller holds p. noPower is held by nobody, so a route that declares
// none is refused every caller rather than open to all of them.
func (a Account) may(p power) bool { return p != noPower && a.powers&p == p }

// ReadsTokensBack reports whether this caller reads one of the broker's access tokens back
// (readsTokensBack): config.Load refuses a BROKER_EXCHANGE_INTROSPECTORS entry that binds a token
// to a caller that does not, since the token would then be live to nobody.
func (a Account) ReadsTokensBack() bool { return a.may(readsTokensBack) }

// accountPowers is the broker's whole table of caller names: every name BROKER_API_ACCOUNTS may
// give a ServiceAccount, and what that name may do. dispatch is Dispatch's server, which relays a
// person's decisions, reads tokens back and makes the GitHub App operations it needs; listener is
// the Envoy listener, which reads a token back, says which session it is about to serve and relays
// no decision; token-reader is any other service that reads a token back, and does nothing else;
// access-review is the identity a quarterly access review calls as, which reads the grant log and
// nothing else; legion-daemond is the Legion daemons' service, which makes the App operations that
// read the App and its installations and nothing else; group-sync is the sync that tells the broker
// each group's members (PUT /v1/groups) and does nothing else. The review is a name of its own
// rather than another of Dispatch's powers because Dispatch's server already holds approval
// authority over every person's secrets: giving the whole audit trail to that same name would widen
// what one stolen token reads, while the review identity decides nothing and so is safe to hand to
// whoever runs the review. A new caller is a deliberate row here, since a name is an authority and
// not a label: a name this table does not know refuses the broker's boot.
var accountPowers = map[string]power{
	"access-review":  readsGrantLog,
	"dispatch":       readsTokensBack | relaysDecisions | githubAppOperations,
	"group-sync":     setsGroups,
	"legion-daemond": githubAppOperations,
	"listener":       readsTokensBack | servesSessions,
	"token-reader":   readsTokensBack,
}

// appOperations is, for each caller name holding githubAppOperations, the App operations it may
// name (wire.AppOperationRequest): Dispatch every one, the App webhook's delivery list, a delivery
// and its redelivery among them, since it sweeps the webhook's failed deliveries; the daemons'
// account, legion-daemond, the four reads of the App and its installations alone (appops.Reads),
// which a daemon's boot check and rate reading need. No other name holds the power, and a name it
// holds is a row here.
var appOperations = map[string][]string{
	"dispatch":       appops.All,
	"legion-daemond": appops.Reads,
}

// AppOperationsOf is the App operations the caller name may name, none for a name that does not
// hold githubAppOperations. config.Load holds each BROKER_GITHUB_APP_OPERATIONS entry to a name of
// this table.
func AppOperationsOf(name string) []string {
	return slices.Clone(appOperations[name])
}

// AccountFor answers the account a caller name carries, and whether the broker knows the name at
// all. config.Load calls it for each BROKER_API_ACCOUNTS entry, so an unknown name is refused at
// boot rather than silently becoming a caller that reaches nothing.
func AccountFor(name string) (Account, bool) {
	powers, known := accountPowers[name]
	if !known {
		return Account{}, false
	}
	return Account{Name: name, powers: powers}, true
}

// KnownCallers is every caller name the broker knows, sorted, so a refusal can name them all.
func KnownCallers() []string {
	return slices.Sorted(maps.Keys(accountPowers))
}

// routeHandler is a handler together with the authentication its signature needs, and, for a
// route a listed caller's ServiceAccount token authenticates, the power its caller must hold.
// Only the adapters below build one, and each fixes both halves: a handler taking a launcher
// credential can only ever run behind launcher authentication, so no route row can pair a
// handler with the wrong kind of caller.
type routeHandler struct {
	auth routeAuth
	// power is what a caller must hold to reach this route, noPower on every route no
	// ServiceAccount token authenticates.
	power power
	// hold is the route's hold step, which handle runs once authenticate has proved the caller and
	// before the route: it asks the hold gate (Deps.Hold) about the person the credential names,
	// and writes the refusal and reports true for a person it refuses. Nil is a route that asks the
	// hold nothing: one that only ends access or lists what to end, and the lease renewal.
	hold  func(s *server, w http.ResponseWriter, r *http.Request, who caller) bool
	serve func(s *server, w http.ResponseWriter, r *http.Request, who caller)
	// bound is how long handle lets the route work, authentication, the hold step and the handler
	// together, before it ends the request's context; zero leaves the request to
	// wire.RequestDeadline alone. Only bounded sets it.
	bound time.Duration
}

// bounded is h ending each request's context bound after handle starts it, inside
// wire.RequestDeadline, for a route whose callers give up before RequestDeadline: with bound below
// their timeout, a store or an upstream that stalls ends the request as the broker's own
// context.DeadlineExceeded while the caller still waits, so the handler writes its failure line
// and the answer is counted failed. A caller that leaves first still ends it as context.Canceled,
// which writes no line and is counted cancelled. Each bound and the callers it sits below are
// wire's (ReleaseDeadline, RelayedDeadline, OAuthDeadline, LossesDeadline). A row wraps its adapter in it,
// bounded(bound, adapter(…)), which is the one wrapper cmd/cipher-refgen reads the adapter out of.
func bounded(bound time.Duration, h routeHandler) routeHandler {
	h.bound = bound
	return h
}

// public is a route anyone may call, with no credential.
func public(h func(*server, http.ResponseWriter, *http.Request)) routeHandler {
	return routeHandler{auth: authNone, serve: func(s *server, w http.ResponseWriter, r *http.Request, _ caller) { h(s, w, r) }}
}

// launcherAuth is a route for a machine's launcher (agent-secrets-helper, or the Legion daemon),
// which signs each call's Proof header with the key its machine login's credential is bound to.
// Once the proof and the credential check, its hold step asks the hold gate (Deps.Hold) about the
// person the credential names as its operator (refuseHeldLauncher): one Dispatch holds is refused
// 403 MEMBERSHIP_HELD, and every person is 503 HOLD_UNCHECKABLE while the gate cannot decide. A
// service's login names no operator and is asked nothing.
func launcherAuth(h func(*server, http.ResponseWriter, *http.Request, enroll.Credential)) routeHandler {
	return routeHandler{auth: authLauncher, hold: (*server).refuseHeldLauncher, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.launcher)
	}}
}

// launcherEndAuth is launcherAuth without the hold step, for the routes that only end access or
// list what to end: a person Dispatch holds may call them, because they only end or list access.
func launcherEndAuth(h func(*server, http.ResponseWriter, *http.Request, enroll.Credential)) routeHandler {
	return routeHandler{auth: authLauncher, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.launcher)
	}}
}

// sessionAuth is a route for an enrolled agent session, which signs each call's Proof header with
// its own key, and which acts only on its own enrollment, requests and grants. Once the proof
// checks, its hold step asks the hold gate (Deps.Hold) about the person the session's enrollment
// names as its operator (refuseHeldProof): one Dispatch holds is refused 403 MEMBERSHIP_HELD, and
// every person is 503 HOLD_UNCHECKABLE while the gate cannot decide. A pod's enrollment names no
// operator and is asked nothing.
func sessionAuth(h func(*server, http.ResponseWriter, *http.Request, requests.SessionPrincipal)) routeHandler {
	return routeHandler{auth: authProof, hold: (*server).refuseHeldProof, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.session)
	}}
}

// sessionEndAuth is sessionAuth without the hold step, for the routes that only end access: a
// session whose person Dispatch holds may call them, because they only end access.
func sessionEndAuth(h func(*server, http.ResponseWriter, *http.Request, string)) routeHandler {
	return routeHandler{auth: authProof, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.enrollment)
	}}
}

// renewAuth is session authentication for the one route that gives an ended enrollment a distinct
// refusal. A skewed/malformed proof remains PROOF_INVALID; only proof.ErrNotLive is
// ENROLLMENT_NOT_LIVE so the pod renewer can stop rather than retry an enrollment that cannot
// recover. It asks no hold: a session renews its lease while Dispatch holds its person, so a hold
// ends no session.
func renewAuth(h func(*server, http.ResponseWriter, *http.Request, string)) routeHandler {
	return routeHandler{auth: authRenewProof, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.enrollment)
	}}
}

// accountAuth is a route for a service calling the broker with its own Kubernetes ServiceAccount
// token: Dispatch's server, which lists what waits on a person, relays a person's machine-login
// decisions, dismissals and revokes, and links the broker's own page for a secret request; and
// whatever resource server reads a token back through introspection. The token is verified
// against the Kubernetes issuer it names and its account must be one BROKER_API_ACCOUNTS lists,
// from an issuer its entry names, and the handler is given that entry's name — the caller's
// identity, which it logs when it acts.
//
// Each such route declares the power its caller must hold, and the caller's name answers the
// powers it has (accountPowers), which authenticate checks before the handler runs: being listed
// reaches the routes of that caller's own powers and no others.
func accountAuth(needs power, h func(*server, http.ResponseWriter, *http.Request, string)) routeHandler {
	return routeHandler{auth: authAccount, power: needs, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.account.Name)
	}}
}

// accountOrOperatorAuth is accountAuth for a route that the operator entry of BROKER_NATS_SERVICES
// may call too, with the platform token that operatorAuth's routes take. A token that is not the
// operator's is judged as accountAuth's is, also where the broker names no operator, so the power is
// asked of a listed caller alone. A token for a NATS audience whose issuer could not be read is
// 503 ISSUER_UNAVAILABLE with Retry-After. The operator's token of a pod or an account that has been
// ended is 403 service_ended, and 503 DATABASE_UNAVAILABLE while that cannot be read (admitOperator).
// The handler is given the name that the answer's record
// has for the caller, which it logs when it acts, and the operator's account, "" for a listed caller.
func accountOrOperatorAuth(needs power, h func(s *server, w http.ResponseWriter, r *http.Request, callerName, operator string)) routeHandler {
	return routeHandler{auth: authAccountOrOperator, power: needs, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.principal(authAccountOrOperator).recorded, who.operator)
	}}
}

// introspectorAuth is accountAuth for the routes whose answer depends on which listed account
// calls: scalar and batch introspection, which answer a token BROKER_EXCHANGE_INTROSPECTORS binds
// to other accounts not live (oauth.Provider.IntrospectAs, oauth.Provider.IntrospectBatch). Its
// handler is given the caller's entry, as BROKER_API_ACCOUNTS lists it, and the account that the
// caller's token proved.
func introspectorAuth(needs power, h func(*server, http.ResponseWriter, *http.Request, Account, identity.Account)) routeHandler {
	return routeHandler{auth: authAccount, power: needs, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.account, who.proved)
	}}
}

// accountScopedAuth is accountAuth for a handler that reads the caller's whole entry and not its
// name alone: the App operations, which hold an account to the repositories its entry names
// (Account.Repositories).
func accountScopedAuth(needs power, h func(*server, http.ResponseWriter, *http.Request, Account)) routeHandler {
	return routeHandler{auth: authAccount, power: needs, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.account)
	}}
}

// serviceAuth is a route for a service calling the broker with its own Kubernetes ServiceAccount
// token, the account BROKER_SERVICE_LOGINS lets log in as that service — a deployment's Legion
// daemon, which registers the pods it starts and releases the session names it registered. The
// token is verified and mapped to its service by the check a token login makes
// (machine.Service.VerifyServiceToken). The handler is given that check's own answer, one
// machine.ServiceAccount: the service the caller logs in as, the account whose token it
// presented, and the pod that token was bound to. The account and the pod come with it because
// BROKER_SERVICE_LOGINS may name an account BROKER_SERVICES binds to a service: every pod of such
// an account logs that service in, so a caller here may be the very pod a request names, and the
// account and the pod uid are what tell the two apart.
//
// An account that BROKER_POD_OPERATORS maps to a person is refused, 403 PERSON_ACCOUNT
// (serviceCaller), for a token bound to a pod and for a token bound to no pod. A person's pod
// calls no route of this class. Nor does a pod that the operator has ended, 403 service_ended.
//
// It is a class of its own rather than a power of accountAuth's because the two lists are two
// authorities: BROKER_API_ACCOUNTS names the callers that relay a person's decisions and read
// tokens back, and a daemon that registers its own pods is not one of them. A deployment already
// lists its per-project daemons in BROKER_SERVICE_LOGINS for their token logins, so the class
// needs no new login. The login is all a release needs, and a registration needs an entry of
// BROKER_POD_REGISTRARS too (registerPodSession), since a session pod logs in as a service as
// well. A release is the login account's (releasePodSessions): it releases every registration
// that account wrote of the names it sends, whichever of its pods wrote it. So every pod of an
// account paired with itself in BROKER_POD_REGISTRARS logs in as that registrar and can release
// every registration the account wrote, by session name alone, with no token of the pod whose
// trade it ends. Every pod that runs as any registrar's account logs in as that registrar in the
// same way and can release every registration that account wrote. So a deployment lists as a
// registrar only an account whose pods may end the trades of every pod that account registers. An
// account paired with itself is the common case of an account whose pods may not.
func serviceAuth(h func(*server, http.ResponseWriter, *http.Request, machine.ServiceAccount)) routeHandler {
	return routeHandler{auth: authService, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.service)
	}}
}

// edgeListenerAuth is a route for an edge listener: an Envoy listener that serves the sessions of
// the projects its entry names to agents outside the deployment's network. It calls with its own
// identity token, the one a listed caller presents (a projected ServiceAccount token for the
// broker's audience, or a Google identity token), verified the same way, and is known by the
// edge-listener entry of BROKER_NATS_SERVICES that names that token's account and, for a
// Kubernetes token, its issuer, not by BROKER_API_ACCOUNTS. The handler is given that entry, whose
// projects are the only ones it may ask about.
func edgeListenerAuth(h func(*server, http.ResponseWriter, *http.Request, EdgeListener)) routeHandler {
	return routeHandler{auth: authEdgeListener, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.edge)
	}}
}

// signInAuth is a route of the broker's own approval page, for a person in a browser signed in to
// the broker itself (OpenID Connect with the broker's own client, BROKER_SIGNIN_*). The handler is
// given the session the request's __Host-broker-session cookie names, or the zero session when it
// names none that is live, since what that means is the route's to answer: the page starts a
// sign-in, a decision answers a page linking the record it names. Every route of the class spends
// its source address's DefaultAccountLimit bucket first (authenticate), so no
// caller drives a record read, a token request to the sign-in provider or a session write
// unmetered. Mounted only when the broker builds its approval page, which every broker does but
// one with BROKER_SIGNIN=off.
func signInAuth(h func(*approval.Page, http.ResponseWriter, *http.Request, approval.Session)) routeHandler {
	return routeHandler{auth: authSignIn, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s.deps.Approval, w, r, who.signIn)
	}}
}

// operatorAuth is a route of the NATS writer hold, or the one that ends a pod or an account,
// for its one caller: the operator entry of
// BROKER_NATS_SERVICES, presenting its own platform token (Authorization: Bearer), the
// Kubernetes ServiceAccount token for the NATS audience that the auth service verifies the
// operator's connection by. The token is verified with the auth service's own verifier
// (NATSHold.OperatorToken), held to the hour the auth service holds every service's token to, and
// must name the operator entry's account, from an issuer that entry names; anything else, every
// other entry's token and a person's broker token among them, is 403 not_operator. A person's
// broker token is also every session that person's agents run, so it cannot single out one
// operator. A token whose check reached no verdict because its issuer's discovery document has
// not been read or its key set could not be read is no refusal: 503 issuer_unavailable with
// Retry-After (operatorCaller). A token of a pod or an account that the operator has ended is 403
// service_ended, and 503 DATABASE_UNAVAILABLE while that cannot be read, in the broker's database or,
// where the broker cuts connections, in the login's (admitOperator). Every route of the class spends its source address's
// DefaultAccountLimit bucket first (authenticate), so a flood of forged tokens costs no
// verification. The handler is given the operator's account, which every row it writes names as
// its writer.
//
// It is a class of its own rather than a power of accountAuth's because the operator is no caller
// BROKER_API_ACCOUNTS lists: its authority is the operator entry of the NATS auth service's list,
// and its token is minted only under a person's approved release of the operator's credential.
func operatorAuth(h func(*server, http.ResponseWriter, *http.Request, string)) routeHandler {
	return routeHandler{auth: authOperator, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.operator)
	}}
}

// sessionMoveAuth is a route of a session's mail path, for its two callers: the operator entry of
// BROKER_NATS_SERVICES and each session-move entry, the move tool's, presenting its own platform
// token (Authorization: Bearer) for the NATS audience, checked as operatorAuth's is, with no
// signature of the request. Any other token, a session's own among them, is 403 not_operator, before
// the address, the query or the body of the request is judged, so its caller learns nothing of them.
// A token whose check reached no verdict because its issuer could not be read is no refusal: 503
// issuer_unavailable with Retry-After. A token of a pod or an account that the operator has ended is
// 403 service_ended, and 503 try_again with Retry-After while that cannot be read. Every route of the
// class spends its source address's DefaultSessionPathLimit bucket first (authenticate). The handler is
// given the caller's account, which the change it makes is recorded under, and whether it is the operator.
func sessionMoveAuth(h func(*server, http.ResponseWriter, *http.Request, pathCaller)) routeHandler {
	return routeHandler{auth: authSessionMove, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.path)
	}}
}

func holdReadAuth(h func(*server, http.ResponseWriter, *http.Request, bool)) routeHandler {
	return routeHandler{auth: authHoldRead, serve: func(s *server, w http.ResponseWriter, r *http.Request, who caller) {
		h(s, w, r, who.holdReader != "")
	}}
}

type apiRoute struct {
	Method  string
	Pattern string
	Handler routeHandler
}

// routes is the one list of the broker's routes; a new route is a new row here, never a bare
// mux.HandleFunc. The comment above each row says what the route does; the broker's generated
// HTTP reference (cmd/cipher-refgen, published at
// https://cybermonklabs.github.io/legion/broker/reference/api/) prints it and refuses a row without one.
func routes() []apiRoute {
	return []apiRoute{
		// The broker's own OAuth 2.0 authorization server metadata (RFC 8414): its issuer, its
		// token, device authorization, introspection and revocation endpoints, the grants it
		// serves, how a client authenticates at the token endpoint, the algorithms a DPoP proof
		// may be signed with, and the subject token types its RFC 8693 exchange takes. It names
		// the device code and the device authorization endpoint only while the broker serves
		// the device grant, which is while BROKER_MACHINE_LOGIN_URL is set. It needs no
		// credential: it is what a client reads before it holds one, and every word of it is
		// already public in the broker's own reference. Mounted only when the broker runs its
		// OAuth provider, since with none it would name endpoints that are not there.
		{http.MethodGet, "/.well-known/oauth-authorization-server", public((*server).authorizationServerMetadata)},
		// Enroll a session's or pod's signing key under the caller's machine credential. Where
		// BROKER_PROJECT_ACCESS_URL is set, an enrollment under a person's machine login or pod
		// login is made only once Dispatch has said what kind of member that person is: a
		// restricted member's is refused 403 RESTRICTED_MEMBER_ENROLLS_NOTHING, and every one is
		// refused 503 MEMBER_KIND_UNCHECKABLE while that cannot be read from Dispatch. The broker
		// keeps the kind Dispatch last answered for each person, so while Dispatch does not answer
		// a person it last answered a full member enrolls as one; a person it last answered a
		// restricted member, or of whom it keeps no kind, is refused 503.
		{http.MethodPost, "/v1/enrollments", launcherAuth((*server).createEnrollment)},
		// Revoke an enrollment made under the caller's machine credential's operator, or a pod
		// enrollment the caller's own machine credential made.
		{http.MethodDelete, "/v1/enrollments/{id}", launcherEndAuth((*server).deleteEnrollment)},
		// Answer which pod enrollments the caller's account launched still carry something for the
		// named sessions, so a Legion daemon frees a session id it holds only once the answer is
		// empty. The body names 1 to 4096 session ids of 1 to 255 bytes each (400
		// INVALID_SESSION_IDS otherwise, as for a body that is no such object), read one id at a time
		// and refused at the entry past 4096. Its cap is the longest list those bounds allow with
		// every byte of every id escaped as \u00XX, about 6 MiB, in place of the 1 MiB of every other
		// JSON route (413 REQUEST_TOO_LARGE past it). It answers each pod enrollment of one of the ids
		// that the next enrollment of that id under a login of the caller's account could take from:
		// a live one whatever it holds, a dormant one while it holds a live grant or a pending
		// request, and never one ended for good, nor one a login of another account launched,
		// another daemon's pods of the same id and pod account among them. A credential whose login
		// names no account, one a person approved through a code, is 403 SERVICE_LOGIN_REQUIRED
		// before its body is read.
		{http.MethodPost, "/v1/enrollments/carried", launcherAuth((*server).carriedEnrollments)},
		// Log a service in with its own projected Kubernetes ServiceAccount token, which no person
		// approves: answers its launcher credential's id and expiry.
		{http.MethodPost, "/v1/launcher-credentials/token", public((*server).tokenLogin)},
		// Start a person's machine login as an OAuth device authorization (RFC 8628): answers the
		// device code the machine polls with and the code the person types. Rate-limited per source
		// address and per person its login_hint names; mounted only when the broker runs its OAuth
		// provider. It works for at most 8 seconds (wire.OAuthDeadline), less than the 10 the
		// shortest of its callers waits, so a store that does not answer is the broker's 500
		// server_error before that caller gives up.
		{http.MethodPost, "/v1/oauth/device_authorization", bounded(wire.OAuthDeadline, public((*server).deviceAuthorization))},
		// Exchange an approved device code, or a refresh token, for a DPoP-bound token pair naming the
		// machine login's launcher credential; mounted only when the broker runs its OAuth provider.
		// It works for at most 8 seconds (wire.OAuthDeadline), less than the 10 the shortest of its
		// callers waits, so a store that does not answer is the broker's 500 server_error before
		// that caller gives up.
		{http.MethodPost, "/v1/oauth/token", bounded(wire.OAuthDeadline, public((*server).oauthToken))},
		// Read one of the broker's access tokens back (RFC 7662): whether it is live and, when it
		// is, the session, the person and the projects it carries, and the key it is bound to. A
		// token whose entry BROKER_EXCHANGE_INTROSPECTORS binds is live to the accounts it names
		// alone. With envoy_path=stored in the form, the answer also names the mail path of the
		// token's session as it is stored now. With envoy_serves=legacy beside it, which listener
		// alone may send, a session without a path first gets legacy where the hub would store that
		// for the token. Mounted only when the broker runs its OAuth provider. Its declared
		// readsTokensBack power selects the separate introspection bucket, once per request before
		// verification.
		{http.MethodPost, "/v1/oauth/introspect", introspectorAuth(readsTokensBack, (*server).introspect)},
		// Read up to 50,000 access tokens in one primary statement, then ask the hold gate once
		// per distinct person. Results preserve every input position, including duplicates,
		// as an answer or a scalar refusal, and a token whose entry BROKER_EXCHANGE_INTROSPECTORS
		// binds is live to the accounts it names alone, as on the scalar route. The streamed JSON
		// body is at most 32 MiB, with invalid input or an excess token refused 400. This spends
		// the introspection bucket once before verification and runs under the existing 45-second
		// request deadline.
		{http.MethodPost, "/v1/oauth/introspect/batch", introspectorAuth(readsTokensBack, (*server).introspectBatch)},
		// End one of the broker's own access tokens (RFC 7009), an exchanged pod's or workflow
		// run's included, which nothing else can end before its own expiry: the form names the
		// token, the client it was issued to, and optionally which kind to look for first. It
		// needs relaysDecisions rather than readsTokensBack because ending one of the broker's
		// tokens is the same authority class as ending a machine login or a grant, both already
		// behind that power; a caller listed only to read a token back must not be able to end
		// one. Mounted only when the broker runs its OAuth provider. It works for at most 8 seconds
		// (wire.OAuthDeadline), less than the 10 the shortest of its callers waits, so a store that
		// does not answer is the broker's 500 before that caller gives up.
		{http.MethodPost, "/v1/oauth/revoke", bounded(wire.OAuthDeadline, accountAuth(relaysDecisions, (*server).revokeOAuthToken))},
		// Register that one pod may exchange under one session name: the row the token exchange
		// reads before it mints a token for a pod of an account that fixes no session, written by
		// the deployment's own daemon as it starts that pod. A name's first registration binds it,
		// for good, to the daemon that wrote it, and another daemon's registration of the name is
		// 409 SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR. Mounted only when the broker runs its OAuth
		// provider.
		{http.MethodPost, "/v1/oauth/exchange/pod-sessions", serviceAuth((*server).registerPodSession)},
		// Release session names the caller's login account registered: each live registration of
		// each name that the account wrote, whichever of its pods wrote it, is marked released, so
		// the token exchange refuses the trade under it of the pod the registration names, and the
		// name stays bound to that account, as it is for good. Mounted only when the broker runs
		// its OAuth provider.
		{http.MethodPost, "/v1/oauth/exchange/pod-sessions/release", serviceAuth((*server).releasePodSessions)},
		// Register that the tmux pane of a box proving one key may trade under one session name,
		// the role's: the row the token exchange reads before it admits the pane's trade, which
		// names the answer's machine as its subject (the pane-session subject token type) and
		// carries no machine token, written by the box's own daemon as it starts the pane. The
		// caller presents the box's machine subject token as its bearer and its type in
		// X-Subject-Token-Type, verified as the exchange verifies a subject token, and must be
		// listed in BROKER_PANE_REGISTRARS. A name belongs, for good, to the person its registration
		// records, which the first registration the route lets through writes: the person the machine
		// that wrote it acts for. A registration of the name that the route's 400 and 403 checks let
		// through, by a machine acting for another person, is 409
		// SESSION_NAME_HELD_BY_ANOTHER_REGISTRAR. A name registered before migration 0073 records no
		// person until then, and belongs meanwhile to the person its first machine's entry names now
		// or, where no entry lists that machine now or its entry names none, to that machine alone,
		// so another machine's registration of it is that 409 as well. Mounted only when the broker
		// runs its OAuth provider.
		{http.MethodPost, "/v1/oauth/exchange/pane-sessions", public((*server).registerPaneSession)},
		// Release the caller's machine's registration of one pane session name at a generation
		// at most the one named, so the token exchange admits no pane's trade under it; a
		// registration of a later generation stays live. The caller authenticates as at the
		// registration. Mounted only when the broker runs its OAuth provider.
		{http.MethodPost, "/v1/oauth/exchange/pane-sessions/release", public((*server).releasePaneSession)},
		// Extend the calling session's lease.
		{http.MethodPost, "/v1/enrollments/{id}/renew", renewAuth((*server).renewEnrollment)},
		// Describe the caller's enrollment, pending requests and live grants.
		{http.MethodGet, "/v1/enrollments/self", sessionAuth((*server).readSelf)},
		// Request secrets: the policy grants or denies them at once, or a person must approve them.
		// Where BROKER_PROJECT_ACCESS_URL is set, a session whose person Dispatch calls a
		// restricted member is denied every secret, restricted-member, and a session whose person's
		// kind cannot be read from Dispatch is refused 503 MEMBER_KIND_UNCHECKABLE, no request
		// written; while Dispatch does not answer, a person it last answered a full member is read
		// as one, from the kind the broker keeps.
		{http.MethodPost, "/v1/requests", sessionAuth((*server).createRequest)},
		// Read a request the calling session's owner made: its person, its Legion claim or its
		// machine, or, for a session that records no owner, the session alone; with ?wait=N (whole
		// seconds, 1 to 20), hold the read while it is pending, answering as soon as it is decided
		// or once N seconds pass. The answer names the session that made the request, its reason,
		// its names and when it was made. Every other session is 403 NOT_YOURS. Before that, a
		// session other than the one the request hangs off is answered 404 NOT_FOUND, as for an id
		// no request has, when the request touches a private Dispatch project the session cannot
		// see (one its own credential does not name, or whose list no longer holds its person),
		// whoever owns it, and 503 PROJECT_ACCESS_UNAVAILABLE while Dispatch cannot say.
		{http.MethodGet, "/v1/requests/{id}", sessionAuth((*server).readRequest)},
		// Verify and record a Linux grading installation from its experiment identity, resolved
		// workflow pins and exact push. Only a session that acts for a configured installer may
		// admit, for a repository of the configured owner; any other session, the writer among
		// them, is 403 install_unverified before any GitHub read and stores nothing. The broker
		// reads the push and the caller file from GitHub through its own App. A new operation must
		// push after every admission of its run.
		{http.MethodPost, ordinaryInstallRoute, sessionAuth((*server).admitOrdinaryGrade)},
		// List verified installations and their scheduled observation tickets, cutoffs and read
		// budgets. With exactly one admission, observation and previous query parameter, resume
		// that installation from the previous closed observation. Requires the configured writer.
		{http.MethodGet, ordinaryInstallRoute, sessionAuth((*server).ordinaryGradeInstalls)},
		// Store a configured installer's request that the writer retire the stored admission of a
		// run whose install push it names: a JSON body of run_uuid (32 lower-case hex digits) and
		// push (the push's after revision, 40 lower-case hex digits), and no query. 200 answers the
		// admission and the stored request, also for a repeat, which changes nothing, even after a
		// later push superseded the admission. Any other session, the writer among them, is 403
		// install_unverified and stores nothing. No such admission is 404 install_unknown, more
		// than one is 409 install_ambiguous, and one with no request that a later push of its run
		// superseded is 409 install_superseded; none of these stores anything.
		{http.MethodPost, ordinaryInstallRoute + "/retire-request", sessionAuth((*server).requestOrdinaryGradeRetirement)},
		// Retire a stored admission once its run has ended: 204, also when it is already retired.
		// No query and no body. A retired admission gets no ticket, resume, import or read. An
		// unknown admission is 403 install_unverified. Requires the configured writer.
		{http.MethodPost, ordinaryInstallRoute + "/{admission}/retire", sessionAuth((*server).retireOrdinaryGradeInstall)},
		// Read candidate workflow runs for the named admission and observation. The start and end
		// query parameters are RFC 3339 timestamps. Requires the configured writer.
		{http.MethodGet, ordinaryObservationRoute + "/runs", sessionAuth((*server).ordinaryGradeRuns)},
		// Record the configured writer's durable import receipt for this observation: 204, also for
		// the same receipt again. A receipt with another journal reference for a producer that
		// already has one is 409 import_conflict and changes nothing.
		{http.MethodPost, ordinaryObservationRoute + "/import", sessionAuth((*server).acknowledgeOrdinaryGradeImport)},
		// Read the GitHub resource permitted by the named admission and observation. Requires the
		// configured writer. A validated response is 200 with JSON, plain text or a ZIP archive
		// according to the resource. A verified deleted ref or missing artifact can return an
		// empty 404, and an expired artifact can return an empty 410.
		{http.MethodGet, ordinaryObservationRoute + "/github/{path...}", sessionAuth((*server).ordinaryGradeGitHub)},
		// Cancel a pending request of the same owner. A body also checks the caller's session
		// when known. The read's private-project refusals apply.
		{http.MethodPost, "/v1/requests/{id}/cancel", sessionEndAuth((*server).cancelRequest)},
		// Release a live grant's values to the session that holds it. Every other session is 403
		// NOT_YOURS, but one the grant's private project hides it from, as the read's rule says, is
		// answered 403 GRANT_NOT_LIVE, as for an id no grant has, and 503 PROJECT_ACCESS_UNAVAILABLE
		// while Dispatch cannot say; neither releases anything. Where BROKER_PROJECT_ACCESS_URL is
		// set, a restricted member's session is refused 403 GRANT_NOT_LIVE and the grant ended, and
		// one whose person's kind cannot be read from Dispatch is refused 503
		// MEMBER_KIND_UNCHECKABLE with nothing released; while Dispatch does not answer, a person it
		// last answered a full member is read as one, from the kind the broker keeps. It works for
		// at most 25 seconds (wire.ReleaseDeadline), less than the 30 its callers wait, so a store
		// or an upstream that does not answer is the broker's failure, with its line, before they
		// give up.
		{http.MethodPost, "/v1/grants/{id}/values", bounded(wire.ReleaseDeadline, sessionAuth((*server).grantValues))},
		// End a grant of the caller's enrollment. A body also checks the caller's session when
		// known (403 NOT_YOURS on mismatch). A grant the read's private-project rule hides is
		// answered 404 NOT_FOUND, as for an unknown grant. Dispatch access failures return 503;
		// neither revokes anything.
		{http.MethodPost, "/v1/grants/{id}/revoke", sessionEndAuth((*server).revokeGrant)},
		// List the undecided requests and machine logins the named person is asked to decide, each
		// with its state, pending or expired, and its deadline, and each secret request with the
		// broker's own page where it is decided. A request for a shared secret is listed for the
		// person responsible for the agent that made it, or for everyone when no person is. With
		// no ?state=, it is every record still pending by what is stored, newest first, an overdue
		// one included until the expiry sweep ends it. Each ?state=pending or ?state=expired asks
		// for that state: the records a decision may still settle, and the records whose deadline
		// passed before anybody decided them that nobody has dismissed, before the sweep and after
		// it, the pending ones first and each state newest first. Any other state is 400
		// STATE_INPUT. A person Dispatch calls a restricted member is no approver of a secret or of
		// a service's machine login, so their list holds no secret request and no service's login
		// an older broker opened, even one naming them, and while Dispatch cannot say what kind of
		// member the person is it holds none of those either; the person's own machine logins stay
		// on it. While Dispatch does not answer, a person it last answered a full member is read as
		// one, from the kind the broker keeps, and is listed as while it answers. It works for at
		// most 4 seconds (wire.RelayedDeadline), less than the 5 Dispatch waits, so a store that
		// does not answer is 500 INTERNAL before Dispatch gives up.
		// With ?limit=, one or more and held at 200, and at least one ?state=, it answers a page of
		// those records and next_after, which is the ?after= of the next page; the last page has
		// none. The pages hold pending and expired records in one order, by requested_at and then
		// record_id: newest first, or oldest first with ?sort=requested_at, which every page of one
		// list sends alike. A page can hold fewer records than its limit and still name a next one,
		// and is empty only where no record follows. A record that expires between two pages of both
		// states keeps its place. One decided before its own page is read, and with the newest first
		// one made after the first page, is on none of them. A page asked for in any other way, and
		// ?sort= without a page, is 400 PAGE_INVALID.
		{http.MethodGet, "/v1/pending", bounded(wire.RelayedDeadline, accountAuth(relaysDecisions, (*server).listPending))},
		// Count the records GET /v1/pending lists for the named person in each ?state= asked for,
		// under the same rules, time limit and failures. With no ?state=, it counts the records they
		// can still decide, those of ?state=pending.
		{http.MethodGet, "/v1/pending/count", bounded(wire.RelayedDeadline, accountAuth(relaysDecisions, (*server).countPending))},
		// Approve a pending machine login as the named person, who must type its code: the broker
		// takes the person's name on the caller's word, from a listed service's ServiceAccount
		// token whose name carries relaysDecisions. It reads the record only once the caller is
		// authenticated, so a caller with no token, or one the broker does not accept, is refused
		// the same whether the id names a record or not, and an id no record has is 404 NOT_FOUND.
		// A secret request is decided only on the broker's own page by a person signed in to the
		// broker, so for one this answers the listed caller 403 DECIDE_ON_BROKER_PAGE naming that
		// page (or naming none, on a broker that signs nobody in), or 403 JUDGE_DECIDES while the
		// model judge holds it, writing nothing. To a person a private project hides the request
		// from — the body's approver, or a body naming none — it is the same 404 NOT_FOUND as an id
		// no record has, and while Dispatch cannot say whether the person may see it, 503
		// PROJECT_ACCESS_UNAVAILABLE.
		{http.MethodPost, "/v1/credential-requests/{record}/approve", accountAuth(relaysDecisions, (*server).approveRecord)},
		// Deny a pending machine login as the named person, who must type its code, on the
		// caller's word and behind the same authentication and the same power as approve. A
		// service's login a broker from before token logins opened is denied by anyone signed in
		// but a person Dispatch calls a restricted member, who is no approver of a secret: 403
		// NOT_APPROVER, and 503 MEMBER_KIND_UNCHECKABLE while Dispatch cannot say what kind of
		// member the person is, denying nothing; while Dispatch does not answer, a person it last
		// answered a full member is read as one, from the kind the broker keeps. A
		// secret request is refused the same way, writing nothing: 404 NOT_FOUND to a person its
		// private project hides it from, as for an id no record has, 503 PROJECT_ACCESS_UNAVAILABLE
		// while Dispatch cannot answer for it, and otherwise 403 JUDGE_DECIDES or 403
		// DECIDE_ON_BROKER_PAGE naming the page where a person signed in to the broker denies it.
		{http.MethodPost, "/v1/credential-requests/{record}/deny", accountAuth(relaysDecisions, (*server).denyRecord)},
		// Dismiss an expired credential request, a secret request or a machine login whose deadline
		// passed before anybody decided it, as the named person, for good: it leaves every list
		// that asks for expired records, the person's own and, for a shared request, everybody's.
		// An id no record has, and a secret request of a private project the person may not see,
		// are one 404 NOT_FOUND, and a request Dispatch cannot answer for is 503
		// PROJECT_ACCESS_UNAVAILABLE, dismissing nothing. A record that can still be decided is 409
		// RECORD_PENDING, and one that was decided, or cancelled before its deadline, is 409
		// RECORD_TERMINAL. A second dismissal answers the first one's values and writes nothing.
		// A person Dispatch calls a restricted member dismisses only their own machine logins: a
		// secret request, or a service's login an older broker opened, even one naming them, is 403
		// NOT_APPROVER to them, saying why, and while Dispatch cannot say what kind of member the
		// person whose list holds such a record is, its dismissal is 503 MEMBER_KIND_UNCHECKABLE,
		// dismissing nothing; while Dispatch does not answer, a person it last answered a full
		// member is read as one, from the kind the broker keeps. The
		// person is the login the body names, which the broker takes on the caller's word: a
		// dismissal decides nothing and releases nothing.
		{http.MethodPost, "/v1/credential-requests/{record}/dismiss", accountAuth(relaysDecisions, (*server).dismissRecord)},
		// Find a pending machine login by the confirmation code its machine shows.
		{http.MethodPost, "/v1/machine-logins/lookup", accountAuth(relaysDecisions, (*server).lookupMachineLogin)},
		// List the machine logins the named person may revoke, every service's, such as the Legion
		// daemon's, whoever approved it, the person's own machines', and the logins of the person's
		// own pods, that are not revoked and are unexpired or expired with a session still running,
		// each naming who approved it. A person's pod login is a token login of a Kubernetes account
		// that BROKER_POD_OPERATORS maps to a person, made with a token of one of its pods or with
		// one bound to no pod, or of a person's pod of a role namespace, made with its own pod's
		// token as the person its owner label named. It carries a service and a subject, but only
		// that person's list holds it, and its person field names that person. A person Dispatch
		// calls a restricted member is listed their own machines' and pods' logins alone, and so is
		// anyone while Dispatch cannot say what kind of member the person is, but for a person it
		// last answered a full member, read as one from the kind the broker keeps while Dispatch
		// does not answer. The person is the one the caller names. The operator entry of
		// BROKER_NATS_SERVICES may call it too, for when Dispatch is away, and gets the person's own
		// machines' and pods' logins alone.
		{http.MethodGet, "/v1/launcher-credentials", accountOrOperatorAuth(relaysDecisions, (*server).listLauncherCredentials)},
		// End a machine login, expired or not: a service's (its token login, or one a person approved
		// before token logins) as anyone signed in, a person's machine's as the person who approved
		// it, and a person's pod login as the person BROKER_POD_OPERATORS maps the pod's account to
		// or, for a person's pod of a role namespace, as the person its owner label named, and as
		// nobody else. Its launcher proofs stop authenticating and every session it enrolled, pods
		// included, ends with its grants and pending requests. The revoke does not keep a pod out:
		// the pod logs in again with its token under a new login while BROKER_SERVICE_LOGINS names
		// its account, or, for a person's pod of a role namespace, while the cluster still holds the
		// pod and its namespace's roster group lists its owner. That login acts for the person only
		// while BROKER_POD_OPERATORS still maps the account to the person, or a read of that roster
		// group two hours old or newer lists them (enroll.Service.ActingPerson). A person Dispatch
		// calls a restricted member ends their own logins alone: a service's is 404 NOT_FOUND to
		// them, as an id no login has, and so it is to anyone while Dispatch cannot say what kind of
		// member the person is, who still ends their own, but for a person it last answered a full
		// member, read as one from the kind the broker keeps while Dispatch does not answer. The
		// revoking person is the login the request names, which the broker still takes on the
		// caller's word: a revoke only takes power away. The operator entry of BROKER_NATS_SERVICES may
		// call it too, for when Dispatch is away, and names the person in the same field: it ends that
		// person's own machines' and pods' logins alone, a service's and another person's being 404
		// NOT_FOUND to it, and the audit record then names that operator, not the person, as the one
		// who revoked.
		{http.MethodPost, "/v1/launcher-credentials/{id}/revoke-by-approver", accountOrOperatorAuth(relaysDecisions, (*server).revokeLauncherCredential)},
		// List the live grants the named person's Live grants page shows: each grant whose
		// recorded approver is the person, the model judge's approvals in the person's stead
		// included; each grant whose approver is a group whose last good read lists the person,
		// however old that read is; and each grant of a session that acts for the person now
		// (operatorOf), automatic or approved. A grant the model judge approved for a shared
		// secret records anyone as its approver, and an automatic grant records none, so each is
		// listed only to the person whose session holds it now: an automatic grant of a pod that
		// acts for no person (a service's pod, or a person's pod that BROKER_POD_OPERATORS no
		// longer maps or whose role namespace's roster group no longer admits its person) is on no
		// list. A grant whose approver is the person, or whose session acts for them, is listed
		// whatever project it touches. The former person of such a person's pod lists only the
		// pod's grants whose recorded approver is that person or one of their groups, naming no
		// operator. Any other grant of a private project the person may not see is left out, and
		// one Dispatch cannot answer for is left out while it cannot. A person Dispatch calls a
		// restricted member lists the grants of the sessions that act for them alone, and no grant
		// through an approver or a group. While Dispatch cannot say what kind of member the person
		// is, the list holds those grants alone too; while Dispatch does not answer, a person it
		// last answered a full member is read as one, from the kind the broker keeps. The list
		// does not bound the revoke below, which decides by its own rule. The person is the one
		// the caller names.
		{http.MethodGet, "/v1/grants", accountAuth(relaysDecisions, (*server).listGrantsForApprover)},
		// End a grant as its approver or as the person its enrollment acts for (a person's pod acts
		// for no one once BROKER_POD_OPERATORS no longer maps it, or its role namespace's roster
		// group no longer admits its person), whatever project it touches and whether or not
		// Dispatch answers for it, or, for a grant the model judge approved in anyone's stead, as
		// anyone the grant's private project, if it has one, lets see it. The operator's
		// revoke also withholds the secrets the grant's request got automatically from that session,
		// even when the grant had already ended: its other grants that got them automatically end
		// too, and it asks before it gets them again. To anyone else, a grant id no grant has and a
		// grant a private project hides from the person are one 404 NOT_FOUND, a grant Dispatch
		// cannot answer for is 503 PROJECT_ACCESS_UNAVAILABLE, and a grant they may see that names
		// them nowhere, of an approver other than anyone, is 403 NOT_APPROVER. A grant an adoption
		// moved to another box each time the revoke read it, three times in a row, is 409
		// GRANT_MOVING. A person Dispatch calls a restricted member ends a grant only as the person
		// its enrollment acts for, and one the grant admits only as an approver is 403
		// NOT_APPROVER, saying why. Each of these revokes nothing. While Dispatch does not answer
		// what kind of member the person is (a timeout, a failed connection, a 408 or a 429
		// whatever its body names, a gateway's 502, 503 or 504, Dispatch's own DATABASE_UNAVAILABLE,
		// DATABASE_BUSY or OIDC_ISSUER_UNAVAILABLE, or a 500 naming no code or INTERNAL, which it answers
		// while its database fails), a person it last answered a full member is read as one, from
		// the kind the broker keeps, and revokes as while it answers; for anyone else, only the
		// person the grant names as its approver ends it as an approver. Every revoke through a
		// group or as anyone by such a person then, whatever session holds the grant, and every
		// revoke while Dispatch answers anything else the broker cannot read (a refused account, a
		// kind this broker does not know, another code, a certificate or a name that does not
		// resolve), is 503 MEMBER_KIND_UNCHECKABLE, revoking nothing. A grant on a person's session
		// can still be ended then by that person, its operator, who asks Dispatch nothing; a grant
		// on a session that acts for no person (a service's pod, a person's pod that
		// BROKER_POD_OPERATORS no longer maps or whose role namespace's roster group no longer
		// admits its person, or a machine's own session) is ended through the broker by nobody but
		// its named approver until Dispatch answers. A revoke whose caller hung up after the
		// member-kind read is 503 REQUEST_ENDED. The revoking person is the login the request
		// names, which the broker still takes on the caller's word: a revoke only takes power away.
		// It works for at most 4 seconds (wire.RelayedDeadline), less than the 5 Dispatch waits, so
		// a store that does not answer is 500 INTERNAL before Dispatch gives up.
		{http.MethodPost, "/v1/grants/{id}/revoke-by-approver", bounded(wire.RelayedDeadline, accountAuth(relaysDecisions, (*server).revokeByApprover))},
		// List the sign-ins the named person made on their machines with `agent-secrets login`,
		// by machine: one row per box key they signed in with and have not revoked, each naming
		// the machine's Google account, the box key's thumbprint, and when the sign-in was made
		// and last used. The person is the one the caller names, as it is for every list
		// Dispatch's server relays. The operator may call it too, for when Dispatch is away.
		{http.MethodGet, "/v1/person-signins", accountOrOperatorAuth(relaysDecisions, (*server).listPersonSignIns)},
		// End one of the named person's sign-ins: that box key trades no token at the exchange
		// again, and every access token already minted on that box under that sign-in ends in
		// the revoke's own transaction, so none of them outlives it. The person's sign-ins on
		// their other boxes keep working, and the box signs in again with a key of its own. The
		// revoking person is the one the request names, which the broker takes on the caller's
		// word: a revoke only takes power away. The operator may call it too, for when Dispatch is
		// away, and names the person in the same field; the audit record then names the operator,
		// not the person, as the one who revoked.
		{http.MethodPost, "/v1/person-signins/{id}/revoke", accountOrOperatorAuth(relaysDecisions, (*server).revokePersonSignIn)},
		// End everything one Google account holds under an address another account now holds,
		// whenever it was issued, and refuse it anything new there: a Dispatch that records
		// accounts is to call it when another account takes an address it holds for a person
		// (Dispatch in this tree does not call it yet), naming the address, the identity
		// provider, the replaced account's `sub` and the holder's. Every sign-in on
		// a machine that account's person token made, every login of the address's own machines
		// it approved and every session on the broker's own approval page it signed in ends, with
		// the tokens and sessions each holds, and so does every row that records no account; the
		// holder's, and a service's login, are untouched. From then on a sign-in trade with that
		// account's token is refused invalid_grant, an approval by it 403 APPROVER_REPLACED and
		// its sign-in to the approval page 403, and a revoke naming it as the holder stops
		// refusing it. A repeat ends nothing and answers zeros. The broker takes the accounts on
		// the caller's word, which does more than take power away: naming the holder lifts the
		// refusal an earlier revoke recorded for that account, and nothing else.
		{http.MethodPost, "/v1/person-subjects/revoke", accountAuth(relaysDecisions, (*server).revokePersonSubject)},
		// Take the losses of access that Dispatch tells the broker of, 1 to 500 in one request: a
		// person lost a project, a full member became a limited one, or a project turned private,
		// which is everybody's loss of it. Each access token and each stored grant that a loss
		// names ends at once, whoever may still hold it. A token that was asked for before the
		// loss, and would have been stored after it, is refused temporarily_unavailable, and the
		// copies of the broker that cut the hub's connections cut those of the ended tokens. A loss
		// is known by its id, so one that is told again ends nothing. One that names a person or a
		// project that the broker holds nothing of ends nothing either and is no refusal. 204 says
		// yes to every loss of the request, and any other answer to none, so the caller tells all of
		// them again. It works for at most 15 seconds (wire.LossesDeadline), less than the 20
		// Dispatch waits.
		{http.MethodPost, "/v1/access-losses", bounded(wire.LossesDeadline, accountAuth(relaysDecisions, (*server).tellLosses))},
		// Read the broker's grant log for one closed period, for a quarterly access review:
		// every audit row between ?since and ?until (RFC 3339, half-open), oldest first, each
		// naming the session that wrote it, that session's person, the service the broker
		// verified, the secrets asked for and their decisions, the state, the approver and who
		// decided. ?after resumes after an id and ?limit bounds the page, which is a thousand
		// rows at most. ?until must be at least an hour before now, so that every row of the
		// period has committed before the review reads it. It is the one route readsGrantLog
		// reaches: the review reads the broker's record and changes nothing in it.
		{http.MethodGet, "/v1/grant-log", accountAuth(readsGrantLog, (*server).listGrantLog)},
		// Tell the broker every group's members, the whole set at once, as a sync outside the
		// broker read them from its identity provider: {"as_of": the RFC 3339 time the sync read
		// them, "groups": {"<group address>": ["<member address>", …], …}}. It replaces the set
		// the broker keeps in its store (groups.Directory) in one transaction, so a group the body
		// leaves out is one the set does not hold from then on. A set whose as_of is not after the
		// held one is 409 GROUPS_OUTDATED, whose held_as_of is the held set's as_of, and writes
		// nothing; one more than a minute past the broker's clock is 400 GROUPS_AS_OF_AHEAD; a group
		// the body names twice, in one spelling or two, is 400 GROUP_NAMED_TWICE; a body that gives
		// as_of or groups twice, or any other key, is 400 GROUPS_BODY; a body past 8 MiB is 413
		// REQUEST_TOO_LARGE. No admission check reads the set yet: every group a secret, a
		// requesters entry or a roster names is still read from Google Workspace (groups.Reader).
		// Answers {"revision", "changed"}. It is the one route setsGroups reaches.
		{http.MethodPut, "/v1/groups", accountAuth(setsGroups, (*server).replaceGroups)},
		// Make one GitHub App operation as the App BROKER_GITHUB_APP_OPERATIONS binds the caller
		// to, and answer GitHub's answer as it came: its status, its body, and its Content-Type,
		// Link, Retry-After, X-RateLimit-* and X-GitHub-Request-Id, marked Cipher-Upstream:
		// github. The body is {"operation", …} and that operation's arguments alone: getApp (GET
		// /app), listInstallations (GET /app/installations, page and per_page 1 to 100),
		// getInstallation (installation_id), getRepositoryInstallation (owner, repo),
		// listHookDeliveries (GET /app/hook/deliveries, per_page and an optional cursor),
		// getHookDelivery and redeliverHookDelivery (delivery_id; the redelivery is POST
		// /app/hook/deliveries/{id}/attempts, sent once). Dispatch may make every operation, the
		// daemons (legion-daemond) the four reads alone, and an account
		// BROKER_GITHUB_APP_REPOSITORIES scopes names only its repositories, else 403
		// APP_REPOSITORY_NOT_PERMITTED. The broker signs the App's JSON Web Token itself, and no
		// URL, App id, header, permission or payload to sign is taken from the body; a field it
		// does not declare is 400 APP_OPERATION_INVALID, and every failure of the broker's own
		// carries its code and no Cipher-Upstream.
		{http.MethodPost, "/v1/github/app-operations", accountScopedAuth(githubAppOperations, (*server).appOperation)},
		// Answer an edge listener the repositories the issues of one project resolve to,
		// ?project=<KEY>, as Dispatch answers them (GET /api/v2/access/projects/{key}/repositories
		// at BROKER_PROJECT_REPOSITORIES_URL), read from Dispatch on every call and never kept:
		// {"project", "repositories": ["owner/name", …]}, [] when none. Only an edge listener
		// whose BROKER_NATS_SERVICES entry lists the project is answered; a project the entry does
		// not list is 403 PROJECT_NOT_LISTED and Dispatch is not asked. Whenever the broker cannot
		// get Dispatch's whole answer within 2 seconds (Dispatch's 503 or any other refusal, a
		// stall, a body it cannot read, or no BROKER_PROJECT_REPOSITORIES_URL at all) it is 503
		// REPOSITORIES_UNKNOWN, never a list; and past 16 calls of one edge listener waiting on
		// Dispatch at once on one broker process, 503 REPOSITORIES_BUSY. That bound is each
		// process's, so N replicas let one edge listener hold 16 × N calls on Dispatch: a guard on
		// Dispatch's load, not a security bound. The edge-listener entries are read whether or not
		// the broker runs the NATS auth service.
		{http.MethodGet, "/v1/project-repositories", edgeListenerAuth((*server).projectRepositories)},
		// List the calling credential's operator's own logins, their machines' logins and the token
		// logins of the accounts BROKER_POD_OPERATORS maps to them and of their pods of a role
		// namespace, as Dispatch's machine-logins page lists them, without the service logins that
		// page also lists. This route, the machine revoke below and the two grant routes refuse a
		// person's pod login 403 PERSON_POD_LOGIN and a service's login 403 SERVICE_CREDENTIAL
		// (operatorOf). The retire refuses neither.
		{http.MethodGet, "/v1/operator/machines", launcherEndAuth((*server).listOperatorMachines)},
		// End one of the operator's own logins: no proof signed with it authenticates again
		// and every session it enrolled ends. A service's login is not found here, like an unknown
		// id. Revoking the calling machine's own login ends this machine's access.
		{http.MethodPost, "/v1/operator/machines/{id}/revoke", launcherEndAuth((*server).revokeOperatorMachine)},
		// Retire the calling machine login after its machine logged in again: it enrolls nothing
		// more and cannot refresh, while the sessions it enrolled keep running and renewing with their
		// own keys. {id} must be the calling credential.
		{http.MethodPost, "/v1/operator/machines/{id}/retire", launcherEndAuth((*server).retireOperatorMachine)},
		// List the operator's grants exactly as Dispatch's Live grants page lists them (GET
		// /v1/grants): each live grant whose recorded approver is the operator or a group that
		// lists the operator, and each live grant of a session that acts for the operator now.
		{http.MethodGet, "/v1/operator/grants", launcherEndAuth((*server).listOperatorGrants)},
		// End a grant as the operator: the revocation Dispatch's page offers, which also withholds an
		// automatic grant's secrets from its session. It answers as the person's own revoke of the
		// grant does: a grant whose approver is the operator, or whose enrollment acts for the
		// operator (a person's pod acts for no one once BROKER_POD_OPERATORS no longer maps it, or
		// its role namespace's roster group no longer admits its person), is ended whatever project
		// it touches and whether or not Dispatch answers. Of any other grant, an id no grant has
		// and a grant a private project hides from the operator are one 404 NOT_FOUND, a grant
		// Dispatch cannot answer for is 503 PROJECT_ACCESS_UNAVAILABLE, and a grant the operator
		// may see that names them nowhere, of an approver other than anyone, is 403 NOT_APPROVER. A
		// grant an adoption moved to another box each time the revoke read it, three times in a
		// row, is 409 GRANT_MOVING. Each of these revokes nothing.
		{http.MethodPost, "/v1/operator/grants/{id}/revoke", launcherEndAuth((*server).revokeOperatorGrant)},
		// Store one of the calling machine login's operator's own credentials in their container,
		// <kind>.<the local part of their email>, of a kind BROKER_PERSON_CONTAINERS declares, for
		// a person of BROKER_PERSON_DOMAIN: the broker writes it with its own store credential, the
		// person as owner and the kind's tags, makes the container where there is none, rereads
		// the name and answers whether it serves it. The body is {"value", "tier"}, tier one the
		// kind offers or none for its first. A person's pod login is 403 PERSON_POD_LOGIN and a
		// service's login 403 SERVICE_CREDENTIAL; a broker that declares no kind is 403
		// PERSON_CONTAINERS_OFF; another person's container, a namespace the profiles file declares
		// and a person of another domain are 403 NOT_YOUR_CONTAINER; and a secret of the name that
		// is not the person's container of the kind's type is 409 CONTAINER_HELD, which writes
		// nothing. No answer quotes the value.
		{http.MethodPut, "/v1/operator/containers/{name}", launcherAuth((*server).writePersonContainer)},
		// The store, the namespace prefix, the agent-secrets key and the account or project it is
		// in, and the Google exchange audience: what the CLI needs so it and the broker never
		// disagree about which secret a name means. It needs no credential, because a machine's
		// CLI reads the exchange audience here before it holds any credential of the broker's, to
		// mint the identity token it trades for its first one, and the secret forms read the rest
		// under a cloud credential alone.
		{http.MethodGet, "/v1/settings", public((*server).readSettings)},
		// Reread one secret from the secret store now, as whoever just wrote it may ask: the change
		// is served, or gone, within seconds instead of at the next five-minute reload, on every pod.
		// Open to any caller, and rate-limited both per source address and over every caller at
		// once, since each reread holds the policy's writer lock while it reads; a reread only moves
		// the broker toward the store's own truth. A caller that sends no proof is answered 202 at
		// once, the same for every name, and the reread runs after that answer; a session that
		// signs the call is answered once the reread is done, with whether the broker now serves
		// the name, why not, and as which type; a proof the broker does not accept as a session's
		// is 401 PROOF_INVALID, whatever the name; and a session whose person Dispatch holds is
		// refused as on every session route, 403 MEMBERSHIP_HELD or 503 HOLD_UNCHECKABLE. It works
		// for at most 25 seconds (wire.ReleaseDeadline), less than the 30 its callers wait, so a
		// store that does not answer a session's reread is 500 INTERNAL before they give up; the
		// reread run after a 202 keeps its own 45 seconds.
		{http.MethodPost, "/v1/secrets/{name}/reread", bounded(wire.ReleaseDeadline, public((*server).rereadSecret))},
		// A person's approval page for one credential-request record, an HTML page on the broker's
		// own origin: the record's secret names, the enrollment the broker verified asked, the
		// session the request claims when it differs, the reason (empty only on a record an older
		// build wrote before the broker required one wherever a person decides), the
		// lifetime, the times, the approver and the state, one sentence saying what Approve gives
		// and for how long and one saying what Deny and the expiry do, then every other pending
		// secret request the person may decide, with Approve and Deny for each the person may
		// decide and one "Approve all N shown". It checks the id's shape, then the session, then
		// the record: a malformed id is a 400, a request with no live session, or with ?switch=1,
		// redirects to the sign-in provider and returns here, and only a signed-in person's
		// unknown record id, or a record a private project hides from them, is the one 404. A
		// machine login's record is printed with the note that it is decided by typing its code
		// on Dispatch's machine-login page, and offers no button.
		{http.MethodGet, "/approve/{record}", signInAuth((*approval.Page).ServeRecord)},
		// Decide records an approval page printed, as the signed-in person: a form from the
		// broker's own origin only, carrying the page's token, which binds it to the session and to
		// exactly the records the page printed with a button, for an hour. The session is read
		// again once the form has arrived, so one that ended while its body was on the way
		// decides nothing. Each record is decided on its own, and the answer is a 303 back to the
		// page, which says what became of each.
		{http.MethodPost, "/approve", signInAuth((*approval.Page).ServeDecide)},
		// Finish a sign-in to the approval page, the provider's redirect back with a code, checked
		// against the sign-in this browser started (its __Host-broker-signin cookie, used once):
		// state, PKCE, the ID token and the Workspace domain. A Google account that no longer
		// holds its address, which Dispatch named replaced, is refused 403 with no session. It
		// makes a new session recording the account that signed in, ending the one the browser
		// held, and answers a 303 to the record's page the sign-in started from.
		{http.MethodGet, "/signin/callback", signInAuth((*approval.Page).ServeCallback)},
		// Sign out of the approval page, from the broker's own origin only: the session ends and
		// its cookie is cleared, and the answer links back to the record.
		{http.MethodPost, "/signin/logout", signInAuth((*approval.Page).ServeLogout)},
		// Report the broker's sign-in: whether its sign-in provider accepted the broker's own
		// client at the last hourly check and when, when a person last signed in, when a
		// sign-in last failed and the coded reason it failed with, and when a decision was last
		// made on the approval page. It needs no credential because a production check fetches
		// it from a pod where no person is signed in, and because it names no login, no secret
		// and no provider's message: every word it answers is one of two closed sets this
		// broker chose (internal/cipher/store's signin_status). It spends its source address's
		// bucket in its own handler, as the page's routes spend it in authenticate, so this read
		// of the broker's own row is metered too.
		{http.MethodGet, "/signin/status", public((*server).signInStatus)},
		// The approval page's one stylesheet, embedded in the broker; it needs no credential and
		// spends no rate-limit bucket, since every page it dresses is read before anyone has
		// signed in and the bytes are the binary's.
		{http.MethodGet, "/approve/assets/approve.css", public((*server).approvalStylesheet)},
		// Report whether the broker can reach its database, and, where it runs the proxy, whether
		// the proxy holds an intermediate to sign with: 503 NO_INTERMEDIATE while it does not
		// (Deps.ProxyReady); 503 POLICY_STALE once the committed policy head is one this process
		// cannot reach, whose every decision it would refuse (Deps.PolicyReady); and, on a pod that
		// was not ready before and runs the NATS auth service, 503 LOGIN_LEVEL_PENDING until the hub
		// answers, for 10 seconds at most, and 503 LOGIN_LEVEL_REFUSED while the hub refuses each login
		// level this release offers, or the auth service's key (Deps.LoginReady). From SIGTERM
		// onward it answers 503 SHUTTING_DOWN instead
		// (Deps.Draining) while the process goes on serving every other route, which is what takes
		// a stopping pod out of its Service's endpoints before it stops accepting connections. So
		// this is a readiness probe and must never be used as a liveness probe: a liveness probe on
		// it would have the kubelet kill the container in the middle of the drain, dropping the
		// requests the pod was draining, and kill a pod still asking for its first intermediate.
		{http.MethodGet, "/healthz", public((*server).healthz)},
		// Read a transaction snapshot of the writer hold. Stored signed fields are unchanged;
		// database now and the separate effective phase/reason/instant let a census judge a release
		// without trusting the broker's process clock. X-Envoy-Hold-Snapshot: 1 requests verified
		// signature and shared-floor checks for every admitted caller; only accepted 200 or 404
		// no_row answers acknowledge version 1. Invalid present versions are 400 bad_request.
		// Admission runs first. Without the marker, operator reads retain stored-row semantics.
		// A token of a pod or an account that the operator has ended is 403 service_ended.
		// A 404 no_row carries hold_read, which must be false for usable census evidence.
		{http.MethodGet, "/v1/nats-hold", holdReadAuth((*server).readNATSHold)},
		// Move the writer hold's row, in one statement with its log row, from the gen the body
		// names to one above it: released to prepare with a new hold id, never empty and never one
		// an earlier hold held; prepare to held with the same hold id; prepare or held to released
		// with the same hold id, which the row keeps. The body is signed by a key of
		// BROKER_NATS_HOLD_SIGNING_KEYS over the gen it will store (400 bad_signature otherwise).
		// A move from an older row put back is 409 gen_mismatch with no row, and one from another
		// row at the gen the floor took (a fork), or whose gen the log already holds (a row put back
		// below the log), 409 below_floor with no row; a gen the row no longer holds is 409
		// gen_mismatch and a hold id not the row's 409 hold_mismatch, each with the row, and any
		// other move 400 bad_transition. A row signed more than five minutes from the broker's
		// clock, or more than five minutes before the latest signing time the floor took or the
		// log's verified entries hold, is 409 clock_skew, judged before the write, storing
		// nothing. The move commits before it answers, so every decision of the auth service that
		// starts after the answer reads the new phase.
		{http.MethodPut, "/v1/nats-hold", operatorAuth((*server).moveNATSHold)},
		// Write the writer hold's row while there is none, the first row or one a database admin
		// deleted, signed within five minutes of the broker's clock, the floor's latest time and
		// the log's (409 clock_skew otherwise, storing nothing), judged by the log's latest entry,
		// which must verify (409 below_floor otherwise, storing nothing): held with a hold id, only
		// after a prepare or held entry of that hold id, or released, only after a released entry,
		// a prepare entry of the hold id it names (409 hold_mismatch otherwise, naming that hold,
		// so the prepared hold is not left where no command reaches it), or a held one whose hold's
		// signed journal shows it ended (400 bad_transition otherwise, so no restore frees the
		// clients mid-hold, and a hold the log shows ended is not held again); and, whatever the
		// latest entry, never while any hold's journal, an ended hold's included, is below the
		// record floor, does not verify, or holds an entry whose hold row the verified log does
		// not hold or that names none (409 below_floor), nor while a hold's journal shows hold set
		// done, or hold set not done with the hold's held entry in the log, and no end (a done
		// hold release or hold abort, or a verified released entry naming the hold while its
		// journal shows hold release's or hold abort's intent as that command's latest entry and
		// no other intent pending) (400 bad_transition), each naming the hold, the log's latest
		// entry, and the key id of a signature whose key the list no longer holds; at one above
		// the highest gen nats_hold_log holds (1 for an empty log), signed over that gen. Another
		// gen is 409 gen_mismatch naming restore_gen, the gen to sign afresh, since the operator's
		// commands cannot read the log; a row that is there is 409 row_exists.
		{http.MethodPost, "/v1/nats-hold/restore", operatorAuth((*server).restoreNATSHold)},
		// Write one record of the hold the row names, whatever its phase: its cohort, its
		// conversion's saved set, its journal or its selection-recovery inputs, signed over the
		// gen it will store. expected_gen 0 inserts a record that is not there, and any other gen
		// updates the record that holds it, one above; a record moved since is 409 gen_mismatch,
		// and so is a write storing a gen at or below the record's floor (recordFloors), an insert
		// of a key the routes deleted while its signed delete verifies, and a hold id other than
		// the row's 409 hold_mismatch.
		{http.MethodPut, "/v1/nats-hold/records", operatorAuth((*server).putNATSHoldRecord)},
		// List one hold's records of one kind (?hold_id= and ?kind=), each with its gen, when it
		// was stored and its signature; a record below its floor, or one the floor has seen that
		// is now absent with no signed delete of it that verifies, is 409 below_floor.
		{http.MethodGet, "/v1/nats-hold/records", operatorAuth((*server).readNATSHoldRecords)},
		// Delete the cohort record of the hold the row names (?hold_id=, ?kind=cohort, ?key=,
		// ?gen=, ?sig=), for hold abort from prepare, which deletes it before it writes released,
		// and for hold abort on a row lost in prepare and restored released: signed over the
		// record's current gen (400 bad_signature otherwise), only while the row is prepare with
		// that hold id, or released with it while that hold's done record verifies and shows
		// prepare, or there is no done record (409 hold_mismatch otherwise), and only at that gen
		// (409 gen_mismatch otherwise). The same statement keeps the signed delete beside the
		// records, so every replica reads the cohort as deleted. No other kind is deleted, so the
		// journal outlives an abort.
		{http.MethodDelete, "/v1/nats-hold/records", operatorAuth((*server).deleteNATSHoldCohort)},
		// Write one family's cutover row, done by the hold's conversion or rolled_back by its
		// rollback, with hold_gen the hold row's current gen, only while the row is held with the
		// body's hold id (409 hold_mismatch, with the row, otherwise). The body is signed over that
		// gen, which the operator reads and verifies just before it writes; a signature over any
		// other gen is 400 bad_signature.
		{http.MethodPut, "/v1/nats-hold/cutover", operatorAuth((*server).putNATSHoldCutover)},
		// List every family's cutover row, each with its signature.
		{http.MethodGet, "/v1/nats-hold/cutover", operatorAuth((*server).readNATSHoldCutovers)},
		// End one pod of a service, or every token of one Google service account or AWS role up to now, on every
		// route of the broker and at the NATS hub. The broker's database takes the end first, and after it, in
		// transactions of their own, the end of the machine
		// logins that came from it and of the enrollments that run in the pod, or of the sessions that the
		// account's logins enrolled. The login's database takes it
		// next, in one transaction with the row that has the connections cut. From then on each token of the
		// pod, whatever its age, or each token of the account that was made at or before the end, is refused as
		// service_ended, with the broker tokens that were traded for it, and the hub's connections by them are
		// cut within 10 seconds. The answer is 200 only when both databases have confirmed the end. Otherwise it
		// is 503 DATABASE_UNAVAILABLE, which says what is not confirmed, and the operator sends the request
		// again. The answer counts the machine logins and the enrollments that the request ended, and names the
		// panes that an ended account registered, which go on. The other pods of the service go on. The same
		// request again answers the pod's first end, and ends an
		// account's newer tokens too; both cut once more. A Kubernetes account is 400 kubernetes_account, since
		// its good pods would stay out with the bad one until each has a new token. An AWS role is taken, and its
		// good tasks do stay out so, since its token names no task that could end alone. A body that names both or
		// neither, no reason, a pod by its name or an account that no setting could name is 400 bad_request, and so
		// is an AWS role at a broker without BROKER_NATS_AWS_AUDIENCE. A broker that cuts no connection stores the end for its routes alone and answers 409 cut_off, and the
		// operator sends the request again once it cuts them, for an account only within two hours.
		{http.MethodPost, natsEndsRoute, operatorAuth((*server).endNATSService)},
		// Read one session's mail path: the path the broker stores for it, legacy or native, none
		// without one, or unknown for a word that this release does not know, the path's random id
		// (link), what the session's program last said that it can run, both paths for an actor, and
		// each change of the path, with its own from_path_ends and from_path_ended. {session} is the
		// session's id, percent-encoded, and its capitals count. The read waits for a login or a change
		// that holds the path; a wait that lasts as long as the request may, and a store that cannot be
		// read, are 503 try_again with Retry-After.
		{http.MethodGet, "/v1/nats/sessions/{session}/path", sessionMoveAuth((*server).readSessionPath)},
		// Change one session's mail path for the move that the body's transfer names, from the path it
		// expects to the one it wants. after is the link of the stored path as the move read it at its
		// start: where the path has another link by now, the request is late, and it is 409 other_path,
		// whose message says whether the path differs or its link. The same request again changes
		// nothing and answers the first change with its own link and times, and the path as it is now,
		// before any refusal is considered; so a caller without an answer sends it again until it has
		// one, and one that waits for from_path_ended sends it until that is true. Else the first of
		// these that fits is the answer:
		// 403 not_operator for the move tool's from any, 400 invalid for a field that is missing,
		// unknown or senseless, 404 no_path, 409 other_path, change_open, transfer_used, old_path_ended,
		// program_too_old or not_offered, each with the session's path and its newest change. not_offered refuses no
		// change to native under the transfer that made the session's change to legacy. from none with
		// to legacy and no transfer stores a path only where the session has none and its newest change
		// is not to native, records no change, and answers the path the session then has. from any is
		// the operator's alone. With an after and the present path as to it gives the path a new link,
		// which the answer brings, so that each request that is under way for the session is late, and the
		// connections by the old link are cut where the broker cuts connections; it is 409 other_path, which is not kept, where the path or its link is
		// another one by now. Without an after it is for the time after a restore of the database that
		// holds the paths, and is taken only while the broker's setting says that the restore is not
		// finished: it stores the path whatever was stored, and a transfer with a place above the
		// session's newest one records it as that move's change. Over a stored word that this release
		// does not know, from any and from none first store the path of the session's newest change.
		// While that setting stands, from any without an after and from none alone are carried out: from
		// any with an after is 400 invalid, and each other request that is not invalid is 503 try_again
		// with Retry-After. A store that cannot be read is 503 try_again too.
		{http.MethodPut, "/v1/nats/sessions/{session}/path", sessionMoveAuth((*server).changeSessionPath)},
		// List each session whose mail path changed at or after ?changed_since= (RFC 3339, by the
		// database's clock), one page by session id, each with its path now and its newest change; one
		// that went there and back is in it, and one that began on native is not. ?after= is the next
		// of the page before, and the last page has none. A change that is being made is waited for, at
		// most 2 seconds, so none is missed; a wait that runs out and a store that cannot be read are
		// 503 try_again with Retry-After, never an empty list.
		{http.MethodGet, "/v1/nats/sessions", sessionMoveAuth((*server).readChangedSessions)},
		// End one session on the old mail path, legacy, for good: its row says ended from then on, its
		// connections by the old path are cut where the broker cuts connections, and no connection gives it
		// legacy again. It is for a session that nobody moves and that keeps the old path from ending. At its
		// next connection it gets native where a new session with its program would; else its program is told
		// old_path_ended, or program_too_old, and gets no mail. What it had not read is gone with it. The
		// operator's alone: any other caller, the move tool too, is 403 not_operator. The same request again
		// answers the first end. A session on native is 409 other_path, one without a path 404 no_path, each
		// with the session's path, and no reason is 400 invalid. While the broker's setting says that a restore
		// of the paths is not finished, and where the store cannot be read, it is 503 try_again with
		// Retry-After.
		{http.MethodPost, "/v1/nats/sessions/{session}/end", sessionMoveAuth((*server).endSession)},
		// Take back the end of the stack's old mail path, which a copy of the broker stores when it starts with
		// BROKER_NATS_SESSION_PROFILES at native. From then on sessions go to legacy again as the settings of
		// each copy say, a move back is possible, and a session that had ended only because the old path had is
		// on legacy again. The body is {"ended": false}, and nothing else is taken, 400 invalid. The operator's
		// alone, 403 not_operator for any other caller. The same request again changes nothing. A copy that is
		// itself set to native answers 409 setting_is_native, since its next start would end the old path
		// again. 503 try_again with Retry-After is as for the end of a session.
		{http.MethodPut, "/v1/nats/old-path", sessionMoveAuth((*server).resumeOldPath)},
	}
}
