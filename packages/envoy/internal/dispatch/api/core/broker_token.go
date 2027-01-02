package core

import (
	"context"
	"errors"
	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

// WithBorrowedToken marks a request to a route that writes, so that BrokerTokenActor leaves two
// records of a token that a Legion daemon borrowed to RecordBorrowedSession: the use of the session
// that the token proves, and whose session it is.
func WithBorrowedToken(r *http.Request) *http.Request {
	if route, mounted := MountedRoute(r.Context()); !mounted || route.Method == http.MethodGet {
		return r
	}
	return r.WithContext(context.WithValue(r.Context(), borrowedTokenKey{}, &borrowedToken{}))
}

// RecordBorrowedSession records, before handler runs, the use of the session that the token a Legion
// daemon borrowed for this write proves, and then whose session it is. Last, it has the broker check
// the token again where its earlier answer has run out. It runs once the daemon's fence has let the
// write through, on the context whose transactions check that fence again. Its refusal of a
// token that has ended says nothing about the caller (ForgetEndedCaller). A stale epoch and an
// outage of the broker end no token, so their answers still name it.
func (s *Server) RecordBorrowedSession(handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		borrowed, _ := r.Context().Value(borrowedTokenKey{}).(*borrowedToken)
		if borrowed == nil || borrowed.Verified == nil {
			handler(w, r)
			return
		}
		stop := AuthTimeOf(r.Context()).Span()
		actor, err := s.recordBrokerSession(r, *borrowed.Verified)
		if err == nil {
			judged, _ := resolvedActor(r.Context())
			err = CheckBrokerAuthority(actor, judged)
		}
		stop()
		if err != nil {
			ForgetEndedCaller(r.Context(), w.Header(), err)
			s.WriteHandlerError(w, r, err)
			return
		}
		handler(w, r)
	}
}

func (s *Server) CallerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.BrokerTokenCheck(r)
	}
	defer accesslog.KeepCaller(r.Context())()
	_, _, err := s.OptionalActor(WithoutResolvedCaller(r))
	return err
}

func (s *Server) BrokerTokenActor(r *http.Request) (model.Actor, bool, error) {
	if s.Deps.BrokerTokens == nil {
		return model.Actor{}, false, ErrNoBrokerConfigured()
	}
	verified, err := s.Deps.BrokerTokens.VerifyHeld(r.Context(), r)
	if err != nil {
		return model.Actor{}, false, s.VerifyRefusal(r, err)
	}
	if err := CheckBrokerSessionAssignment(store.WithSystemWork(r.Context()), s.Deps.Store.Pool, verified.Caller); err != nil {
		return model.Actor{}, false, err
	}
	if borrowed, writes := r.Context().Value(borrowedTokenKey{}).(*borrowedToken); writes && verified.Caller.Delegated {
		actor := BrokerSessionActor(verified.Caller)
		if _, daemon := DaemonWriteProject(actor); daemon {
			borrowed.Verified = &verified
			noteBrokerCaller(r.Context(), verified.Caller, actor.Credential)
			return actor, false, nil
		}
	}
	actor, err := s.recordBrokerSession(r, verified)
	return actor, false, err
}

func (s *Server) recordBrokerSession(r *http.Request, verified ciphertoken.Verified) (model.Actor, error) {
	if err := s.recordProvenSession(r.Context(), verified.Caller); err != nil {
		return model.Actor{}, err
	}
	if err := s.recordSessionToken(r, verified.Caller); err != nil {
		return model.Actor{}, err
	}
	caller, keptUntil, err := s.Deps.BrokerTokens.Recheck(r.Context(), r, verified)
	if err != nil {
		return model.Actor{}, s.VerifyRefusal(r, err)
	}
	actor := BrokerSessionActor(caller)
	if kept, ok := r.Context().Value(BrokerSocketKeptKey{}).(*BrokerSocketKept); ok {
		kept.Admit(actor, keptUntil)
	}
	noteBrokerCaller(r.Context(), caller, actor.Credential)
	return actor, nil
}

// BrokerCallerStands asks whether r's access token is still live, under asking, and whether its
// session is still assigned to its caller, on q under ctx. It spends no proof, so a request can ask
// again. The broker's kept answer stands here too, and can run out while q is read.
func (s *Server) BrokerCallerStands(ctx, asking context.Context, q Queryer, r *http.Request) error {
	caller, _, err := s.Deps.BrokerTokens.LiveKeptUntil(asking, r)
	if err != nil {
		return s.VerifyRefusal(r, err)
	}
	if err := s.SessionAssignmentStands(ctx, r, q, caller); err != nil {
		return err
	}
	if _, _, err := s.Deps.BrokerTokens.LiveKeptUntil(asking, r); err != nil {
		return s.VerifyRefusal(r, err)
	}
	return nil
}

func (s *Server) SessionAssignmentStands(ctx context.Context, r *http.Request, q Queryer, caller ciphertoken.Caller) error {
	if err := CheckBrokerSessionAssignment(ctx, q, caller); err != nil {
		return err
	}
	if s.Deps.Workloads == nil {
		return nil
	}
	_, share := q.(pgx.Tx)
	if _, err := s.Deps.Workloads.Store().Holds(ctx, q, workloadsession.ClaimOfCaller(caller), share); err != nil {
		return s.VerifyRefusal(r, err)
	}
	return nil
}

// WorkloadSessionTiedElsewhere is Dispatch's workloadsession.Routes.TiedElsewhere on q, which runs as
// the tables' owner: a session whose newest ties name a person other than the account's person is
// another principal's (access.SessionOfAnotherPerson), and for a project's account, whose sessions
// act for no person, so is a session tied to any person.
func WorkloadSessionTiedElsewhere(q Queryer) func(ctx context.Context, session string, account workloadsession.Account) (bool, error) {
	return func(ctx context.Context, session string, account workloadsession.Account) (bool, error) {
		return access.SessionOfAnotherPerson(ctx, q, session, model.CanonicalLogin(account.Person()))
	}
}

func (s *Server) BrokerTokenRefusal(r *http.Request, err error) (*apicode.Refused, bool) {
	if refusal, refused := s.workloadRefusal(r, err); refused {
		return refusal, true
	}
	switch {
	case errors.Is(err, ciphertoken.ErrNotActive):
		return Errorf(apicode.BrokerTokenNotActive, "the secrets broker does not hold this access token as live"), true
	case errors.Is(err, ciphertoken.ErrKeyMismatch):
		return Errorf(apicode.BrokerTokenKeyMismatch, "the DPoP proof's key is not the key this access token is bound to"), true
	case errors.Is(err, ciphertoken.ErrProofInvalid), errors.Is(err, ciphertoken.ErrNotPresented):
		return Errorf(apicode.BrokerTokenProofInvalid, "the DPoP proof did not verify"), true
	case errors.Is(err, ciphertoken.ErrNotASession):
		return Errorf(apicode.BrokerTokenNotASession,
			"this access token is not a session's credential: the secrets broker names no session for it"), true
	case errors.Is(err, ciphertoken.ErrBrokerUnreachable):
		refusal := Errorf(apicode.BrokerUnavailable,
			"the secrets broker cannot be reached; try again in a minute")
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.RetryAfter = ratelimit.RetryAfterSeconds(wait)
		}
		return DependencyRefusal(r.Context(), err, refusal, func() {
			s.Log().WarnContext(r.Context(), "dispatch: the secrets broker could not be reached to check an access token",
				RefusalConversionFields(r, err, apicode.BrokerUnavailable.Name(), apicode.BrokerUnavailable.Status())...)
		}), true
	}
	return nil, false
}

func (s *Server) workloadRefusal(r *http.Request, err error) (*apicode.Refused, bool) {
	var refusal *apicode.Refused
	switch {
	case !ciphertoken.IsWorkloadRefusal(err):
		return nil, false
	case errors.Is(err, ciphertoken.ErrWorkloadToken):
		refusal = Errorf(apicode.WorkloadTokenInvalid, "the workload token does not verify against an issuer DISPATCH_WORKLOAD_ISSUERS lists, at this service's audience")
	case errors.Is(err, ciphertoken.ErrWorkloadAccount):
		refusal = Errorf(apicode.WorkloadAccountNotListed, "no entry of DISPATCH_WORKLOAD_ACCOUNTS lists the workload token's account")
	case errors.Is(err, ciphertoken.ErrWorkloadSession):
		refusal = Errorf(apicode.WorkloadSessionNotNamed, "the request names no session for the workload token: send its name in the %s header", ciphertoken.WorkloadSessionHeader)
	case errors.Is(err, ciphertoken.ErrAssignmentMissing):
		refusal = Errorf(apicode.AssignmentMissing, "the session has no registered assignment that stands: its owner registers it at POST /api/session-assignments")
	case errors.Is(err, ciphertoken.ErrAssignmentMismatch):
		refusal = Errorf(apicode.AssignmentMismatch, "the session's registered assignment names another runtime, workload, principal or key than this request's")
	case errors.Is(err, ciphertoken.ErrAssignmentFencing):
		refusal = Errorf(apicode.AssignmentFencing, "the session's move is recorded, and its new assignment is not yet in force; try again after Retry-After")
	case errors.Is(err, ciphertoken.ErrWorkloadIssuerDown):
		refusal = Errorf(apicode.WorkloadIssuerUnavailable, "the workload token's issuer could not be read for its keys; try again after Retry-After")
	default:
		refusal = Errorf(apicode.AssignmentsUnavailable, "Dispatch's record of the sessions' assignments could not be read; try again after Retry-After")
	}
	if refusal.Code.Status() == http.StatusServiceUnavailable {
		s.Log().WarnContext(r.Context(), "dispatch: a workload session's request was not judged",
			RefusalConversionFields(r, err, refusal.Code.Name(), refusal.Code.Status())...)
		refusal.RetryAfter = 1
		if wait, named := ciphertoken.RetryAfter(err); named {
			refusal.RetryAfter = ratelimit.RetryAfterSeconds(wait)
		}
	}
	return refusal, true
}

func (s *Server) VerifyRefusal(r *http.Request, err error) error {
	if refusal, refused := s.BrokerTokenRefusal(r, err); refused {
		return refusal
	}
	if errors.Is(err, ciphertoken.ErrRateLimited) {
		wait := s.Deps.BrokerTokens.RetryAfter()
		refusal := Errorf(apicode.BrokerTokenRateLimited,
			"too many access tokens checked from this address; try again in %s", wait)
		refusal.RetryAfter = ratelimit.RetryAfterSeconds(wait)
		return refusal
	}
	refusal := Errorf(apicode.ProofStoreUnavailable,
		"Dispatch's DPoP proof store could not record this request's proof, so the request did nothing; try again in a second")
	refusal.RetryAfter = 1
	return DependencyRefusal(r.Context(), err, refusal, func() {
		s.Log().WarnContext(r.Context(), "dispatch: the DPoP proof store could not record a proof", "reason", proofStoreFault(r.Context(), err))
	})
}

func (s *Server) recordSessionToken(r *http.Request, caller ciphertoken.Caller) error {
	return s.recordSessionPerson(caller, func() (bool, error) { return s.tieSessionToken(r, caller) })
}

func (s *Server) recordSessionPerson(caller ciphertoken.Caller, tie func() (newest bool, err error)) error {
	if s.Deps.Store == nil || caller.Person == "" || caller.ResultsOnly {
		return nil
	}
	session, person := caller.Session, caller.Person
	records := &s.SessionRecords
	records.Mu.Lock()
	var tied string
	if element, held := records.Items[session]; held {
		records.Order.MoveToFront(element)
		tied = element.Value.(*sessionRecord).Person
	}
	since := records.Forgotten
	records.Mu.Unlock()
	if tied == person {
		return nil
	}
	newest, err := tie()
	if err != nil || !newest {
		return err
	}
	records.Mu.Lock()
	defer records.Mu.Unlock()
	if records.Forgotten == since {
		records.Remember(session).Person = person
	}
	return nil
}

func (s *Server) tieSessionToken(r *http.Request, caller ciphertoken.Caller) (bool, error) {
	tie := func(proof access.SessionProof) (bool, error) {
		return s.tieSession(r.Context(), s.Deps.Store.Pool, caller.Session, caller.Person, proof)
	}
	newest, err := tie(access.ProofUnasked)
	if errors.Is(err, access.ErrSessionHolderUnasked) {
		current, asked := s.Deps.BrokerTokens.RecheckCurrent(r.Context(), r, caller.KeyThumbprint)
		if asked != nil {
			return false, s.VerifyRefusal(r, asked)
		}
		proof := access.ProofHeld
		if current.SessionHeldByAnother {
			proof = access.ProofHeldByAnother
		}
		newest, err = tie(proof)
	}
	if err != nil {
		return false, fmt.Errorf("record the person of the session a broker-issued token proved: %w", err)
	}
	return newest, nil
}

func (s *Server) CallerResolvesAgain(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); !presented {
		return s.CallerStillResolves(r)
	}
	defer AuthTimeOf(r.Context()).Span()()
	return s.AskCredential(r, func() error {
		return s.BrokerCallerStands(store.WithSystemWork(r.Context()), r.Context(), s.Deps.Store.Pool, r)
	})
}
