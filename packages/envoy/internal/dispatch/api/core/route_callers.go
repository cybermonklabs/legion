package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type CallerKind uint8

const (
	CallerUndeclared CallerKind = iota
	CallerNone
	CallerSignedIn
	CallerBearer
	CallerBrowser
	CallerPerson
	CallerPersonApprove
	CallerOwnSession
	CallerLegionDaemon
	CallerFenceRaiser
	CallerRoleHolderDaemon
	CallerNoticeDaemon
	CallerResultsToken
	CallerAuthor
	CallerFollower
	CallerProjectRepositoryReader
	CallerAccessAccount
	CallerServiceAlone
	CallerSubscriptionRemover
	CallerUnscoped
	CallerProjectController
	CallerIssueCreator
	CallerStepWriter
	CallerProjectDaemon
	CallerPageOrBrokerToken
	CallerExclusionRosterReader
	CallerThePerson
	CallerPersonalCredential
	CallerAdmin
	CallerAdminApprove
	CallerSettings
	CallerSettingsOrController
	CallerBoxSession
	CallerSessionMoveConsumer
	CallerBrowserSignIn
	CallerProvenSession
	CallerPrivacyStore
	CallerSignInPerson
	CallerSignInApprove
	CallerReportSession
	CallerReportDaemon
	CallerNamedSession
	CallerIssuePlan
	CallerTaskExecutionDaemon
	CallerTaskRelease
	CallerWorkflowWaitSession
	CallerIssueCloser
	CallerResultSupersession
)

type CallerRefusal func(s *Server, r *http.Request, actor model.Actor, human bool) bool

type CallerKindFacts struct {
	Name               string        `json:"-" dispatch:"private"`
	Auth               string        `json:"-" dispatch:"private"`
	Scopes             RouteScopeSet `json:"-" dispatch:"private"`
	Alternative        scopeRule     `json:"-" dispatch:"private"`
	NoCredential       bool          `json:"-" dispatch:"private"`
	code               apicode.Code
	Message            string `json:"-" dispatch:"private"`
	refuse             func(s *Server, w http.ResponseWriter, r *http.Request, rule CallerRule)
	ScopeRefuses       CallerRefusal                                                           `json:"-" dispatch:"private"`
	Refuses            CallerRefusal                                                           `json:"-" dispatch:"private"`
	FenceRefuses       CallerRefusal                                                           `json:"-" dispatch:"private"`
	LateRefuses        CallerRefusal                                                           `json:"-" dispatch:"private"`
	LateGate           func(s *Server, route ApiRoute, next http.HandlerFunc) http.HandlerFunc `json:"-" dispatch:"private"`
	SocketGate         func(s *Server, next http.HandlerFunc) http.HandlerFunc                 `json:"-" dispatch:"private"`
	BrowserLate        bool                                                                    `json:"-" dispatch:"private"`
	OwnSession         bool                                                                    `json:"-" dispatch:"private"`
	IntoAnotherSession bool                                                                    `json:"-" dispatch:"private"`
	Path               string                                                                  `json:"-" dispatch:"private"`
	Record             bool                                                                    `json:"-" dispatch:"private"`
	Services           ServiceList                                                             `json:"-" dispatch:"private"`

	RefusesUnlisted     bool `json:"-" dispatch:"private"`
	LateRefusesUnlisted bool `json:"-" dispatch:"private"`
}

func CallerKindFactsOf(kind CallerKind) CallerKindFacts {
	switch kind {
	case CallerUndeclaredForAPI:
		return CallerKindFacts{Name: "callerUndeclared"}
	case CallerNoneForAPI:
		return CallerKindFacts{Name: "callerNone", Auth: "public", NoCredential: true}
	case CallerSignedInForAPI:
		return CallerKindFacts{Name: "callerSignedIn", Auth: "any"}
	case CallerBearerForAPI:
		return CallerKindFacts{Name: "callerBearer", Auth: "bearer", refuse: refuseBearer,
			Refuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return human }}
	case CallerBrowserForAPI:
		return CallerKindFacts{Name: "callerBrowser", Auth: "any", code: apicode.BrowserSignInRequired,
			Message: "a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in",
			Refuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case CallerPersonForAPI:
		return CallerKindFacts{Name: "callerPerson", Auth: "any", Scopes: V2PersonScope, IntoAnotherSession: true}
	case CallerPersonApproveForAPI:
		return CallerKindFacts{Name: "callerPersonApprove", Auth: "any", Scopes: V2SettlesScope, IntoAnotherSession: true}
	case CallerOwnSessionForAPI:
		return CallerKindFacts{Name: "callerOwnSession", Auth: "any", OwnSession: true}
	case CallerLegionDaemonForAPI:
		return CallerKindFacts{Name: "callerLegionDaemon", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateDaemonWriter}
	case CallerFenceRaiserForAPI:
		return CallerKindFacts{Name: "callerFenceRaiser", Auth: "any", code: apicode.FenceWriter, Path: "key",
			refuse: (*Server).refuseFenceRaiser, FenceRefuses: refusesFenceRaiser}
	case CallerRoleHolderDaemonForAPI:
		return CallerKindFacts{Name: "callerRoleHolderDaemon", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateDaemonWriter}
	case CallerNoticeDaemonForAPI:
		return CallerKindFacts{Name: "callerNoticeDaemon", Auth: "any", code: apicode.NoticeDaemonRequired,
			Message: "only the credential-proven daemon of this issue's project can post a notice",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return actor.Kind != "session" || actor.Project == nil || actor.ID != LegionDaemonSessionPrefix+*actor.Project
			}}
	case CallerResultsTokenForAPI:
		return CallerKindFacts{Name: "callerResultsToken", Auth: "any", code: apicode.ResultsScopeRequired,
			Message: "only a CI job's results token writes the result of a spec check, and this request's credential is not one",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !ProvesResultsToken(actor.Credential)
			}}
	case CallerAuthorForAPI:
		return CallerKindFacts{Name: "callerAuthor", Auth: "any", code: apicode.GoingAskerNamesNobody,
			Message: "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !graphstore.ProvesAuthor(actor.Recorded())
			}}
	case CallerFollowerForAPI:
		return CallerKindFacts{Name: "callerFollower", Auth: "any", code: apicode.FollowerForbidden, Path: "session_id",
			Message:  "a session may follow or unfollow only itself; acting for another session needs the person scope",
			LateGate: (*Server).gatePathSession}
	case CallerAccessAccountForAPI:
		return CallerKindFacts{Name: "callerAccessAccount", Auth: "bearer", code: apicode.AccessAccountRequired, BrowserLate: true,
			Services: serviceListAccessAccounts, LateRefusesUnlisted: true,
			Message: "only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers"}
	case CallerProjectRepositoryReaderForAPI:
		return CallerKindFacts{Name: "callerProjectRepositoryReader", Auth: "any", code: apicode.ProjectRepositoryReaderRequired,
			Services: serviceListProjectRepositoryReaders, RefusesUnlisted: true,
			Message: "only a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories"}
	case CallerServiceAloneForAPI:
		return CallerKindFacts{Name: "callerServiceAlone", Auth: "any", code: apicode.ServiceCallerRequired,
			Message: "only a verified service-account token, or the broker token of an account entry that names no person and no project, reads the covered repositories",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool { return !provesServiceAlone(actor) }}
	case CallerSubscriptionRemoverForAPI:
		return CallerKindFacts{Name: "callerSubscriptionRemover", Auth: "any", code: apicode.OAuthScopeRequired, Path: "session_id",
			refuse: refuseRemovalOfAnotherSession, LateGate: (*Server).gateSubscriptionRemover}
	case CallerUnscopedForAPI:
		return CallerKindFacts{Name: "callerUnscoped", Auth: "any", code: apicode.ProjectScope,
			Message: "a project-scoped credential cannot list Legion admission blocks",
			Refuses: func(s *Server, r *http.Request, _ model.Actor, _ bool) bool {
				_, scoped, err := s.CallerProject(r)
				return err != nil || scoped
			}}
	case CallerProjectControllerForAPI:
		return CallerKindFacts{Name: "callerProjectController", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			refuse: refuseControllerWriter, LateGate: (*Server).gateProjectController}
	case CallerIssueCreatorForAPI:
		return CallerKindFacts{Name: "callerIssueCreator", Auth: "any", code: apicode.IssueCreateScopeRequired,
			refuse: refuseIssueCreateWithNeitherScope, Refuses: refusesIssueCreator}
	case CallerStepWriterForAPI:
		return CallerKindFacts{Name: "callerStepWriter", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, LateGate: (*Server).gateDaemonWriter}
	case CallerProjectDaemonForAPI:
		return CallerKindFacts{Name: "callerProjectDaemon", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			Message:  "only this project's Legion daemon, on its own broker token that holds legion-status, makes this write",
			LateGate: (*Server).gateProjectDaemon}
	case callerPageOrBrokerToken:
		return CallerKindFacts{Name: "callerPageOrBrokerToken", Auth: "any", code: apicode.DocSocketCredentialRefused,
			Message: DocSocketCredentialRefusal, SocketGate: (*Server).refuseDocumentSocketCredential}
	case CallerThePersonForAPI:
		return CallerKindFacts{Name: "callerThePerson", Auth: "any", Scopes: V2PersonScope, IntoAnotherSession: true, code: apicode.PersonPodToken,
			Message: apiform.PersonPodRefusal("this route makes the person's own decision"),
			Refuses: refusesAPersonsPod}
	case CallerPersonalCredentialForAPI:
		return CallerKindFacts{Name: "callerPersonalCredential", Auth: "any", code: apicode.RunNeedsPersonCredential,
			Message: "start a run with your own sign-in or personal agent token", LateGate: (*Server).gateRunGrant}
	case CallerAdminForAPI:
		return CallerKindFacts{Name: "callerAdmin", Auth: "any", Scopes: V2PersonScope, code: apicode.AdminRequired,
			Message: adminRequiredText, LateRefuses: refusesAllButAnAdmin}
	case CallerAdminApproveForAPI:
		return CallerKindFacts{Name: "callerAdminApprove", Auth: "any", Scopes: V2SettlesScope, code: apicode.AdminRequired,
			Message: adminRequiredText, LateRefuses: refusesAllButAnAdmin}
	case CallerSettingsForAPI:
		return CallerKindFacts{Name: "callerSettings", Auth: "any", Scopes: SettingsScope}
	case CallerSettingsOrControllerForAPI:
		return CallerKindFacts{Name: "callerSettingsOrController", Auth: "any", Scopes: SettingsScope, Alternative: ControllerRuleForAPI}
	case CallerExclusionRosterReaderForAPI:
		return CallerKindFacts{Name: "callerExclusionRosterReader", Auth: "any", code: apicode.ServiceCallerRequired, Path: ExclusionRosterPath,
			Message: "only the read-only broker service configured for this project reads its exclusion roster",
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				return !s.ReadsExclusionRoster(actor, r.PathValue(ExclusionRosterPath))
			}}
	case CallerBoxSessionForAPI:
		return CallerKindFacts{Name: "callerBoxSession", Auth: "any", code: apicode.NotAuthor,
			Message: "only a session's own box sign-in token may reserve the move of its id",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesBoxSession(actor)
			}}
	case CallerSessionMoveConsumerForAPI:
		return CallerKindFacts{Name: "callerSessionMoveConsumer", Auth: "any", code: apicode.SessionMoveConsumerRequired,
			Services: serviceListSessionMoveConsumers, LateRefusesUnlisted: true,
			Message: "only a verified service-account token listed in DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment"}
	case CallerBrowserSignInForAPI:
		return CallerKindFacts{Name: "callerBrowserSignIn", Auth: "browser", code: apicode.BrowserSignInRequired,
			Message:      "sign in to Dispatch in a browser to use this route",
			ScopeRefuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case CallerSignInPersonForAPI:
		return CallerKindFacts{Name: "callerSignInPerson", Auth: "sign-in", Scopes: V2PersonScope, code: apicode.OAuthScopeRequired,
			Message: "sign in yourself to review or undo a command run", LateGate: (*Server).gateSignedRunGrant}
	case CallerSignInApproveForAPI:
		return CallerKindFacts{Name: "callerSignInApprove", Auth: "sign-in", Scopes: V2SettlesScope, code: apicode.OAuthScopeRequired,
			Message: "sign in yourself to review or undo a command run", LateGate: (*Server).gateSignedRunGrant}
	case CallerProvenSessionForAPI:
		return CallerKindFacts{Name: "callerProvenSession", Auth: "any", code: apicode.ParentApproverRequired,
			Message: "Only the child's parent architect can approve it. Use that session's proven credential.",
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				_, session, err := s.CallerSession(r)
				return err != nil || !session || !actor.Proven
			}}
	case CallerWorkflowWaitSessionForAPI:
		return CallerKindFacts{Name: "callerWorkflowWaitSession", Auth: "any", code: apicode.RoleHolderForbidden,
			Message: "write a workflow wait using your own proven session credential",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return WorkflowPeopleSession(actor) == ""
			}}
	case CallerPrivacyStoreForAPI:
		return CallerKindFacts{Name: "callerPrivacyStore", Auth: "any", code: apicode.PrivacyStoreRequired, Message: privacyStoreMessage,
			Services: serviceListPrivacyStores, LateRefusesUnlisted: true,
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				named := r.PathValue(ProjectPrivacyStorePath)
				return named != "" && named != s.PrivacyStoreOf(actor)
			}}
	case CallerReportSessionForAPI:
		return CallerKindFacts{Name: "callerReportSession", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true,
			Message: reportSessionRefusal, LateGate: (*Server).gateRunReport}
	case CallerReportDaemonForAPI:
		return CallerKindFacts{Name: "callerReportDaemon", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true, Path: "key",
			Message: ReportDaemonRefusal, LateGate: (*Server).gateRunReport}
	case CallerNamedSessionForAPI:
		return CallerKindFacts{Name: "callerNamedSession", Auth: "bearer", code: apicode.SessionScope, BrowserLate: true, Path: "session_id",
			Message: "only the session itself reads its unsubscribe requests and reports them", LateGate: (*Server).gateNamedSession}
	case CallerIssuePlanForAPI:
		return CallerKindFacts{Name: "callerIssuePlan", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateIssuePlan}
	case CallerTaskExecutionDaemonForAPI:
		return CallerKindFacts{Name: "callerTaskExecutionDaemon", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true,
			Message:  "only the proven daemon of the team that took the task records its launch execution",
			LateGate: (*Server).gateTaskCustodyWriter}
	case CallerTaskReleaseForAPI:
		return CallerKindFacts{Name: "callerTaskRelease", Auth: "any", code: apicode.RunReportForbidden, Path: "key",
			Message:  "only a signed-in person, the issue's own proven daemon or the proven daemon of a team that executes the task's attempt can release task custody",
			LateGate: (*Server).gateTaskCustodyWriter}
	case CallerIssueCloserForAPI:
		return CallerKindFacts{Name: "callerIssueCloser", Auth: "any", code: apicode.CloseCallerForbidden, Path: "key",
			Message:  "only the issue's proven project daemon or a person can close an issue on Dispatch's verified basis",
			LateGate: (*Server).gateIssueCloser}
	case CallerResultSupersession:
		return CallerKindFacts{Name: "callerResultSupersession", Auth: "any", code: apicode.ResultSupersessionForbidden,
			Message: "a signed-in person or a credential that proves its session must record the explanation",
			Path:    "id", LateGate: (*Server).gateResultSupersession}
	}
	return CallerKindFacts{}
}

func (s *Server) gateTaskCustodyWriter(route ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.AdmittedCaller(w, r)
		if !ok {
			return
		}
		if rule.Kind == CallerTaskReleaseForAPI && human && caller.Kind == "user" {
			next(w, r)
			return
		}
		if !CredentialProvesSession(caller) {
			s.RefuseCaller(w, r, rule)
			return
		}
		writer, err := s.RequestWriter(r, nil)
		if err != nil {
			s.WriteAuthenticationError(w, r, err)
			return
		}
		project := writer.CallerProject
		if rule.Kind == CallerTaskReleaseForAPI {
			project = LegionProjectOf(r.PathValue(CallerKindFactsOf(rule.Kind).Path))
		}
		if project == "" || !writer.provesReportSession() {
			s.RefuseCaller(w, r, rule)
			return
		}
		if !writer.ProvesProjectDaemon(project) {
			executes, err := s.executesOutsideTask(r, route, writer)
			if err != nil {
				s.WriteHandlerError(w, r, err)
				return
			}
			if !executes {
				s.RefuseCaller(w, r, rule)
				return
			}
		}
		next(w, r)
	}
}

func (facts CallerKindFacts) Lacks() string {
	refusesUnlisted := facts.RefusesUnlisted || facts.LateRefusesUnlisted
	refuses := refusesUnlisted || facts.ScopeRefuses != nil || facts.Refuses != nil || facts.FenceRefuses != nil || facts.LateRefuses != nil || facts.LateGate != nil || facts.SocketGate != nil
	switch {
	case facts.Auth == "":
		return "states no auth, which the route indexes name"
	case refuses && facts.code.IsZero() && facts.refuse == nil:
		return "refuses a caller and states no code to refuse it with"
	case !facts.code.IsZero() && !refuses:
		return "states a code, " + facts.code.Name() + ", and no part of the caller gate that gives it (scopeRefuses, refuses, refusesUnlisted, fenceRefuses, lateRefuses, lateRefusesUnlisted, lateGate, socketGate)"
	case !facts.code.IsZero() && facts.refuse == nil && facts.Message == "":
		return "states a code, " + facts.code.Name() + ", and no message to write it with"
	case facts.BrowserLate && facts.LateRefuses == nil && !facts.LateRefusesUnlisted && facts.LateGate == nil:
		return "marks browserLate and states no late part to refuse a browser in"
	case facts.OwnSession && refusesUnlisted:
		return "holds its caller to one session (ownSession) and to a service list, and each part of the caller gate that asks for one leaves out the other"
	case facts.LateGate != nil && (facts.LateRefuses != nil || facts.LateRefusesUnlisted):
		return "states a late refusal (lateRefuses, lateRefusesUnlisted) beside a lateGate, which then never runs"
	case refusesUnlisted && facts.Services == serviceListNone:
		return "refuses every account its service list does not name and names no list (services), so it refuses the accounts it is for too"
	case facts.Services != serviceListNone && !refusesUnlisted:
		return "names a service list (services) and refuses no account outside it (refusesUnlisted, lateRefusesUnlisted)"
	}
	return ""
}

func refusesAPersonsPod(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential != nil && actor.Credential.PersonPod
}

// CodegraphGateCredential identifies the verified release-gate caller, which the server resolves
// on the registration route alone (decideCodegraphRegistrationToken).
var CodegraphGateCredential = &model.Credential{}

// AdminRule is whom a callerAdmin or callerAdminApprove route admits beside an administrator of
// this Dispatch signed in as themselves (AdminReaches, refusesAllButAnAdmin).
type AdminRule uint8

const (
	// AdminSignedIn admits nobody else: the members routes.
	AdminSignedIn AdminRule = iota
	// AdminCodegraphOwner also admits an administrator's agent credential whose project list names
	// DISPATCH_CODEGRAPH_OWNER_PROJECT: the CodeGraph operator routes.
	AdminCodegraphOwner
	// AdminCodegraphRegistration admits whom AdminCodegraphOwner admits and the CodeGraph release
	// gate's verified Google identity (CodegraphGateCredential): the registration read alone.
	AdminCodegraphRegistration
)

// Codegraph reports whether rule is a CodeGraph operator rule, which reads
// DISPATCH_CODEGRAPH_OWNER_PROJECT.
func (rule AdminRule) Codegraph() bool {
	return rule == AdminCodegraphOwner || rule == AdminCodegraphRegistration
}

const codegraphAdminRequiredText = "this CodeGraph operation requires an administrator and a credential for its owner project or the administrator's own sign-in"

// AdminScopesWaived reports whether rule admits caller before the scopes of its kind are read: the
// release gate's identity holds no scope, and only the registration read's rule admits it.
func AdminScopesWaived(rule CallerRule, caller model.Actor) bool {
	return rule.Admins == AdminCodegraphRegistration && caller.Credential == CodegraphGateCredential
}

func refusesAPerson(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential.Holds(model.ScopePerson)
}

type Caller struct {
	Kind CallerKind
	// Refusal is the code a callerBearer route answers a person at a browser with, since each
	// bearer route names its own (bearerRefusalMessage). Every other kind's code is its kind's
	// (callerRuleRefusalCode), and register refuses a rule of another kind that names one.
	Refusal apicode.Code
	// Record is the record a callerLegionDaemon or callerStepWriter route writes, as its refusal of
	// a writer that is no daemon of the issue names it: "a step record", "a plan"
	// (refuseNotTheDaemon).
	Record string
	// Admins is whom a callerAdmin or callerAdminApprove route admits beside an administrator
	// signed in as themselves (AdminRule), and register refuses a rule of another kind that names
	// one.
	Admins AdminRule
}

func CallerRuleRefusalCode(rule Caller) apicode.Code {
	if rule.Kind == CallerBearer {
		return rule.Refusal
	}
	return CallerKindFactsOf(rule.Kind).code
}

var SocketMounts = []RouteDecl{
	{Method: http.MethodGet, Pattern: LiveSocketPattern, Caller: CallerRule{Kind: CallerSignedInForAPI}},
	{Method: http.MethodGet, Pattern: DocumentSocketPattern, Caller: CallerRule{Kind: callerPageOrBrokerToken}},
}

func DeclaredSocket(pattern string) RouteDecl {
	for _, socket := range SocketMounts {
		if socket.Pattern == pattern {
			return socket
		}
	}
	panic("api: socketMounts declares no socket at " + pattern)
}

var ErrNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

type admittedCallerKey struct{}

func AdmittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	return AdmittedCallerIn(r.Context())
}

func AdmitCaller(r *http.Request, caller ResolvedCaller) *http.Request {
	ctx := r.Context()
	noteRefusalCaller(ctx, caller)
	if _, decided := ctx.Value(ResolvedCallerKey{}).(ResolvedCaller); !decided {
		ctx = context.WithValue(ctx, ResolvedCallerKey{}, caller)
	}
	return r.WithContext(context.WithValue(ctx, admittedCallerKey{}, caller))
}

func AdmittedCallerIn(ctx context.Context) (actor model.Actor, human, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(ResolvedCaller)
	return caller.Actor, caller.Human, ok
}

func (s *Server) AdmittedCaller(w http.ResponseWriter, r *http.Request) (actor model.Actor, human, ok bool) {
	actor, human, ok = AdmittedCallerOf(r)
	if !ok {
		s.WriteHandlerError(w, r, ErrNoAdmittedCaller)
	}
	return actor, human, ok
}

func (s *Server) AdmittedCredential(w http.ResponseWriter, r *http.Request) (*model.Credential, bool) {
	caller, _, ok := s.AdmittedCaller(w, r)
	switch {
	case !ok:
		return nil, false
	case caller.Credential == nil:
		return scopelessCredential, true
	}
	return caller.Credential, true
}

func (s *Server) RefuseCaller(w http.ResponseWriter, r *http.Request, rule CallerRule) {
	if rule.Admins.Codegraph() {
		WriteError(w, r, apicode.AdminRequired, codegraphAdminRequiredText)
		return
	}
	facts := CallerKindFactsOf(rule.Kind)
	if facts.refuse != nil {
		facts.refuse(s, w, r, rule)
		return
	}
	WriteError(w, r, CallerRuleRefusalCode(rule), facts.Message)
}

func refuseBearer(s *Server, w http.ResponseWriter, r *http.Request, rule CallerRule) {
	s.WriteHandlerError(w, r, BearerRefusal(rule))
}

func BearerRefusal(rule CallerRule) error {
	message, _ := BearerRefusalMessage(rule.Refusal)
	return Errorf(rule.Refusal, "%s", message)
}

func refuseRemovalOfAnotherSession(_ *Server, w http.ResponseWriter, r *http.Request, rule CallerRule) {
	RefuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
		"a session may remove only its own subscription; removing session %s's needs the %s scope",
		r.PathValue(CallerKindFactsOf(rule.Kind).Path), model.ScopePerson))
}

func refuseUnprovenRemover(w http.ResponseWriter, r *http.Request, named string) {
	why := "This credential proves no session"
	if named != "" {
		why = fmt.Sprintf("Session %s is only named by this credential and not proven by it", named)
	}
	RefuseMissingScope(w, r, model.ScopePerson, why+", so this removal is refused. "+
		"End the subscription in the agent's own program, or ask a person to unsubscribe the agent on the page.")
}

func BearerRefusalMessage(refusal apicode.Code) (message string, known bool) {
	switch refusal {
	case apicode.AcceptForbidden:
		return "accept requires an agent bearer token", true
	case apicode.HandoffForbidden:
		return "a handoff is written by an agent session under a bearer token, naming itself in actor", true
	case apicode.ReplyForbidden:
		return "reply requires an agent bearer token", true
	}
	return "", false
}

func (s *Server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule CallerRule) {
	key := r.PathValue(CallerKindFactsOf(rule.Kind).Path)
	daemon := LegionDaemonSessionOf(key)
	switch rule.Kind {
	case CallerRoleHolderDaemonForAPI:
		WriteError(w, r, CallerRuleRefusalCode(rule), fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, LegionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	case CallerStepWriterForAPI:
		WriteError(w, r, CallerRuleRefusalCode(rule), fmt.Sprintf(
			"only %s; or, for a run of role %s alone, the issue's assignee, on a credential that holds the %s scope",
			IssueDaemonText(rule.Record, key), workflowstore.RoleAcceptance, model.ScopePerson))
	default:
		WriteError(w, r, CallerRuleRefusalCode(rule), "only "+IssueDaemonText(rule.Record, key))
	}
}
