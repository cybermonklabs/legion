package api

// broker_token.go is the credential that is not a bearer: an access token the secrets broker
// issued, presented under RFC 9449's DPoP scheme. internal/ciphertoken decides it; what is here
// is where that decision is made on a request, how it is carried to every layer that resolves
// the caller, what each refusal says, and what an open connection's heartbeat asks instead.
//
// A DPoP proof is single use by its 'jti' and 'htu' (store.DPoPProofs), which is what the two
// pieces below are for: decideBrokerToken decides a request's presentation once however many
// times its handler resolves the caller, and callerStillResolves asks a connection's broker only
// whether the token is still live, never checking the proof the upgrade already spent.

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// decideBrokerToken decides a request's DPoP presentation before its handler runs and carries
// the decision as the caller every layer behind it resolves (resolvedCallerKey), because a DPoP
// proof is single use: a route that resolves its caller more than once (an issue create is
// requireAuthenticated and then requireActor, and a keyed write resolves before its handler)
// would present one proof twice and refuse the second as the replay it would be. The refusal is
// carried too, so a caller is told why it was refused rather than told its sound proof was
// spent.
//
// It answers nothing itself: each route refuses a caller that does not resolve in its own way —
// a JSON error, a closed socket — and reaches this decision through optionalActor as it always
// has. A request presenting no such token passes straight through and is resolved where it
// always was. The one layer that reads the decision before the route resolves its caller is the
// limited-token gate inside it (refuseLimitedToken), which verifies no broker-issued token
// itself. It admits every credential class on caller-introspection routes. Elsewhere it
// refuses a read-only token outside the read class, a token that carries a cut on a read that
// holds no past answer, a results token outside the results list, and an approve-only token
// outside the approve list. A personal token is the gate's own to resolve, and the gate carries
// that result, its refusal included, as this carries its decision.
func (s *server) decideBrokerToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			handler(w, r)
			return
		}
		actor, human, err := s.brokerTokenActor(r)
		decided := resolvedCaller{actor: actor, human: human, err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, decided)))
	}
}

// callerStillResolves answers whether the caller a live socket was admitted as still resolves,
// which is what whileCallerResolves asks on that socket's every heartbeat. For every credential
// but one that is the request's own resolution, unchanged. The document socket asks something
// narrower, the sign-in cookie alone, which is all it is admitted by (signInStillResolves).
//
// The exception is a broker-issued token. The heartbeat's copy of the request still carries the
// proof that opened the connection, and that proof is spent: checking it again would be the
// replay it looks like and would close a sound socket on its first heartbeat. It authenticated
// the upgrade, so what is left to ask is whether the broker still holds the token live, which is
// ciphertoken.Verifier.Live. Nothing is admitted through this, only kept.
func (s *server) callerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		if s.deps.BrokerTokens == nil {
			return errNoBrokerConfigured()
		}
		_, err := s.deps.BrokerTokens.Live(r.Context(), r)
		return err
	}
	_, _, err := s.optionalActor(r)
	return err
}

// errNoBrokerConfigured is what a DPoP presentation is to a Dispatch with no broker: there is no
// such credential kind, and this is what an Authorization header that is not a bearer has always
// been here (auth.BearerToken reads no token from it).
func errNoBrokerConfigured() *apiError {
	return errorf(apicode.Unauthorized, "invalid bearer token")
}

// Credentials share this immutable writing expansion of the broker's person word.
var brokerPersonScopes = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeIssueCreate,
}

// brokerApproveOnlyScopes grants the ten resources, approve and issue-create, never p0.
// The ApproveOnly mark still restricts the token to the approve list. Every such credential
// shares this immutable set.
var brokerApproveOnlyScopes = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeApprove,
	model.ScopeIssueCreate,
}

// brokerSignInApproveScopes is a confirmed box sign-in's own fixed, shared grant set, with no p0.
// Nothing writes it or appends to it.
var brokerSignInApproveScopes = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeApprove,
	model.ScopeIssueCreate,
}

// brokerConsentedPersonP0Scopes expands the approved broker word person to the writing set and
// keeps approved p0. Every such credential shares it, so no request allocates one; nothing writes it.
var brokerConsentedPersonP0Scopes = []string{
	model.ScopeInbox,
	model.ScopeAsks,
	model.ScopeMessages,
	model.ScopePeople,
	model.ScopeSubscribers,
	model.ScopeDocuments,
	model.ScopeComments,
	model.ScopeCredentials,
	model.ScopeClaims,
	model.ScopeResults,
	model.ScopeIssueCreate,
	model.ScopeP0,
}

// brokerConsentedP0Scopes is a Dispatch sign-in's live grant set where its person approved the
// broker word p0 alone. Every such credential shares it; nothing writes it.
var brokerConsentedP0Scopes = []string{model.ScopeP0}

// An approved issue-create consent word stays its own grant and expands to no resource scope.
var brokerConsentedIssueCreateScopes = []string{model.ScopeIssueCreate}
var brokerConsentedIssueCreateP0Scopes = []string{model.ScopeIssueCreate, model.ScopeP0}

// daemonTokenScopes is the scopes of a Legion daemon's own broker token: model.ScopeLegionStatus
// alone, which proves that token for the records a daemon writes of an issue, its step records,
// its plans and its role holders (isIssueDaemon). It is a slice of its own, as brokerPersonScopes is, so no
// request allocates one and nothing appends to another credential's scopes. Read it, never write
// it: every daemon's credential shares this one slice.
var daemonTokenScopes = []string{model.ScopeLegionStatus}

// issueCreateScopes is the scopes of a marked project controller's own broker token:
// model.ScopeIssueCreate alone. It is a slice of its own, as brokerPersonScopes is, so no request
// allocates one and nothing appends to another credential's scopes. Read it, never write it:
// every marked controller's credential shares this one slice.
var issueCreateScopes = []string{model.ScopeIssueCreate}

// brokerTokenActor authenticates a caller presenting an access token the secrets broker issued,
// under the DPoP scheme: the broker is asked whether the token is live and the caller is held to
// the key that token is bound to (internal/ciphertoken). A verified caller is the session the
// token names, acting for the person it names, or, where the broker names none, for the service
// it names: the fleet of the machine holding it, the account an operator's entry lists, or a
// job's identity. It is never retried as another credential. The credential carries the token's
// project scope and its list as the broker answered them (model.Credential.ProjectScope,
// Projects), which is what tells the callers that name a service and no person apart.
//
// A job's token is one of those: the exchange mints it from a job entry, which names an identity
// (a pod's Kubernetes service account, a workflow, or a Google account), that identity's projects
// and no person. Its service is that identity, and its project scope is `named` with the one
// project its entry names or `public` with its entry's private projects, beside which it reaches
// every public project. It writes as its session, for its service and under no person:
// writeNeedsASignedInPerson lets a broker credential naming no person write under those two
// scopes alone (project_scope.go). A `named` one sets Actor.Project (below), so the project check
// judges it as it judges a person's named token for that project; a `public` one names no one
// project, so the project check holds it to none and its writes that belong to the deployment
// follow the rule of a token naming no project. It acts as no person and holds no OAuth scope,
// so every row requiring a scope turns it away (gateRouteScopes).
//
// A caller that names a service and no person under the project scope named and names no project
// is an account entry's that names no person and no project (cipher/identity/kubernetes's AccountEntry): its
// service is the account, system:serviceaccount:<namespace>:<name>, and its writes are recorded
// under that account, as the session the token names acting for that service and for no person
// (model.Actor.Service). writeNeedsASignedInPerson lets it write, since there is somebody to
// record the write under: the account the operator listed. It holds no OAuth scope, so every
// route requiring one refuses it (gateRouteScopes), and it names no project, so it writes
// wherever Dispatch's own rules let a credential naming none write.
//
// A caller that names a service and no person under the project scope person is a machine nobody
// has signed in on (`agent-secrets login`). It reads as any session does, and
// writeNeedsASignedInPerson refuses its every write at the one chokepoint, so no write is
// recorded for a machine nobody stands behind. It holds no OAuth scope either, so the rows a
// person's own credential reaches turn it away earlier still (gateRouteScopes): there is no
// person for it to act as.
//
// A read-only token writes nothing (ciphertoken.Caller.ReadOnly, which only a verifier built with
// Options.ServesReadOnly answers). It is the read entry's token, which names a service and no
// person and holds the scope read alone, or a token narrowed to reading because its trade asked
// for read, which names the person or the service, and the projects, that the same trade would
// have named without read: an account entry's naming no person among them, narrowed, names its
// account and writes nothing, as every read-only token does. The broker narrows no job's token.
// Its credential is marked read-only (model.Credential.ReadOnly), with the token's cut
// (model.Credential.Cut), and refuseLimitedToken answers it 403 READ_ONLY_TOKEN on every route
// outside the read class (routeDecl.Read, routeRow.Read) but the caller-introspection routes,
// and on GET /ws/live, ahead of the scope gate, the sign-in check, an account entry's write as its
// account and everything else the route does. A token that carries a cut is answered as of its
// cut on every read of kind answers (asOfGate); GET /api/v1/whoami and GET /api/v2/me name the cut
// (asOfCaller), and caller-introspection routes answer with no cut. Every other read and GET
// /ws/live answer it 403 AS_OF_TOKEN_NOT_SERVED. On a read it serves, it is the session it names,
// reading as that session does.
//
// A results token is held to its list the same way: the scope results alone, the project scope
// results, a person, one project and the CI run it was minted for (ciphertoken.Caller.ResultsOnly,
// which a verifier built with Options.ServesResults answers, and Dispatch's is). Its credential
// is marked results-only with the run (model.Credential.ResultsOnly, model.Credential.CI) and
// holds no OAuth scope, its project rides on model.Actor.Project as a named token's does, and
// refuseLimitedToken answers it 403 RESULTS_ONLY_TOKEN on every route that states neither
// ResultsScope (routeDecl.ResultsScope) nor CallerIntrospection, ahead of everything else the
// route does.
//
// Each refusal is its own code, and none of them repeats the token the caller presented:
//
//   - 401 BROKER_TOKEN_NOT_ACTIVE — the broker answered that the token is not live (unknown,
//     revoked or expired).
//   - 401 BROKER_TOKEN_PROOF_INVALID — the proof did not meet RFC 9449 Section 4.3: a bad
//     signature, a method or target URI that is not this request's, an 'iat' outside the window,
//     a missing or wrong 'ath', or a proof presented twice (a proof is single use by its 'jti'
//     and target URI).
//   - 401 BROKER_TOKEN_KEY_MISMATCH — a sound proof signed by a key that is not the token's
//     'jkt', which is what makes a stolen token useless.
//   - 401 BROKER_TOKEN_NOT_A_SESSION — the broker holds the token live, but it is not a
//     session's credential this verifier serves: every case ciphertoken.ErrNotASession lists,
//     the one list of them. Among them: it names no session, it names neither a person nor a
//     service, it was issued to a client other than the exchange a session's token comes from,
//     or its project scope and its scope are a shape no broker mints - the scope read or results,
//     a cut, or a run beside a project scope that writes, the project scope none, results or a
//     narrowed one in any shape but its own token's, a job's shapes broken (public beside a person
//     or a scope, named beside no person and a scope), or the scope approve outside the
//     approve-only shape (approve alone) or the confirmed box sign-in shape (person approve).
//     A machine login's own access token is also not a session credential. Dispatch records
//     every write under the session its credential proved, so it never lets a request body
//     name a session for a credential that names none.
//   - 429 BROKER_TOKEN_RATE_LIMITED — this source address has no introspection left in its
//     bucket; nothing was asked of the broker. The address is the one the router resolved under
//     DISPATCH_TRUSTED_PROXY_RANGES (auth.ForwardedAddress, which cmd/dispatch's
//     brokerTokenVerifier gives the verifier; the setting is in the configuration reference,
//     https://cybermonklabs.github.io/legion/dispatch/reference/configuration/). It carries the
//     wait in Retry-After as well as in its prose, as the broker's own 429s do.
//   - 503 BROKER_UNAVAILABLE — no usable broker answer was obtained, or local proof-verification
//     infrastructure failed. Replay-store errors can occur after the broker judged the token live.
//     Like OIDC_ISSUER_UNAVAILABLE, a 503 asks callers to retry instead of discarding a possibly
//     live token as refused. A broker-provided wait (ciphertoken.RetryAfter) is carried in
//     Retry-After, rounded up to whole seconds. For example, the broker answers 503 with a wait
//     when it cannot read the key set of Dispatch's own account token's issuer. Without a
//     broker-provided wait, no Retry-After is supplied.
func (s *server) brokerTokenActor(r *http.Request) (model.Actor, bool, error) {
	if s.deps.BrokerTokens == nil {
		return model.Actor{}, false, errNoBrokerConfigured()
	}
	caller, err := s.deps.BrokerTokens.Verify(r.Context(), r)
	switch {
	case err == nil:
	case errors.Is(err, ciphertoken.ErrNotActive):
		return model.Actor{}, false, errorf(apicode.BrokerTokenNotActive,
			"the secrets broker does not hold this access token as live")
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return model.Actor{}, false, errorf(apicode.BrokerTokenKeyMismatch,
			"the DPoP proof's key is not the key this access token is bound to")
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrNotPresented):
		return model.Actor{}, false, errorf(apicode.BrokerTokenProofInvalid,
			"the DPoP proof did not verify")
	case errors.Is(err, ciphertoken.ErrNotASession):
		return model.Actor{}, false, errorf(apicode.BrokerTokenNotASession,
			"this access token is not a session's credential: the secrets broker names no session for it")
	case errors.Is(err, ciphertoken.ErrRateLimited):
		wait := s.deps.BrokerTokens.RetryAfter()
		refusal := errorf(apicode.BrokerTokenRateLimited,
			"too many access tokens checked from this address; try again in %s", wait)
		// The one rounding every bucket of internal/ratelimit's refusals carries, the broker's
		// own 429s included, so a caller reads one wait the same way whichever refused it.
		refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		return model.Actor{}, false, refusal
	default:
		// The class only, as serviceTokenActor logs one: this runs before any authorization, so
		// anything the caller chose would be theirs to write into the operator's log.
		slog.Warn("dispatch: the secrets broker could not be reached to check an access token", "error", err)
		refusal := errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return model.Actor{}, false, refusal
	}
	// A writable token the broker scoped to its person holds the writing expansion set:
	// the ten resource scopes and issue creation, without approval or P0 authority.
	// On a broker that serves no approve capability, a box sign-in approves only after its
	// person confirms it as Dispatch's human caller. Only that caller decides.
	//
	// On a broker that serves the approve capability, every person's box sign-in can approve,
	// whatever its approve column holds. A sign-in whose person confirmed approve sends its
	// reviews and answers straight to Dispatch. Every other sign-in approves through Cipher's
	// proxy (grantApprove). A broker serves the capability when its profiles file holds a dpop
	// block named DISPATCH_APPROVE_TOKEN (approveCapabilityOf, cmd/cipherd/approve.go).
	//
	// A process that copies a sign-in's file holds that sign-in's approve where the person
	// granted it. With it, the process reviews documents, answers approval asks,
	// settles decision blocks, keeps blocks, and revokes the person's credential grants,
	// machine logins, sign-ins and personal tokens.
	// On a broker that serves no approve capability, such a process creates or approves no
	// credential, since such a credential would outlive the sign-in's revoke.
	// Dispatch marks the confirmed sign-in's token SignInApprove and refuses it on
	// the credential creation and approval routes.
	//
	// The exception: on a broker that serves the approve capability, grantApprove's
	// approve-only token reaches the machine-login and dispatch login decision routes, as it
	// does today.
	// There, such a process can approve a machine login or a dispatch login sign-in.
	// The broker binds the token to its own pod's key and spends it through the proxy without
	// releasing it. Dispatch gives it the ten resources, approve and issue-create
	// (brokerApproveOnlyScopes), never p0. refuseLimitedToken holds it to the routes that state ApproveOnly
	// (routeDecl.ApproveOnly), their /api/v2 successors and caller-introspection routes before
	// any route runs. A confirmed box sign-in holds those grants too, never p0.
	//
	// A token scoped to a project acts as no person and gets no resource scope, because the
	// deployment mapped it to a project, not to its person. A token naming a service and no
	// person acts as no person either, whatever scope the broker answered: no scope may let it
	// act as the session's own id on a route reading what belongs to a person. A job's token,
	// named or public, is one of those.
	// A Dispatch sign-in acts as its person even with empty consent. Its approved broker word
	// person expands to the writing set; approved issue-create and p0 stay exactly once.
	// It is the one broker-issued token that may hold p0, and never gains approve.
	//
	// A read-only token is read by its base word (ciphertoken.Caller.ProjectScope) as the same
	// token without read would be: one narrowed from a token that acts as its person still acts
	// as that person and holds the ten resource scopes; every other holds none. The broker's
	// read word is carried as the credential's ReadOnly mark, never live authority or a new act
	// scope. The broker's results word likewise marks ResultsOnly; it is no grant of Dispatch's
	// resource scope results.
	//
	// A token scoped to one project whose answer holds legion-status gets that scope alone
	// (daemonTokenScopes). The broker grants it to a Legion daemon's own token only. A named
	// token that names no project, including the shared public-session account's token, which
	// names a person, gets no scope: legion-status on it would prove it a daemon's own token for
	// the step records, the plans and the role holders of no one project (isIssueDaemon). Dispatch does not
	// check the token's session: the broker decides
	// who holds the scope. No credential holds it beside resource scopes, and no act records it:
	// the act of a proven session (bearerSessionActor) and of a person (actingPerson) records the
	// credential's scopes through actScopes, which leaves legion-status out. oneProject is also
	// the test for the one project the token may write (actor.Project, below), for a named token
	// or a results token, so the scope and project checks cannot drift apart. A results token
	// never holds legion-status.
	//
	// A token scoped to one project whose answer holds issue-create gets issueCreateScopes alone.
	// The broker grants it only to an account entry marked by
	// BROKER_EXCHANGE_ISSUE_CREATE_ACCOUNTS. A named token that names no project, including the
	// shared public-session account's token, gets no scope because oneProject is false. The
	// broker never grants issue-create beside legion-status; an answer that held both would get
	// daemonTokenScopes alone, since that case comes first below.
	oneProject := (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
	actsForPerson := caller.Person != "" && caller.ProjectScope == ciphertoken.ProjectScopePerson
	var scopes []string
	switch {
	case caller.ApproveOnly:
		scopes = brokerApproveOnlyScopes
	case caller.Approve:
		scopes = brokerSignInApproveScopes
	case actsForPerson && caller.ReadOnly:
		scopes = model.ResourceScopes
	case actsForPerson && caller.Consented != nil:
		// Fixed shared sets expand person once and keep an approved issue-create or p0 without
		// duplicates.
		person := slices.Contains(caller.Consented, model.PersonWord)
		issueCreate := slices.Contains(caller.Consented, model.ScopeIssueCreate)
		p0 := slices.Contains(caller.Consented, model.ScopeP0)
		switch {
		case person && p0:
			scopes = brokerConsentedPersonP0Scopes
		case person:
			scopes = brokerPersonScopes
		case issueCreate && p0:
			scopes = brokerConsentedIssueCreateP0Scopes
		case issueCreate:
			scopes = brokerConsentedIssueCreateScopes
		case p0:
			scopes = brokerConsentedP0Scopes
		}
	case actsForPerson:
		scopes = brokerPersonScopes
	case caller.LegionStatus && oneProject:
		scopes = daemonTokenScopes
	case caller.IssueCreate && oneProject:
		scopes = issueCreateScopes
	}
	actor := model.Actor{
		Kind: "session",
		ID:   caller.Session,
		// The broker proved this session, with or without a person behind it, so the credential
		// already names the agent behind the request and no request body has to name it, and the
		// actor is Proven: on the credential that acts and on every actor recorded from it
		// (bearerSessionActor), so the one author rule tells it from a session a body named. A
		// read-only token is marked as one, with the cut it reads at, a results token as such with
		// its run, and an approve-only token as one, which are what refuseLimitedToken reads and
		// the results route holds the result to; the project scope and the list are carried as the
		// broker answered them, the scope as its base word (ciphertoken.Caller.ProjectScope), which
		// is what writeNeedsASignedInPerson reads of a caller naming a service and no person: a
		// job's token and an account entry's token naming no person write, and a machine's nobody
		// signed in on does not. The principal is the one the listener records a registration on
		// this token as, which a successor's reply is held to.
		Credential: &model.Credential{
			ActsAsPerson:  actsForPerson,
			Scopes:        scopes,
			Session:       caller.Session,
			ReadOnly:      caller.ReadOnly,
			ApproveOnly:   caller.ApproveOnly,
			SignInApprove: caller.Approve,
			Cut:           caller.Cut,
			ProjectScope:  caller.ProjectScope,
			Projects:      caller.Projects,
			ResultsOnly:   caller.ResultsOnly,
			CI:            caller.CI,
			Principal:     caller.Principal(),
		},
		Proven: true,
	}
	// A caller names a person or a service, never both and never neither (ciphertoken.Caller),
	// and the two fields are set from the token alone, never from a body. whoami reports both.
	if caller.Person != "" {
		actor.Owner = &caller.Person
	}
	if caller.Service != "" {
		actor.Service = &caller.Service
	}
	// Only a token an operator's entry mapped to one project names that project, and a job's
	// named token, whose entry names one project, names it the same way, so the project check
	// judges the two alike. Such a token cannot reach a private project it does not name
	// (access.CredentialCovers). A target that resolves to no project or to nothing is still
	// refused it (withinProjectScope). A named token naming none (the shared public-session
	// account's, and an account entry's naming no person) writes wherever Dispatch's own rules let
	// it. ciphertoken refuses a named token naming two, and a named token naming no person, no
	// project and a service that is no account. A token narrowed from a named one names its
	// project too, as the project it reads as, and writes none.
	// A results token names its one project too, whose results are the only thing it writes.
	// A token acting as its person carries the list its trade asked for
	// (ciphertoken.Caller.Projects), and that list limits no write here: a dev box session's
	// person writes wherever they may, and the token of a machine naming a service and no person
	// names no project at all. A job's public token names no one project either, so it writes
	// wherever a token naming no project may: the private projects of its list, which the
	// credential carries (model.Credential.Projects), limit no write here. Nor does a token of the
	// project scope none, the read entry's or one narrowed from it, which names no project and
	// writes none.
	if oneProject {
		project := caller.Projects[0]
		actor.Project = &project
	}
	// The writer the line names: the person, or the service for a token that names none, under
	// serviceLoginPrefix, as requestKeyLogin spells a service. A results token's writer is the
	// session of its run, which the broker names under brokerResultsWriterPrefix: the airlock
	// authenticated the run, and the person its result entry names ran nothing and stays inside
	// the server (R12).
	writer := caller.Person
	switch {
	case caller.ResultsOnly:
		writer = caller.Session
	case writer == "":
		writer = serviceLoginPrefix + caller.Service
	}
	accesslog.Note(r.Context(), accesslog.KindBrokerToken, writer)
	return actor, false, nil
}

// brokerResultsWriterPrefix starts a results token's session, the writer its access-log line names
// (brokerTokenActor): the broker names every run of a result entry's workflow
// ci-results:<repository>/<workflow> (cipher's exchange.ResultSession). With serviceLoginPrefix it
// is how a broker token's writer that names no person is told from a person's login.
const brokerResultsWriterPrefix = "ci-results:"
