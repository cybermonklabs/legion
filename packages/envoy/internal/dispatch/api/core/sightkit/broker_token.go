package sightkit

import (
	"container/list"
	"context"
	"errors"
	"fmt"

	"net/http"

	"reflect"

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
	name    string
	Person  string           `json:"-" dispatch:"private"`
	Use     store.SessionUse `json:"-" dispatch:"private"`
}

type SessionRecords struct {
	Mu     sync.Mutex               `json:"-" dispatch:"private"`
	Order  list.List                `json:"-" dispatch:"private"`
	Items  map[string]*list.Element `json:"-" dispatch:"private"`
	named  map[string]*list.Element
	writes map[*sessionWrite]struct{}
	missed map[missedRecord]int
}

type sessionWrite struct {
	name      string
	overtaken bool
}

func (records *SessionRecords) Remember(session string) *SessionRecord {
	if element, held := records.Items[session]; held {
		records.Order.MoveToFront(element)
		return element.Value.(*SessionRecord)
	}
	if records.Items == nil {
		records.Items, records.named = make(map[string]*list.Element), make(map[string]*list.Element)
	}
	record := &SessionRecord{session: session, name: events.SessionAccessName(session)}
	element := records.Order.PushFront(record)
	records.Items[session], records.named[record.name] = element, element
	if records.Order.Len() > sessionRecordsLimit {
		records.drop(records.Order.Back())
	}
	return record
}

func (records *SessionRecords) drop(element *list.Element) {
	record := records.Order.Remove(element).(*SessionRecord)
	delete(records.Items, record.session)
	delete(records.named, record.name)
}

// Write runs write, which settles in the database what this process may then remember of session, and lets remember keep it.
// A process that forgets the session while write runs does not remember it: what another process wrote can stand in front of it.
func (records *SessionRecords) Write(session string, write func() (settled bool, err error), remember func(*SessionRecord)) error {
	running := &sessionWrite{name: events.SessionAccessName(session)}
	records.Mu.Lock()
	if records.writes == nil {
		records.writes = make(map[*sessionWrite]struct{})
	}
	records.writes[running] = struct{}{}
	records.Mu.Unlock()
	settled := false
	defer func() {
		records.Mu.Lock()
		defer records.Mu.Unlock()
		delete(records.writes, running)
		if settled && !running.overtaken {
			remember(records.Remember(session))
		}
	}()
	written, err := write()
	settled = written && err == nil
	return err
}

// Forget forgets every session.
func (records *SessionRecords) Forget() {
	records.Mu.Lock()
	defer records.Mu.Unlock()
	records.Order.Init()
	clear(records.Items)
	clear(records.named)
	for running := range records.writes {
		running.overtaken = true
	}
}

// ForgetNamed forgets the session that a message on events.SessionAccessChannel names. A message of a build from before the
// messages had a name is empty, and then it forgets every session.
func (records *SessionRecords) ForgetNamed(name string) {
	if name == "" {
		records.Forget()
		return
	}
	records.Mu.Lock()
	defer records.Mu.Unlock()
	if element, held := records.named[name]; held {
		records.drop(element)
	}
	for running := range records.writes {
		running.overtaken = running.overtaken || running.name == name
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
