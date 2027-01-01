package core

import (
	"container/list"
	"context"
	"errors"
	"fmt"

	"net/http"

	"reflect"

	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/ratelimit"
	"github.com/sjawhar/envoy/internal/workloadsession"
)

type borrowedTokenKey struct{}

type borrowedToken struct{ verified *ciphertoken.Verified }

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
		if borrowed == nil || borrowed.verified == nil {
			handler(w, r)
			return
		}
		stop := AuthTimeOf(r.Context()).Span()
		actor, err := s.recordBrokerSession(r, *borrowed.verified)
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

func isDispatchJudge(actor model.Actor) bool {
	return actor.Kind == "session" && actor.Service != nil && *actor.Service == cipheroauth.DispatchJudge
}

// JudgeCalls says whether the Dispatch judge makes the request of ctx. The /api/v2 reads that admit
// the judge ask it, and leave out what the judge's /api/v1 reads do not show, because its admission
// to /api/v2 is to grant it no more than those.
func JudgeCalls(ctx context.Context) bool {
	actor, _ := resolvedActor(ctx)
	return isDispatchJudge(actor)
}

func hasDispatchJudgeShape(credential *model.Credential) bool {
	return credential != nil && credential.ReadOnly &&
		credential.ProjectScope == cipheroauth.ProjectScopeNone && len(credential.Projects) == 0
}

func judgeAdmits(admission *routing.JudgeAdmission, method string, path PathValues) bool {
	if admission == nil || method != http.MethodGet {
		return false
	}
	return admission.Slug == "" || path.PathValue("slug") == admission.Slug
}

func JudgeRefusal() *apicode.Refused {
	return Errorf(apicode.Unauthorized, "invalid bearer token")
}

type BrokerSocketKeptKey struct{}

type BrokerSocketKept struct {
	mu       sync.Mutex
	until    time.Time
	admitted model.Actor
}

func (k *BrokerSocketKept) Admit(actor model.Actor, until time.Time) {
	k.mu.Lock()
	k.admitted, k.until = actor, until
	k.mu.Unlock()
}

func (k *BrokerSocketKept) Admitted() model.Actor {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.admitted
}

func (k *BrokerSocketKept) Get() time.Time {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.until
}

func (k *BrokerSocketKept) Set(until time.Time) {
	k.mu.Lock()
	k.until = until
	k.mu.Unlock()
}

func (s *Server) CallerStillResolves(r *http.Request) error {
	if _, presented := ciphertoken.Presented(r); presented {
		return s.BrokerTokenCheck(r)
	}
	defer accesslog.KeepCaller(r.Context())()
	_, _, err := s.OptionalActor(WithoutResolvedCaller(r))
	return err
}

func WithoutResolvedCaller(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), ResolvedCallerKey{}, nil))
}

func ErrNoBrokerConfigured() *apicode.Refused {
	return Errorf(apicode.Unauthorized, "invalid bearer token")
}

var brokerPersonScopes = []string{model.ScopePerson}

var brokerApproveOnlyScopes = []string{model.ScopePerson, model.ScopeApprove}

var brokerSignInApproveScopes = []string{model.ScopePerson, model.ScopeApprove}

var daemonTokenScopes = []string{model.ScopeLegionStatus}

var issueCreateScopes = []string{model.ScopeIssueCreate}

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
			borrowed.verified = &verified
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

func noteBrokerCaller(ctx context.Context, caller ciphertoken.Caller, credential *model.Credential) {
	writer := caller.Person
	switch {
	case caller.ResultsOnly:
		writer = caller.Session
	case writer == "":
		writer = ServiceLoginPrefix + caller.Service
	}
	accesslog.NoteBrokerToken(ctx, writer, caller.Session, notedSession(caller.Session, credential))
	if _, daemon := access.DaemonProject(credential); daemon {
		accesslog.Note(ctx, accesslog.KindSession, caller.Session)
	}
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

// CheckBrokerSessionAssignment refuses a workload's token whose session a move has assigned to
// another workload or another person: the session's current session_moves row names the workload
// the session runs in and its person, and the caller must be both. The workload is a person's pod,
// by the Sandbox the broker attested its token to (ciphertoken.Caller.SandboxUID), or an OIDC
// issuer's instance, by the instance the broker registered the session for
// (ciphertoken.Caller.Instance). An instance's token of a session no move has assigned is refused
// too: Dispatch admits an instance only on its own record that the session runs there, so it does
// not admit the new instance of a move it has not recorded. Every other token, and a person's
// pod's token of a session no move has assigned, passes. BrokerTokenActor and BrokerCallerStands
// both hold a token to this check.
// It decides who the caller is, so no caller's sight can admit its read: on a pool, ctx is the server's own work.
func CheckBrokerSessionAssignment(ctx context.Context, q Queryer, caller ciphertoken.Caller) error {
	workload := caller.SandboxUID
	if !caller.PersonPod {
		workload = caller.Instance
	}
	if caller.Session == "" || (!caller.PersonPod && workload == "") {
		return nil
	}
	var current sessionMoveCurrent
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) (err error) {
		current, err = CurrentSessionMove(ctx, q, caller.Session)
		return err
	}); err != nil {
		return fmt.Errorf("read the session's current Sandbox assignment: %w", err)
	}
	if current.Sandbox == "" && !caller.PersonPod {
		return Errorf(apicode.BrokerTokenNotASession,
			"no session move assigns this session to the instance the secrets broker registered this token for")
	}
	if current.Sandbox == "" || (workload == current.Sandbox && model.CanonicalLogin(caller.Person) == current.Person) {
		return nil
	}
	if caller.PersonPod {
		return Errorf(apicode.BrokerTokenNotASession,
			"the secrets broker did not attest this pod's token to the session's current owner and Sandbox")
	}
	return Errorf(apicode.BrokerTokenNotASession,
		"the secrets broker did not register this instance's token for the session's current owner and workload")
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

// CheckBrokerAuthority refuses a token whose fresh answer from the broker attests another authority
// than the one that the request was judged on.
func CheckBrokerAuthority(fresh, judged model.Actor) error {
	if !reflect.DeepEqual(fresh, judged) {
		return Errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
	}
	return nil
}

func RequireSameBrokerActor(caller ciphertoken.Caller, admitted model.Actor) error {
	return CheckBrokerAuthority(BrokerSessionActor(caller), admitted)
}

func BrokerSessionActor(caller ciphertoken.Caller) model.Actor {
	// refuseLimitedToken holds an approve-only token to the routes whose RouteRow.ApproveOnly is set.
	oneProject := heldToOneProject(caller)
	var scopes []string
	switch {
	case caller.ApproveOnly:
		scopes = brokerApproveOnlyScopes
	case caller.Approve:
		scopes = brokerSignInApproveScopes
	case caller.Person != "" && caller.ProjectScope == cipheroauth.ProjectScopePerson && caller.Consented != nil:
		scopes = caller.Consented
	case caller.Person != "" && caller.ProjectScope == cipheroauth.ProjectScopePerson:
		scopes = brokerPersonScopes
	case caller.LegionStatus && !caller.IssueCreate && oneProject:
		scopes = daemonTokenScopes
	case caller.IssueCreate && !caller.LegionStatus && oneProject:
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
			Projects:      append([]string(nil), caller.Projects...),
			LostProjects:  caller.RefusedProjects(),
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

func notedSession(session string, credential *model.Credential) string {
	if credential != nil && credential.Delegated {
		return credential.ActingSession
	}
	return session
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

const sessionRecordsLimit = 4096

type sessionRecord struct {
	session string
	person  string
	use     store.SessionUse
}

type sessionRecords struct {
	mu        sync.Mutex
	order     list.List
	items     map[string]*list.Element
	forgotten uint64
	missed    map[missedRecord]int
}

func (s *Server) recordSessionToken(r *http.Request, caller ciphertoken.Caller) error {
	if s.Deps.Store == nil || caller.Person == "" || caller.ResultsOnly {
		return nil
	}
	session, person := caller.Session, caller.Person
	records := &s.SessionRecords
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
	newest, err := s.tieSessionToken(r, caller)
	if err != nil || !newest {
		return err
	}
	records.mu.Lock()
	defer records.mu.Unlock()
	if records.forgotten == since {
		records.remember(session).person = person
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

func (records *sessionRecords) Forget() {
	records.mu.Lock()
	defer records.mu.Unlock()
	records.order.Init()
	clear(records.items)
	records.forgotten++
}

func proofStoreFault(ctx context.Context, err error) string {
	refused := store.ReadSQLState(err).PgError()
	var unconnected *pgconn.ConnectError
	switch {
	case store.ClientLeft(ctx, err):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded) || pgconn.Timeout(err):
		return "timeout"
	case errors.As(err, &unconnected):
		return "unreachable"
	case refused != nil:
		return "sqlstate " + refused.Code
	}
	return "failed"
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
