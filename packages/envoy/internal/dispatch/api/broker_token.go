package api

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

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

// limited-token gate inside it (refuseLimitedToken), which verifies no broker-issued token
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

func isDispatchJudge(r *http.Request) bool {
	caller, ok := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	return ok && caller.err == nil && caller.actor.Kind == "session" &&
		caller.actor.Service != nil && *caller.actor.Service == oauthwire.DispatchJudge
}

func servesDispatchJudge(r *http.Request, name string) bool {
	credential := resolvedCredential(r.Context())
	if r.Method != http.MethodGet || credential == nil || !credential.ReadOnly ||
		credential.ProjectScope != ciphertoken.ProjectScopeNone || len(credential.Projects) != 0 {
		return false
	}
	switch name {
	case "GET /api/v1/issues/{key}", "GET /api/v1/asks/{id}":
		return true
	case "GET /api/v1/issues/{key}/artifacts/{slug}/text":
		return r.PathValue("slug") == "spec"
	default:
		return false
	}
}

type brokerSocketKeptKey struct{}

type brokerSocketKept struct {
	mu       sync.Mutex
	until    time.Time
	verified chan struct{}
}

func newBrokerSocketKept() *brokerSocketKept {
	return &brokerSocketKept{verified: make(chan struct{})}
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

func (s *server) trackBrokerSocketKept(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented && s.deps.BrokerTokens != nil {
			r = r.WithContext(context.WithValue(r.Context(), brokerSocketKeptKey{}, newBrokerSocketKept()))
		}
		handler(w, r)
	}
}

func (s *server) seedBrokerSocketKept(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if kept, ok := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept); ok {
			if kept.get().IsZero() {
				kept.set(s.deps.BrokerTokens.KeptUntil(r))
			}
			close(kept.verified)
		}
		handler(w, r)
	}
}

func (s *server) callerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.brokerTokenCheck(r)
	}
	_, _, err := s.optionalActor(r)
	return err
}

// brokerTokenHold refuses a broker-issued token whose person Dispatch holds, once the verifier
// has admitted it: the hold the person's people row records, read under a sign-in rule that holds
// people alone (recordedHold), and then the broker introspection's held (ciphertoken.Caller.Held),
// the answer the broker had of Dispatch's person route, which carries the holds the row does not
// record, by the 24-hour rule and the unopenable rule. A held answer names no rule:
// brokerReportedHold uses the same words for each. The broker can also report a hold on the
// person whose session name a token uses without naming that person.
func (s *server) brokerTokenHold(ctx context.Context, caller ciphertoken.Caller) error {
	if caller.Held && caller.Person == "" {
		return brokerReportedHold("")
	}
	if caller.Person == "" {
		return nil
	}
	person := model.CanonicalLogin(caller.Person)
	recorded, err := s.recordedHold(ctx, person)
	switch {
	case err != nil:
		return err
	case recorded.Held:
		return heldRefusal(person, recorded)
	case caller.Held:
		return brokerReportedHold(caller.Person)
	}
	return nil
}

func brokerReportedHold(person string) error {
	if person == "" {
		return errorf(apicode.MembershipHeld, "Dispatch holds the credentials of the person this session's name belongs to; they work again once Dispatch confirms them")
	}
	return errorf(apicode.MembershipHeld, "Dispatch holds %s's credentials; they work again once Dispatch confirms them", person)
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
// kept answer ended (read from the socket's brokerSocketKept on r's context, falling back to
// CredentialCheck from now when absent or zero, for instance on a direct call or a full verifier
// cache). whileCallerResolves asks this only once the upgrade's own verification has returned,
// so the first check's kept end is the one that verification left (seedBrokerSocketKept), and no
// check's deadline ends the context the upgrade's verification waits on. A fresh live answer by
// then updates the kept end and keeps the socket open; no answer by then
// (ciphertoken.ErrBrokerUnreachable: slow or unreachable broker, or deadline elapsed even when
// joined to another caller's singleflight) returns identity.ErrCredentialExpired, so
// whileCallerResolves closes the socket with errCredentialExpired (reopen). LiveKeptUntil never
// answers ciphertoken.ErrRateLimited: a check that joined a request's flight the address bucket
// refused asks the broker again, spending nothing, within the same deadline
// (ciphertoken.Verifier.known), so an emptied bucket closes no sound socket. Every other error is
// the broker's answer and is returned as it is, which closes the socket as a revoke.
func (s *server) brokerTokenStillLive(r *http.Request) error {
	if s.deps.BrokerTokens == nil {
		return errNoBrokerConfigured()
	}
	window := s.deps.CredentialCheck
	if window <= 0 {
		window = defaultCredentialCheck
	}
	kept, _ := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	var lastKept time.Time
	if kept != nil {
		lastKept = kept.get()
	}
	deadline := s.clock().Now().Add(window)
	if !lastKept.IsZero() {
		deadline = lastKept.Add(window)
	}
	checkCtx, cancel := s.clock().WithDeadline(r.Context(), deadline)
	defer cancel()

	caller, nextKept, err := s.deps.BrokerTokens.LiveKeptUntil(checkCtx, r)
	if err == nil {
		if kept != nil {
			kept.set(nextKept)
		}
		return s.brokerTokenHold(checkCtx, caller)
	}
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) {
		return identity.ErrCredentialExpired
	}
	return err
}

func errNoBrokerConfigured() *apiError {
	return errorf(apicode.Unauthorized, "invalid bearer token")
}

var brokerPersonScopes = []string{model.ScopePerson}

var brokerApproveOnlyScopes = []string{model.ScopePerson, model.ScopeApprove}

var brokerSignInApproveScopes = []string{model.ScopePerson, model.ScopeApprove}

var daemonTokenScopes = []string{model.ScopeLegionStatus}

var issueCreateScopes = []string{model.ScopeIssueCreate}

// (model.Credential.Cut), and refuseLimitedToken answers it 403 READ_ONLY_TOKEN on every route
// refuseLimitedToken answers it 403 RESULTS_ONLY_TOKEN on every route that states neither
func (s *server) brokerTokenActor(r *http.Request) (model.Actor, bool, error) {
	if s.deps.BrokerTokens == nil {
		return model.Actor{}, false, errNoBrokerConfigured()
	}
	verified, err := s.deps.BrokerTokens.VerifyHeld(r.Context(), r)
	if err != nil {
		return model.Actor{}, false, s.brokerTokenRefusal(err)
	}
	if err := s.brokerTokenHold(r.Context(), verified.Caller); err != nil {
		return model.Actor{}, false, err
	}
	if caller := verified.Caller; caller.PersonPod && caller.Session != "" {
		current, err := currentSessionMove(r.Context(), s.deps.Store.Pool, caller.Session)
		if err != nil {
			return model.Actor{}, false, fmt.Errorf("read the session's current Sandbox assignment: %w", err)
		}
		if current.sandbox != "" && (caller.SandboxUID != current.sandbox || model.CanonicalLogin(caller.Person) != current.person) {
			return model.Actor{}, false, errorf(apicode.BrokerTokenNotASession,
				"the secrets broker did not attest this pod's token to the session's current owner and Sandbox")
		}
	}
	if err := s.recordSessionToken(r.Context(), verified.Caller); err != nil {
		return model.Actor{}, false, err
	}

	caller, keptUntil, err := s.deps.BrokerTokens.Recheck(r.Context(), r, verified)
	if err != nil {
		return model.Actor{}, false, s.brokerTokenRefusal(err)
	}
	if caller.Held {
		return model.Actor{}, false, brokerReportedHold(caller.Person)
	}

	if kept, ok := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept); ok {
		kept.set(keptUntil)
	}

	// refuseLimitedToken holds it to the routes that state ApproveOnly (routeDecl.ApproveOnly),
	oneProject := (caller.ProjectScope == ciphertoken.ProjectScopeNamed || caller.ResultsOnly) && len(caller.Projects) == 1
	var scopes []string
	switch {
	case caller.ApproveOnly:
		scopes = brokerApproveOnlyScopes
	case caller.Approve:
		scopes = brokerSignInApproveScopes
	case caller.Person != "" && caller.ProjectScope == ciphertoken.ProjectScopePerson && caller.Consented != nil:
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
		// its run, and an approve-only token as one, which are what refuseLimitedToken reads and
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
			BoxMachine:    caller.BoxMachine,
			KeyThumbprint: caller.KeyThumbprint,
		},
		Proven: true,
	}
	if caller.Delegated {
		actor.Act = &model.ActorAct{Session: caller.ActingSession, SessionProven: true}
	}
	if caller.Person != "" {
		actor.Owner = &caller.Person
	}
	if caller.Service != "" {
		actor.Service = &caller.Service
	}
	// refused it (withinProjectScope). A named token naming none (the shared public-session
	if oneProject {
		project := caller.Projects[0]
		actor.Project = &project
	}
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

func (s *server) brokerTokenRefusal(err error) error {
	switch {
	case errors.Is(err, ciphertoken.ErrNotActive):
		return errorf(apicode.BrokerTokenNotActive,
			"the secrets broker does not hold this access token as live")
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return errorf(apicode.BrokerTokenKeyMismatch,
			"the DPoP proof's key is not the key this access token is bound to")
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrNotPresented):
		return errorf(apicode.BrokerTokenProofInvalid,
			"the DPoP proof did not verify")
	case errors.Is(err, ciphertoken.ErrNotASession):
		return errorf(apicode.BrokerTokenNotASession,
			"this access token is not a session's credential: the secrets broker names no session for it")
	case errors.Is(err, ciphertoken.ErrRateLimited):
		wait := s.deps.BrokerTokens.RetryAfter()
		refusal := errorf(apicode.BrokerTokenRateLimited,
			"too many access tokens checked from this address; try again in %s", wait)

		refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		return refusal
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):

		slog.Warn("dispatch: the secrets broker could not be reached to check an access token", "error", err)
		refusal := errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return refusal
	default:

		slog.Warn("dispatch: the DPoP proof store could not record a proof", "reason", proofStoreFault(err))
		refusal := errorf(apicode.ProofStoreUnavailable,
			"Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second")
		refusal.retryAfter = 1
		return refusal
	}
}

const brokerResultsWriterPrefix = "ci-results:"

const sessionRecordsLimit = 4096

type sessionRecord struct {
	session string
	person  string
}

type sessionRecords struct {
	mu    sync.Mutex
	order list.List
	items map[string]*list.Element
}

func (s *server) recordSessionToken(ctx context.Context, caller ciphertoken.Caller) error {
	if s.deps.Store == nil || caller.Person == "" || caller.ResultsOnly {
		return nil
	}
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
