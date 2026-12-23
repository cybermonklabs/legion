package api

// broker_token.go is the credential that is not a bearer: an access token the secrets broker
// issued, presented under RFC 9449's DPoP scheme. internal/ciphertoken decides it; what is here
// is where that decision is made on a request, how it is carried to every layer that resolves
// the caller, what each refusal says, and what an open connection's check asks instead.
//
// A DPoP proof is single use by its 'jti' and 'htu' (dpopreplay.DPoPProofs), which is what the two
// pieces below are for: decideBrokerToken decides a request's presentation once however many
// times its handler resolves the caller, and brokerTokenStillLive, the one check that the checks
// of GET /ws/live and GET /ws/doc/{room} both ask, asks the broker only whether the token is still
// live, never checking the proof the upgrade already spent.

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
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
//
// The decision, the broker's introspection and the proof's spend among it, is the request's
// time on authentication (authTime), labelled as a broker-issued token's.
func (s *server) decideBrokerToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			handler(w, r)
			return
		}
		timed := authTimeOf(r.Context())
		timed.start()
		timed.name(credentialBrokerToken, nil, r)
		actor, human, err := s.brokerTokenActor(r)
		timed.stop()
		decided := resolvedCaller{actor: actor, human: human, err: err}
		handler(w, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, decided)))
	}
}

// brokerSocketKeptKey carries a broker-token socket's *brokerSocketKept on the request's context,
// shared between the upgrade's verification (brokerTokenActor), the fresh ask an upgrade makes
// once the answer that verification read has ended (brokerTokenLiveAtUpgrade), and each check
// (brokerTokenStillLive, which runs on a copy detached from the access-log line only, keeping
// every other context value).
type brokerSocketKeptKey struct{}

// brokerSocketKept is one broker-token socket's record of the verifier's kept answer for its
// token. until is when the last kept answer ends: first the one the upgrade's verification read
// (brokerTokenActor, ciphertoken.Verifier.VerifyKeptUntil), passed or not, then the broker's fresh
// answer where that end had passed by the upgrade's resolution (brokerTokenLiveAtUpgrade), then
// each check's. whileCallerResolves wakes at that end rather than up to CredentialCheck after it,
// and at once where it has passed, and each check bounds its wait at CredentialCheck past that end
// on the server's clock, however late the check starts.
type brokerSocketKept struct {
	mu    sync.Mutex
	until time.Time
}

func (k *brokerSocketKept) get() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.until
}

func (k *brokerSocketKept) set(until time.Time) {
	k.mu.Lock()
	k.until = until
	k.mu.Unlock()
}

// trackBrokerSocketKept attaches a per-socket brokerSocketKept to the request's context outside
// whileCallerResolves whenever the upgrade carries a DPoP token and a broker verifier is mounted.
// Non-broker upgrades pass straight through without allocating.
func (s *server) trackBrokerSocketKept(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented && s.deps.BrokerTokens != nil {
			r = r.WithContext(context.WithValue(r.Context(), brokerSocketKeptKey{}, &brokerSocketKept{}))
		}
		handler(w, r)
	}
}

// callerStillResolves answers whether the caller a live socket was admitted as still resolves,
// which is what whileCallerResolves asks at each of that socket's checks. For every credential
// but one that is the request's own resolution, unchanged. The document socket asks something
// narrower, the credential that admitted it and nothing beside it (documentSocketStillResolves).
//
// The exception is a broker-issued token. The check's copy of the request still carries the
// proof that opened the connection, and that proof is spent: checking it again would be the
// replay it looks like and would close a sound socket at its first check. It authenticated the
// upgrade, so what is left to ask is whether the broker still holds the token live, which is the
// one check both sockets ask of a token (server.brokerTokenCheck, brokerTokenStillLive), so a
// check added to it holds on the document socket too. Nothing is admitted through this, only
// kept.
func (s *server) callerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.brokerTokenCheck(r)
	}
	_, _, err := s.optionalActor(r)
	return err
}

// brokerTokenStillLive is the check an open socket asks at each of its checks of the
// broker-issued token its upgrade presented, the live socket's and the document socket's alike:
// whether the broker still holds the token live, read from the broker's answer alone and never
// from the proof the upgrade spent (ciphertoken.Verifier.LiveKeptUntil). It spends nothing of the
// source address's introspection bucket: the upgrade spent it, and a check each second would
// otherwise spend it at each kept answer's end, so a stranger who empties the bucket of an address
// that every client behind one load balancer shares would close every socket opened from it.
// register sets server.brokerTokenCheck to it.
//
// The check bounds its wait on the server's clock at CredentialCheck after the verifier's last
// kept answer ends (read from the socket's brokerSocketKept on r's context), however late the
// check starts: one whose timer fired past that end, or that began before it and found the
// verifier's answer gone, has what is left of that CredentialCheck and no fresh one, so no frame
// goes out more than CredentialCheck past the end of the broker's last answer. Only where there is
// no kept end, for instance on a direct call or a full verifier cache, does it wait CredentialCheck
// from now. An upgrade whose kept end had passed by the time it resolved its caller is admitted
// only on the broker's fresh answer (brokerTokenLiveAtUpgrade), so no socket's checks start from an
// end that passed by then. whileCallerResolves asks this only once the upgrade has
// resolved its caller, so no check's deadline ends the context the upgrade's verification waits
// on. A fresh live answer by then updates the kept end and keeps the socket open; no answer by
// then (ciphertoken.ErrBrokerUnreachable: slow or unreachable broker, or deadline elapsed even
// when joined to another caller's singleflight) returns identity.ErrCredentialExpired, so
// whileCallerResolves closes the socket with errCredentialExpired (reopen). LiveKeptUntil never
// answers ciphertoken.ErrRateLimited: a check that joined a request's flight the address bucket
// refused asks the broker again, spending nothing, within the same deadline
// (ciphertoken.Verifier.known), so an emptied bucket closes no sound socket. Every other error is
// the broker's answer and is returned as it is, which closes the socket as a revoke.
func (s *server) brokerTokenStillLive(r *http.Request) error {
	kept, _ := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	var from time.Time
	if kept != nil {
		from = kept.get()
	}
	if from.IsZero() {
		from = s.clock().Now()
	}
	return s.brokerTokenLiveFrom(r, kept, from)
}

// brokerTokenLiveFrom asks the broker's answer alone about the broker-issued token r presents
// (ciphertoken.Verifier.LiveKeptUntil), waiting for it until CredentialCheck past from on the
// server's clock, and moves kept, where r's socket has one, to the end of a live answer. Its
// answers are brokerTokenStillLive's.
func (s *server) brokerTokenLiveFrom(r *http.Request, kept *brokerSocketKept, from time.Time) error {
	if s.deps.BrokerTokens == nil {
		return errNoBrokerConfigured()
	}
	window := s.deps.CredentialCheck
	if window <= 0 {
		window = defaultCredentialCheck
	}
	checkCtx, cancel := s.clock().WithDeadline(r.Context(), from.Add(window))
	defer cancel()

	_, nextKept, err := s.deps.BrokerTokens.LiveKeptUntil(checkCtx, r)
	if err == nil {
		if kept != nil {
			kept.set(nextKept)
		}
		return nil
	}
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
		return identity.ErrCredentialExpired
	}
	return err
}

// brokerTokenLiveAtUpgrade admits a socket's upgrade whose broker-issued token's kept answer, the
// one its verification read (brokerTokenActor), had ended by the time the upgrade resolved its
// caller, as where the proof's spend outlasted it, only on the broker's fresh answer. The live
// socket's sight gate (liveSocketViewer) and the document socket's caller
// (decideDocumentSocketCaller) wait for it before anything admits the upgrade and before the
// socket's checks start, so the checks ask nothing again for the end that passed.
//
// It is one ask of the broker's answer alone, as a check's (brokerTokenLiveFrom), so the spent
// proof is never presented again. The upgrade waits on it to resolve its caller, so it is a span
// of the upgrade's time on authentication (authTime). It waits for the broker CredentialCheck from
// now on the server's clock, and within socketCheckBound on the real clock (startBoundedCheck). A
// live answer moves the kept end on and admits the upgrade; the broker's refusal is the one a
// request with the token gets (brokerTokenRefusal), and no answer in time is errCheckPastBound,
// which both sockets answer 500 INTERNAL (socketCheckRefusal).
//
// Where nothing has ended it asks nothing and admits the upgrade: r carries no kept end
// (brokerSocketKept), its end is the zero time, or its end is still to come. An end still to come
// can pass before the upgrade is answered, as during the live socket's viewer read. The socket's
// first check then wakes at that end and, as for any open socket, closes it by that end plus one
// CredentialCheck unless the broker answers it live (brokerTokenStillLive).
func (s *server) brokerTokenLiveAtUpgrade(r *http.Request) error {
	kept, _ := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	if kept == nil {
		return nil
	}
	until, now := kept.get(), s.clock().Now()
	if until.IsZero() || until.After(now) {
		return nil
	}
	timed := authTimeOf(r.Context())
	timed.start()
	err := <-s.startBoundedCheck(r, func(r *http.Request) error { return s.brokerTokenLiveFrom(r, kept, now) })
	timed.stop()
	if err != nil {
		return socketCheckRefusal(r, err)
	}
	return nil
}

// errNoBrokerConfigured is what a DPoP presentation is to a Dispatch with no broker: there is no
// such credential kind, and this is what an Authorization header that is not a bearer has always
// been here (auth.BearerToken reads no token from it).
func errNoBrokerConfigured() *apiError {
	return errorf(apicode.Unauthorized, "invalid bearer token")
}

// brokerPersonScopes is the person scope alone (brokerTokenActor). It is the default for
// broker tokens acting for their person, including read-only ones. A confirmed box sign-in,
// an approve-only token and a Dispatch sign-in each use a different scope set. Every credential
// using this slice shares it, as personCredential shares model.Scopes, so a request allocates
// none. Nothing writes it.
var brokerPersonScopes = []string{model.ScopePerson}

// brokerApproveOnlyScopes is what an approve-only token holds (brokerTokenActor): the person and
// approve scopes, never p0, which of the broker-issued tokens only a Dispatch sign-in's holds,
// where its person ticked it. It is a slice of its own, as brokerPersonScopes is, so no request
// allocates one; nothing writes it.
var brokerApproveOnlyScopes = []string{model.ScopePerson, model.ScopeApprove}

// brokerSignInApproveScopes is the shared scope set of a confirmed box sign-in. Nothing writes it.
var brokerSignInApproveScopes = []string{model.ScopePerson, model.ScopeApprove}

// daemonTokenScopes is the scopes of a Legion daemon's own broker token: model.ScopeLegionStatus
// alone, which proves that token for the records a daemon writes of an issue, its step records,
// its plans, its role holders and the step_session of its own project's handoffs (isIssueDaemon).
// It is a slice of its own, as brokerPersonScopes is, so no
// request allocates one and nothing appends to another credential's scopes. Read it, never write
// it: every daemon's credential shares this one slice.
var daemonTokenScopes = []string{model.ScopeLegionStatus}

// issueCreateScopes is the scopes of the broker token of the pod BROKER_EXCHANGE_ISSUE_CREATE_PODS
// names, such as a project's controller pod: model.ScopeIssueCreate alone. It is a slice of its
// own, as brokerPersonScopes is, so no request allocates one and nothing appends to another
// credential's scopes. Read it, never write it: every such credential shares this one slice.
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
// follow the rule of a token naming no project. It holds no OAuth scope, so the rows that need
// `person` or `approve` turn it away (gateRouteScopes).
//
// A caller that names a service and no person under the project scope named and names no project
// is an account entry's that names no person and no project (cipher/identity/kubernetes's AccountEntry): its
// service is the account, system:serviceaccount:<namespace>:<name>, and its writes are recorded
// under that account, as the session the token names acting for that service and for no person
// (model.Actor.Service). writeNeedsASignedInPerson lets it write, since there is somebody to
// record the write under: the account the operator listed. It holds no OAuth scope, so a route
// that needs `person` or `approve` refuses it (gateRouteScopes), and it names no project, so it
// writes wherever Dispatch's own rules let a credential naming none write.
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
// on GET /ws/live and on GET /ws/doc/{room}, ahead of the scope gate, the sign-in check, an
// account entry's write as its account and everything else the route does. A token that carries
// a cut is answered as of its cut on every read of kind answers (asOfGate); GET /api/v1/whoami and
// GET /api/v2/me name the cut (asOfCaller), caller-introspection routes answer with no cut, and
// the reads of several records (asOfMemberReads) leave each single read's own layers to answer
// it. Every other read and both sockets answer it 403 AS_OF_TOKEN_NOT_SERVED. On a read it
// serves, it is the session it names, reading as that session does.
//
// A results token is held to its list the same way: the scope results alone, the project scope
// results, a person, one project and the CI run it was minted for (ciphertoken.Caller.ResultsOnly,
// which a verifier built with Options.ServesResults answers, and Dispatch's is). Its credential
// is marked results-only with the run (model.Credential.ResultsOnly, model.Credential.CI) and
// holds no OAuth scope, its project rides on model.Actor.Project as a named token's does, and
// refuseLimitedToken answers it 403 RESULTS_ONLY_TOKEN on every route that states neither
// ResultsScope (routeDecl.ResultsScope) nor CallerIntrospection, both sockets among them, ahead
// of everything else the route does. An approve-only token is held to the routes the approve list
// names (apiRoute.ApproveOnly) and the caller-introspection routes the same way, and answered 403
// APPROVE_ONLY_TOKEN on every other route, both sockets among them (below).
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
//   - 503 BROKER_UNAVAILABLE — no usable broker answer was obtained, so the token was never
//     judged (ciphertoken.ErrBrokerUnreachable, which every failure of the introspection wraps).
//     Like OIDC_ISSUER_UNAVAILABLE, a 503 asks callers to retry instead of discarding a possibly
//     live token as refused. A broker-provided wait (ciphertoken.RetryAfter) is carried in
//     Retry-After, rounded up to whole seconds. For example, the broker answers 503 with a wait
//     when it cannot read the key set of Dispatch's own account token's issuer. Without a
//     broker-provided wait, no Retry-After is supplied.
//   - 503 PROOF_STORE_UNAVAILABLE — Dispatch's own DPoP proof store (dpopreplay.DPoPProofs) did
//     not record the proof: it failed, or did not answer within its 2-second bound (dpopreplay's
//     proofSpendTimeout). It always follows the broker's live answer (Verify asks the broker
//     first), so the answer names the store and never the broker. It is a 503 with
//     Retry-After: 1 because the request did nothing, and a client does not retry a 401. Its log
//     line, "dispatch: the DPoP proof store could not record a proof", names the failure's
//     class alone (proofStoreFault) and never the caller's jti or htu, as the Envoy
//     listener logs the same failure of its own store (cmd/listener, brokerTokenReason's
//     check_failed).
func (s *server) brokerTokenActor(r *http.Request) (model.Actor, bool, error) {
	if s.deps.BrokerTokens == nil {
		return model.Actor{}, false, errNoBrokerConfigured()
	}
	caller, keptUntil, err := s.deps.BrokerTokens.VerifyKeptUntil(r.Context(), r)
	// A socket keeps the end of the answer its upgrade's verification read, passed or not: a read
	// of the verifier's cache once the proof is spent finds none where that end passed during the
	// spend, and the upgrade would be admitted with no fresh answer (brokerTokenLiveAtUpgrade).
	if kept, ok := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept); ok {
		kept.set(keptUntil)
	}
	if refusal, refused := brokerTokenRefusal(err); refused {
		return model.Actor{}, false, refusal
	}
	switch {
	case err == nil:
	case errors.Is(err, ciphertoken.ErrRateLimited):
		wait := s.deps.BrokerTokens.RetryAfter()
		refusal := errorf(apicode.BrokerTokenRateLimited,
			"too many access tokens checked from this address; try again in %s", wait)
		// The one rounding every bucket of internal/ratelimit's refusals carries, the broker's
		// own 429s included, so a caller reads one wait the same way whichever refused it.
		refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		return model.Actor{}, false, refusal
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		// The introspection's error names the broker and how it failed, never the token or the
		// proof (ciphertoken's introspect).
		slog.Warn("dispatch: the secrets broker could not be reached to check an access token", "error", err)
		refusal := errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return model.Actor{}, false, refusal
	default:
		// The residue is Dispatch's own failure to run the check: the replay store did not record
		// the proof, which ciphertoken reports as neither the broker's nor the caller's (its
		// refused, the library's server_error). The class only, as serviceTokenActor logs one:
		// this runs before any authorization, so anything the caller chose, the proof's jti and
		// htu among it, would be theirs to write into the operator's log.
		slog.Warn("dispatch: the DPoP proof store could not record a proof", "reason", proofStoreFault(err))
		refusal := errorf(apicode.ProofStoreUnavailable,
			"Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second")
		refusal.retryAfter = 1
		return model.Actor{}, false, refusal
	}
	if err := s.recordSessionToken(r.Context(), caller); err != nil {
		return model.Actor{}, false, err
	}
	// A token the broker scoped to its person holds the person scope: that token is the person's
	// own agent acting for them, so it reads, writes and answers their questions as they do.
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
	// releasing it. Dispatch gives it person and approve (brokerApproveOnlyScopes), never p0.
	// refuseLimitedToken holds it to the routes that state ApproveOnly (routeDecl.ApproveOnly),
	// their /api/v2 successors and caller-introspection routes before any route runs.
	// A confirmed box sign-in's token also holds person and approve, never p0.
	//
	// A token scoped to a project gets no person scope, because the
	// deployment mapped that token to a project and not to the person: it proves a session, not
	// that any person stands behind the request. A token that names a service and no person gets
	// none either, whatever scope the broker answered: there is no person for it to act as, and a
	// scope that said otherwise would let it act as the session's own id on the routes that read
	// what belongs to a person. A job's token, named or public, is one of those.
	//
	// A read-only token is read by its base word (ciphertoken.Caller.ProjectScope) as the same
	// token without read would be: one narrowed from a token that acts as its person still acts
	// for that person, so it holds the person scope, and every other holds none. The scope read
	// itself is carried as the credential's ReadOnly mark and never as a scope a route could
	// require, so no recorded act names it. A results token's one scope, results, is carried the
	// same way, as its ResultsOnly mark.
	//
	// A token scoped to one project whose answer holds legion-status gets that scope alone
	// (daemonTokenScopes). The broker grants it to a Legion daemon's own token only. A named
	// token that names no project, including the shared public-session account's token, which
	// names a person, gets no scope: legion-status on it would prove it a daemon's own token for
	// the step records, the plans, the role holders and the handoffs' step_session of no one
	// project (isIssueDaemon). Dispatch does not
	// check the token's session: the broker decides
	// who holds the scope. No credential holds it beside person, and no act records it: the act
	// of a proven session (bearerSessionActor) and of a person (actingPerson) record the
	// credential's scopes through actScopes, which leaves legion-status out. oneProject is also
	// the test for the one project the token may write (actor.Project, below), for a named token
	// or a results token, so the scope and project checks cannot drift apart. A results token
	// never holds legion-status.
	//
	// A token scoped to one project whose answer holds issue-create gets issueCreateScopes alone.
	// The broker grants it only to the token of the pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names
	// for its account. A named token that names no project, including the
	// shared public-session account's token, gets no scope because oneProject is false. The
	// broker never grants issue-create beside legion-status; an answer that held both would get
	// daemonTokenScopes alone, since that case comes first below.
	oneProject := (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
	var scopes []string
	switch {
	case caller.ApproveOnly:
		scopes = brokerApproveOnlyScopes
	case caller.Approve:
		scopes = brokerSignInApproveScopes
	case caller.Person != "" && caller.ProjectScope == ciphertoken.ProjectScopePerson && caller.Consented != nil:
		// The consented token's scope set as callerOf copied it for this request: each word
		// supported by the reader (ciphertoken's shapeOf), and non-nil and empty for an approval of none,
		// which holds no scope. It is the caller's own copy, so the actor holds it as it is.
		scopes = caller.Consented
	case caller.Person != "" && caller.ProjectScope == ciphertoken.ProjectScopePerson:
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
			Scopes:        scopes,
			Session:       caller.Session,
			ReadOnly:      caller.ReadOnly,
			ApproveOnly:   caller.ApproveOnly,
			Delegated:     caller.Delegated,
			ActingSession: caller.ActingSession,
			SignInApprove: caller.Approve,
			Cut:           caller.Cut,
			ProjectScope:  caller.ProjectScope,
			Projects:      caller.Projects,
			ResultsOnly:   caller.ResultsOnly,
			CI:            caller.CI,
			Principal:     caller.Principal(),
			PersonPod:     caller.PersonPod,
		},
		Proven: true,
	}
	if caller.Delegated {
		actor.Act = &model.ActorAct{Session: caller.ActingSession, SessionProven: true}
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

// brokerTokenRefusal is the refusal of a broker-issued token that err, an answer of ciphertoken's,
// says the broker or the proof refused (brokerTokenActor's list), and false for any other error,
// nil included. A socket's check, and an upgrade's fresh ask, hand on the broker's answer as
// ciphertoken gave it (brokerTokenLiveFrom), so the refusal they meet is mapped here too
// (socketCheckRefusal), for the live socket's gate and for both sockets' upgrades, and each
// answers it as a request with the token is answered.
func brokerTokenRefusal(err error) (*apiError, bool) {
	switch {
	case errors.Is(err, ciphertoken.ErrNotActive):
		return errorf(apicode.BrokerTokenNotActive, "the secrets broker does not hold this access token as live"), true
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return errorf(apicode.BrokerTokenKeyMismatch, "the DPoP proof's key is not the key this access token is bound to"), true
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrNotPresented):
		return errorf(apicode.BrokerTokenProofInvalid, "the DPoP proof did not verify"), true
	case errors.Is(err, ciphertoken.ErrNotASession):
		return errorf(apicode.BrokerTokenNotASession,
			"this access token is not a session's credential: the secrets broker names no session for it"), true
	}
	return nil, false
}

// brokerResultsWriterPrefix starts a results token's session, the writer its access-log line names
// (brokerTokenActor): the broker names every run of a result entry's workflow
// ci-results:<repository>/<workflow> (cipher's exchange.ResultSession). With serviceLoginPrefix it
// is how a broker token's writer that names no person is told from a person's login.
const brokerResultsWriterPrefix = "ci-results:"

// sessionRecordsLimit is how many sessions sessionRecords remembers, the least recently seen
// leaving first. A session it no longer remembers costs its next request its tie write again, a
// statement that writes no row the table holds already, so the bound costs a little work and never
// a wrong record. The sessions that present broker-issued tokens to one process number a few
// hundred at once (the Legion pods and people's sessions), so 4096 holds every live one several
// times over; an entry is a session id and a login, so the bound keeps the memory to well under a
// MiB.
const sessionRecordsLimit = 4096

// sessionRecord is what this process has recorded of one session: the person of the last tie
// recordSessionToken wrote. No tie is removed, so it does not go stale.
type sessionRecord struct {
	session string
	person  string
}

// sessionRecords is what recordSessionToken knows of at most sessionRecordsLimit sessions a
// broker-issued token proved (serverSessionsState): a map of the sessions to their places in
// order, the most recently seen first.
type sessionRecords struct {
	mu    sync.Mutex
	order list.List
	items map[string]*list.Element
}

// recordSessionToken records, before the request does anything else, the tie of the session caller
// names, a verified broker-issued token, to the token's person (access.TieSession, session_owners),
// as the server's own record of a credential it verified, whatever the caller sees, on a read as
// on a write. A token that names a service and no person - a machine's, a read entry's, an account
// entry's naming no person, a job's - ties its session to nobody, and so does a results token
// (Caller.ResultsOnly): its entry takes the runs of every ref its RefPattern matches, so the code
// a run executes is whatever someone who pushed such a ref wrote, and the person the entry names
// is not the one acting. A token of another entry that fixes one session for every token it mints
// (a Kubernetes account's, a GitHub workflow's, a Google machine's) acts for the person it names,
// and is tied.
//
// The tie is written where absent, once a session: this process writes it where the token names a
// person other than the one it last tied the session to (sessionRecord), so a session's later
// requests with the same person send no statement. Another person, a session the memory dropped,
// and a write that failed each cost the next request the write again. It remembers the tie only
// once the write returned, and two concurrent first requests of one session may both write. A
// server with no store has no database to record it in.
//
// A write that fails refuses the request, which every layer answers 500 as a caller that did not
// resolve for a fault of the server's (writeAuthenticationError), sound as the token is: a request
// that went on without its tie would act for a person the server holds no record of.
func (s *server) recordSessionToken(ctx context.Context, caller ciphertoken.Caller) error {
	if s.deps.Store == nil || caller.Person == "" || caller.ResultsOnly {
		return nil
	}
	// The verifier reads the person in its canonical form already (ciphertoken's introspect), the
	// login TieSession records.
	session, person := caller.Session, caller.Person
	records := &s.sessionRecords
	records.mu.Lock()
	var tied string
	if element, held := records.items[session]; held {
		records.order.MoveToFront(element)
		tied = element.Value.(*sessionRecord).person
	}
	records.mu.Unlock()
	if tied == person {
		return nil
	}
	if err := access.TieSession(ctx, s.deps.Store.Pool, session, person); err != nil {
		return fmt.Errorf("record the person of the session a broker-issued token proved: %w", err)
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	records.remember(session).person = person
	return nil
}

// records.mu is held.
func (records *sessionRecords) remember(session string) *sessionRecord {
	if element, held := records.items[session]; held {
		records.order.MoveToFront(element)
		return element.Value.(*sessionRecord)
	}
	if records.items == nil {
		records.items = make(map[string]*list.Element)
	}
	record := &sessionRecord{session: session}
	records.items[session] = records.order.PushFront(record)
	if records.order.Len() > sessionRecordsLimit {
		oldest := records.order.Back()
		records.order.Remove(oldest)
		delete(records.items, oldest.Value.(*sessionRecord).session)
	}
	return record
}

// proofStoreFault is the class a failure of the DPoP proof store goes into the log under, the
// vocabulary an operator filters on: timeout (the spend's bound, dpopreplay.DPoPProofs'
// proofSpendTimeout, or the request's own deadline, ran out), canceled (the request went away),
// unreachable (no connection to the primary), sqlstate <code> (Postgres refused the statement), or
// failed for anything else. It names what went wrong and never what was presented: the error
// itself is left out, since a store's error may quote what its statement was given, the proof's
// jti and htu, which the caller chose.
func proofStoreFault(err error) string {
	var refused *pgconn.PgError
	var unconnected *pgconn.ConnectError
	switch {
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timeout"
	case errors.As(err, &unconnected):
		return "unreachable"
	case errors.As(err, &refused):
		return "sqlstate " + refused.Code
	}
	return "failed"
}
