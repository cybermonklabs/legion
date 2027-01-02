package sightkit

import (
	"container/list"
	"context"
	"errors"
	"fmt"

	"net/http"

	"reflect"
	"slices"

	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type BorrowedTokenKey struct{}

type BorrowedToken struct {
	Verified *ciphertoken.Verified `json:"-" dispatch:"private"`
}

func IsDispatchJudge(actor model.Actor) bool {
	return actor.Kind == "session" && actor.Service != nil && *actor.Service == cipheroauth.DispatchJudge
}

// JudgeCalls says whether the Dispatch judge makes the request of ctx. The /api/v2 reads that admit
// the judge ask it, and leave out what the judge's /api/v1 reads do not show, because its admission
// to /api/v2 is to grant it no more than those.
func JudgeCalls(ctx context.Context) bool {
	actor, _ := wirekit.ResolvedActor(ctx)
	return IsDispatchJudge(actor)
}

func HasDispatchJudgeShape(credential *model.Credential) bool {
	return credential != nil && credential.ReadOnly &&
		credential.ProjectScope == cipheroauth.ProjectScopeNone && len(credential.Projects) == 0
}

func JudgeAdmits(admission *routing.JudgeAdmission, method string, path wirekit.PathValues) bool {
	if admission == nil || method != http.MethodGet {
		return false
	}
	return admission.Slug == "" || path.PathValue("slug") == admission.Slug
}

func JudgeRefusal() *apicode.Refused {
	return wirekit.Errorf(apicode.Unauthorized, "invalid bearer token")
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

func WithoutResolvedCaller(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), wirekit.ResolvedCallerKey{}, nil))
}

func ErrNoBrokerConfigured() *apicode.Refused {
	return wirekit.Errorf(apicode.Unauthorized, "invalid bearer token")
}

var brokerPersonScopes = []string{model.ScopePerson}

var brokerApproveOnlyScopes = []string{model.ScopePerson, model.ScopeApprove}

var brokerSignInApproveScopes = []string{model.ScopePerson, model.ScopeApprove}

var daemonTokenScopes = []string{model.ScopeLegionStatus}

var issueCreateScopes = []string{model.ScopeIssueCreate}

func NoteBrokerCaller(ctx context.Context, caller ciphertoken.Caller, credential *model.Credential) {
	writer := caller.Person
	switch {
	case caller.ResultsOnly:
		writer = caller.Session
	case writer == "":
		writer = wirekit.ServiceLoginPrefix + caller.Service
	}
	accesslog.NoteBrokerToken(ctx, writer, caller.Session, NotedSession(caller.Session, credential))
	if _, daemon := access.DaemonProject(credential); daemon {
		accesslog.Note(ctx, accesslog.KindSession, caller.Session)
	}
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
func CheckBrokerSessionAssignment(ctx context.Context, q wirekit.Queryer, caller ciphertoken.Caller) error {
	workload := caller.SandboxUID
	if !caller.PersonPod {
		workload = caller.Instance
	}
	if caller.Session == "" || (!caller.PersonPod && workload == "") {
		return nil
	}
	var current SessionMoveCurrent
	if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) (err error) {
		current, err = CurrentSessionMove(ctx, q, caller.Session)
		return err
	}); err != nil {
		return fmt.Errorf("read the session's current Sandbox assignment: %w", err)
	}
	if current.Sandbox == "" && !caller.PersonPod {
		return wirekit.Errorf(apicode.BrokerTokenNotASession,
			"no session move assigns this session to the instance the secrets broker registered this token for")
	}
	if current.Sandbox == "" || (workload == current.Sandbox && model.CanonicalLogin(caller.Person) == current.Person) {
		return nil
	}
	if caller.PersonPod {
		return wirekit.Errorf(apicode.BrokerTokenNotASession,
			"the secrets broker did not attest this pod's token to the session's current owner and Sandbox")
	}
	return wirekit.Errorf(apicode.BrokerTokenNotASession,
		"the secrets broker did not register this instance's token for the session's current owner and workload")
}

// CheckBrokerAuthority refuses a token whose fresh answer from the broker attests another authority
// than the one that the request was judged on.
func CheckBrokerAuthority(fresh, judged model.Actor) error {
	if !reflect.DeepEqual(fresh, judged) {
		return wirekit.Errorf(apicode.BrokerTokenNotASession, "the secrets broker no longer attests the same session authority")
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

func NotedSession(session string, credential *model.Credential) string {
	if credential != nil && credential.Delegated {
		return credential.ActingSession
	}
	return session
}

const sessionRecordsLimit = 32768

type SessionRecord struct {
	session string
	Person  string           `json:"-" dispatch:"private"`
	Use     store.SessionUse `json:"-" dispatch:"private"`
}

// SessionRecords is what a process remembers of the sessions it has recorded, so that a later request
// of one writes nothing.
type SessionRecords struct {
	Mu     sync.Mutex               `json:"-" dispatch:"private"`
	Order  list.List                `json:"-" dispatch:"private"`
	Items  map[string]*list.Element `json:"-" dispatch:"private"`
	groups map[string][]*list.Element
	ties   map[*SessionTie]struct{}
	missed map[missedRecord]int
}

// SessionTie is a tie that a request is writing (SessionRecords.BeginTie).
type SessionTie struct {
	group   string
	crossed bool
}

// BeginTie notes that a tie of session is being written. EndTie ends it.
func (records *SessionRecords) BeginTie(session string) *SessionTie {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	if records.ties == nil {
		records.ties = make(map[*SessionTie]struct{})
	}
	tie := &SessionTie{group: events.SessionGroup(session)}
	records.ties[tie] = struct{}{}
	return tie
}

// EndTie ends tie and, where it stands as session's newest, remembers person for session. A tie that
// Forget or ForgetGroup crossed is not remembered, since another may stand behind it.
func (records *SessionRecords) EndTie(tie *SessionTie, session, person string, newest bool) {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	delete(records.ties, tie)
	if newest && !tie.crossed {
		records.Remember(session).Person = person
	}
}

func (records *SessionRecords) Remember(session string) *SessionRecord {
	if element, held := records.Items[session]; held {
		records.Order.MoveToFront(element)
		return element.Value.(*SessionRecord)
	}
	if records.Items == nil {
		records.Items = make(map[string]*list.Element)
	}
	if records.groups == nil {
		records.groups = make(map[string][]*list.Element)
	}
	record := &SessionRecord{session: session}
	held, group := records.Order.PushFront(record), events.SessionGroup(session)
	records.Items[session] = held
	records.groups[group] = append(records.groups[group], held)
	if records.Order.Len() > sessionRecordsLimit {
		oldest := records.Order.Back()
		group := events.SessionGroup(oldest.Value.(*SessionRecord).session)
		records.drop(oldest)
		records.groups[group] = slices.DeleteFunc(records.groups[group], func(held *list.Element) bool { return held == oldest })
		if len(records.groups[group]) == 0 {
			delete(records.groups, group)
		}
	}
	return record
}

func (records *SessionRecords) drop(held *list.Element) {
	records.Order.Remove(held)
	delete(records.Items, held.Value.(*SessionRecord).session)
}

// Forget forgets every session.
func (records *SessionRecords) Forget() {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	records.Order.Init()
	clear(records.Items)
	clear(records.groups)
	for tie := range records.ties {
		tie.crossed = true
	}
}

// ForgetGroup forgets the sessions of group (events.SessionGroup), or every session where group is
// empty, as a server of an earlier release announces a change.
func (records *SessionRecords) ForgetGroup(group string) {
	if group == "" {
		records.Forget()
		return
	}
	records.Mu.Lock()
	defer records.Mu.Unlock()
	for _, held := range records.groups[group] {
		records.drop(held)
	}
	delete(records.groups, group)
	for tie := range records.ties {
		tie.crossed = tie.crossed || tie.group == group
	}
}

func ProofStoreFault(ctx context.Context, err error) string {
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
