package api

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

type borrowedSessionTokenKey struct{}

type borrowedSessionToken struct {
	finish func(*http.Request) (model.Actor, bool, error)
}

func (s *server) decideBrokerToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, presented := ciphertoken.Presented(r); !presented {
			handler(w, r)
			return
		}
		if route, mounted := mountedRoute(r.Context()); mounted && route.Method != http.MethodGet {
			r = r.WithContext(context.WithValue(r.Context(), borrowedSessionTokenKey{}, &borrowedSessionToken{}))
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

func (s *server) finishBorrowedSessionToken(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if pending, ok := r.Context().Value(borrowedSessionTokenKey{}).(*borrowedSessionToken); ok && pending.finish != nil {
			actor, human, err := pending.finish(r)
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			prior, _ := resolvedActor(r.Context())
			if err := checkBrokerAuthority(actor, prior); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			decided := resolvedCaller{actor: actor, human: human}
			r = admitCaller(r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, decided)), decided)
		}
		handler(w, r)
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

func errNoBrokerConfigured() *apiError {
	return errorf(apicode.Unauthorized, "invalid bearer token")
}

var brokerPersonScopes = []string{model.ScopePerson}

var brokerApproveOnlyScopes = []string{model.ScopePerson, model.ScopeApprove}

var brokerSignInApproveScopes = []string{model.ScopePerson, model.ScopeApprove}

var daemonTokenScopes = []string{model.ScopeLegionStatus}

var issueCreateScopes = []string{model.ScopeIssueCreate}

func (s *server) brokerTokenActor(r *http.Request) (model.Actor, bool, error) {
	if s.deps.BrokerTokens == nil {
		return model.Actor{}, false, errNoBrokerConfigured()
	}
	verified, err := s.deps.BrokerTokens.VerifyHeld(r.Context(), r)
	if err != nil {
		return model.Actor{}, false, s.verifyRefusal(err)
	}
	if caller := verified.Caller; caller.PersonPod && caller.Session != "" {
		if err := checkBrokerSessionAssignment(r.Context(), s.deps.Store.Pool, caller); err != nil {
			return model.Actor{}, false, err
		}
	}
	noteBrokerCaller(r.Context(), verified.Caller)
	finish := func(r *http.Request) (model.Actor, bool, error) {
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
		noteBrokerCaller(r.Context(), caller)
		return actor, false, nil
	}
	if pending, ok := r.Context().Value(borrowedSessionTokenKey{}).(*borrowedSessionToken); ok &&
		verified.Caller.Delegated && strings.HasPrefix(verified.Caller.ActingSession, legionDaemonSessionPrefix) {
		pending.finish = finish
		return brokerSessionActor(verified.Caller), false, nil
	}
	return finish(r)
}

func noteBrokerCaller(ctx context.Context, caller ciphertoken.Caller) {
	writer := caller.Person
	switch {
	case caller.ResultsOnly:
		writer = caller.Session
	case writer == "":
		writer = serviceLoginPrefix + caller.Service
	}
	accesslog.NoteBrokerToken(ctx, writer, caller.Session)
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
	caller, err := s.deps.BrokerTokens.RecheckCurrent(r.Context(), r, prior.Credential.KeyThumbprint)
	if err != nil {
		return s.verifyRefusal(err)
	}
	if err := checkBrokerAuthority(brokerSessionActor(caller), prior); err != nil {
		return err
	}
	return checkBrokerSessionAssignment(r.Context(), q, caller)
}

func checkBrokerAuthority(actor, prior model.Actor) error {
	if !reflect.DeepEqual(actor, prior) {
		return errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return nil
}

func brokerSessionActor(caller ciphertoken.Caller) model.Actor {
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
	var err error
	if store.FenceStepOf(ctx) == nil {
		err = access.TieSession(ctx, s.deps.Store.Pool, session, person)
	} else {
		tx, beginErr := s.deps.Store.Pool.Begin(store.WithoutBeforeCommit(ctx))
		if beginErr != nil {
			return fmt.Errorf("begin the record of the session's person: %w", beginErr)
		}
		defer tx.Rollback(context.WithoutCancel(ctx))
		err = access.TieSession(ctx, tx, session, person)
		if err == nil {
			err = tx.Commit(ctx)
		}
	}
	if err != nil {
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
