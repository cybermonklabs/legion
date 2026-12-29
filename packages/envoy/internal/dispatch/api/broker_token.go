package api

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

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
	actor, ok := resolvedActor(r.Context())
	return ok && actor.Kind == "session" && actor.Service != nil && *actor.Service == oauthwire.DispatchJudge
}

func judgeAdmits(admission *JudgeAdmission, r *http.Request) bool {
	credential := resolvedCredential(r.Context())
	if admission == nil || r.Method != http.MethodGet || credential == nil || !credential.ReadOnly ||
		credential.ProjectScope != ciphertoken.ProjectScopeNone || len(credential.Projects) != 0 {
		return false
	}
	return admission.Slug == "" || r.PathValue("slug") == admission.Slug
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
	_, _, err := s.optionalActor(withoutResolvedCaller(r))
	return err
}

func (s *server) callerResolvesAgain(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.callerStillResolves(r)
	}
	defer authTimeOf(r.Context()).span()()
	caller, _, err := s.deps.BrokerTokens.LiveKeptUntil(r.Context(), r)
	if err != nil {
		return s.verifyRefusal(err)
	}
	if err := checkBrokerSessionAssignment(r.Context(), s.deps.Store.Pool, caller); err != nil {
		return err
	}
	if _, _, err := s.deps.BrokerTokens.LiveKeptUntil(r.Context(), r); err != nil {
		return s.verifyRefusal(err)
	}
	return nil
}

func withoutResolvedCaller(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, nil))
}

func (s *server) refuseMovedSession(ctx context.Context, caller ciphertoken.Caller) error {
	if s.deps.System == nil {
		return nil
	}
	return checkBrokerSessionAssignment(ctx, s.deps.System.Pool, caller)
}

func (s *server) brokerTokenStillLive(r *http.Request) error {
	if s.deps.BrokerTokens == nil {
		return errNoBrokerConfigured()
	}
	kept, _ := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept)
	var from time.Time
	if kept != nil {
		from = kept.get()
	}
	if from.IsZero() {
		from = s.clock().Now()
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
		return model.Actor{}, false, s.verifyRefusal(err)
	}
	if err := s.refuseMovedSession(r.Context(), verified.Caller); err != nil {
		return model.Actor{}, false, err
	}
	if err := s.recordSessionToken(r.Context(), verified.Caller); err != nil {
		return model.Actor{}, false, err
	}

	caller, keptUntil, err := s.deps.BrokerTokens.Recheck(r.Context(), r, verified)
	if err != nil {
		return model.Actor{}, false, s.verifyRefusal(err)
	}

	if kept, ok := r.Context().Value(brokerSocketKeptKey{}).(*brokerSocketKept); ok {
		kept.set(keptUntil)
	}

	actor := brokerSessionActor(caller)
	writer := caller.Person
	switch {
	case caller.ResultsOnly:
		writer = caller.Session
	case writer == "":
		writer = serviceLoginPrefix + caller.Service
	}
	accesslog.NoteBrokerToken(r.Context(), writer, caller.Session)
	return actor, false, nil
}

func checkBrokerSessionAssignment(ctx context.Context, q queryer, caller ciphertoken.Caller) error {
	if !caller.PersonPod || caller.Session == "" {
		return nil
	}
	current, err := currentSessionMove(ctx, q, caller.Session)
	if err != nil {
		return fmt.Errorf("read the session's current Sandbox assignment: %w", err)
	}
	if current.sandbox != "" && (caller.SandboxUID != current.sandbox || model.CanonicalLogin(caller.Person) != current.person) {
		return errorf(apicode.BrokerTokenNotASession,
			"the secrets broker did not attest this pod's token to the session's current owner and Sandbox")
	}
	return nil
}

func (s *server) recheckBrokerWriter(r *http.Request, q queryer, prior model.Actor) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return nil
	}
	if s.deps.BrokerTokens == nil || prior.Credential == nil {
		return errNoBrokerConfigured()
	}
	defer authTimeOf(r.Context()).span()()
	caller, err := s.deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
	if err != nil {
		return s.verifyRefusal(err)
	}
	if !reflect.DeepEqual(brokerSessionActor(caller), prior) {
		return errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return checkBrokerSessionAssignment(r.Context(), q, caller)
}

func brokerSessionActor(caller ciphertoken.Caller) model.Actor {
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
			DeploysOnly:   caller.DeploysOnly,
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
	return actor
}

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
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		slog.Warn("dispatch: the secrets broker could not be reached to check an access token", "error", err)
		refusal := errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return refusal, true
	}
	return nil, false
}

func (s *server) verifyRefusal(err error) error {
	if refusal, refused := brokerTokenRefusal(err); refused {
		return refusal
	}
	if errors.Is(err, ciphertoken.ErrRateLimited) {
		wait := s.deps.BrokerTokens.RetryAfter()
		refusal := errorf(apicode.BrokerTokenRateLimited,
			"too many access tokens checked from this address; try again in %s", wait)
		refusal.retryAfter = ratelimit.RetryAfterSeconds(wait)
		return refusal
	}
	slog.Warn("dispatch: the DPoP proof store could not record a proof", "reason", proofStoreFault(err))
	refusal := errorf(apicode.ProofStoreUnavailable,
		"Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second")
	refusal.retryAfter = 1
	return refusal
}

const brokerResultsWriterPrefix = "ci-results:"

const sessionRecordsLimit = 4096

type sessionRecord struct {
	session string
	person  string
}

// sessionRecords is the sessions this process tied (recordSessionToken), each with the person it
// tied it to, so that a session's later requests write nothing. Another process can tie the
// session to another person since (the newest tie decides, access.SessionOfAnotherPerson), so a
// tie any process announces on events.SessionAccessChannel, and a reconnect of the notice hub,
// which may have missed one, forget them all (forget). forgotten counts those, so that a tie
// written before a forget and remembered after it is not remembered.
type sessionRecords struct {
	mu        sync.Mutex
	order     list.List
	items     map[string]*list.Element
	forgotten uint64
}

func (s *server) recordSessionToken(ctx context.Context, caller ciphertoken.Caller) error {
	if s.deps.System == nil || caller.Person == "" || caller.ResultsOnly {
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
	since := records.forgotten
	records.mu.Unlock()
	if tied == person {
		return nil
	}
	if err := access.TieSession(ctx, s.deps.System.Pool, session, person); err != nil {
		return fmt.Errorf("record the person of the session a broker-issued token proved: %w", err)
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	if records.forgotten == since {
		records.remember(session).person = person
	}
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

func (records *sessionRecords) forget() {
	records.mu.Lock()
	defer records.mu.Unlock()
	records.order.Init()
	clear(records.items)
	records.forgotten++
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
