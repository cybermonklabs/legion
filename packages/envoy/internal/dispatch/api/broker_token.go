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

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

type brokerSocketKeptKey struct{}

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

func (s *server) trackBrokerSocketKept(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); presented && s.deps.BrokerTokens != nil {
			r = r.WithContext(context.WithValue(r.Context(), brokerSocketKeptKey{}, &brokerSocketKept{}))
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
// server's clock, and moves kept, where r's socket has one, to the end of a live answer.
// Broker errors retain their cause and retry interval until the caller chooses an HTTP refusal
// or an established-socket reconnect; only this check's elapsed deadline is errCheckPastBound.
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
	if errors.Is(err, ciphertoken.ErrBrokerUnreachable) && errors.Is(checkCtx.Err(), context.DeadlineExceeded) && r.Context().Err() == nil {
		return errCheckPastBound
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
// live answer moves the kept end on and admits the upgrade; the broker's refusal, or its prompt
// failure (503 BROKER_UNAVAILABLE with its Retry-After), is what a request with the token gets
// (brokerTokenRefusal), and no answer in time is errCheckPastBound, which both sockets answer
// 500 INTERNAL (socketCheckRefusal).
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
		return socketCheckRefusal(err)
	}
	return nil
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
		refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		return model.Actor{}, false, refusal
	default:
		slog.Warn("dispatch: the DPoP proof store could not record a proof", "reason", proofStoreFault(err))
		refusal := errorf(apicode.ProofStoreUnavailable,
			"Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second")
		refusal.retryAfter = 1
		return model.Actor{}, false, refusal
	}
	if caller.PersonPod && caller.Session != "" {
		current, err := currentSessionMove(r.Context(), s.deps.Store.Pool, caller.Session)
		if err != nil {
			return model.Actor{}, false, fmt.Errorf("read the session's current Sandbox assignment: %w", err)
		}
		if current.sandbox != "" && (caller.SandboxUID != current.sandbox || model.CanonicalLogin(caller.Person) != current.person) {
			return model.Actor{}, false, errorf(apicode.BrokerTokenNotASession,
				"the secrets broker did not attest this pod's token to the session's current owner and Sandbox")
		}
	}
	if err := s.recordSessionToken(r.Context(), caller); err != nil {
		return model.Actor{}, false, err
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

// brokerTokenRefusal maps a verifier's token refusal or broker failure to the HTTP answer for
// that cause. Initial verification and a socket upgrade use the same mapping so a broker's
// retry interval is not lost when a check ends the upgrade before its 101.
func brokerTokenRefusal(err error) (*apiError, bool) {
	switch {
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		slog.Warn("dispatch: the secrets broker could not be reached to check an access token", "error", err)
		refusal := errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return refusal, true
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
