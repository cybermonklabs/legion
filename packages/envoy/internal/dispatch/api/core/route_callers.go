package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type callerKindFacts struct {
	Name               string        `json:"-" dispatch:"private"`
	Auth               string        `json:"-" dispatch:"private"`
	Scopes             RouteScopeSet `json:"-" dispatch:"private"`
	Alternative        scopeRule     `json:"-" dispatch:"private"`
	NoCredential       bool          `json:"-" dispatch:"private"`
	code               apicode.Code
	message            string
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

func CallerKindFactsOf(kind CallerKind) callerKindFacts {
	switch kind {
	case CallerUndeclaredForAPI:
		return callerKindFacts{Name: "callerUndeclared"}
	case CallerNoneForAPI:
		return callerKindFacts{Name: "callerNone", Auth: "public", NoCredential: true}
	case CallerSignedInForAPI:
		return callerKindFacts{Name: "callerSignedIn", Auth: "any"}
	case CallerBearerForAPI:
		return callerKindFacts{Name: "callerBearer", Auth: "bearer", refuse: refuseBearer,
			Refuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return human }}
	case CallerBrowserForAPI:
		return callerKindFacts{Name: "callerBrowser", Auth: "any", code: apicode.BrowserSignInRequired,
			message: "a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in",
			Refuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case CallerPersonForAPI:
		return callerKindFacts{Name: "callerPerson", Auth: "any", Scopes: V2PersonScope, IntoAnotherSession: true}
	case CallerPersonApproveForAPI:
		return callerKindFacts{Name: "callerPersonApprove", Auth: "any", Scopes: V2SettlesScope, IntoAnotherSession: true}
	case CallerOwnSessionForAPI:
		return callerKindFacts{Name: "callerOwnSession", Auth: "any", OwnSession: true}
	case CallerLegionDaemonForAPI:
		return callerKindFacts{Name: "callerLegionDaemon", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateDaemonWriter}
	case CallerFenceRaiserForAPI:
		return callerKindFacts{Name: "callerFenceRaiser", Auth: "any", code: apicode.FenceWriter, Path: "key",
			refuse: (*Server).refuseFenceRaiser, FenceRefuses: refusesFenceRaiser}
	case CallerRoleHolderDaemonForAPI:
		return callerKindFacts{Name: "callerRoleHolderDaemon", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateDaemonWriter}
	case CallerNoticeDaemonForAPI:
		return callerKindFacts{Name: "callerNoticeDaemon", Auth: "any", code: apicode.NoticeDaemonRequired,
			message: "only the credential-proven daemon of this issue's project can post a notice",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return actor.Kind != "session" || actor.Project == nil || actor.ID != LegionDaemonSessionPrefix+*actor.Project
			}}
	case CallerResultsTokenForAPI:
		return callerKindFacts{Name: "callerResultsToken", Auth: "any", code: apicode.ResultsScopeRequired,
			message: "only a CI job's results token writes the result of a spec check, and this request's credential is not one",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !ProvesResultsToken(actor.Credential)
			}}
	case CallerAuthorForAPI:
		return callerKindFacts{Name: "callerAuthor", Auth: "any", code: apicode.GoingAskerNamesNobody,
			message: "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !graphstore.ProvesAuthor(actor.Recorded())
			}}
	case CallerFollowerForAPI:
		return callerKindFacts{Name: "callerFollower", Auth: "any", code: apicode.FollowerForbidden, Path: "session_id",
			message:  "a session may follow or unfollow only itself; acting for another session needs the person scope",
			LateGate: (*Server).gatePathSession}
	case CallerAccessAccountForAPI:
		return callerKindFacts{Name: "callerAccessAccount", Auth: "bearer", code: apicode.AccessAccountRequired, BrowserLate: true,
			Services: serviceListAccessAccounts, LateRefusesUnlisted: true,
			message: "only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers"}
	case CallerProjectRepositoryReaderForAPI:
		return callerKindFacts{Name: "callerProjectRepositoryReader", Auth: "any", code: apicode.ProjectRepositoryReaderRequired,
			Services: serviceListProjectRepositoryReaders, RefusesUnlisted: true,
			message: "only a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories"}
	case CallerServiceAloneForAPI:
		return callerKindFacts{Name: "callerServiceAlone", Auth: "any", code: apicode.ServiceCallerRequired,
			message: "only a verified service-account token, or the broker token of an account entry that names no person and no project, reads the covered repositories",
			Refuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool { return !provesServiceAlone(actor) }}
	case CallerSubscriptionRemoverForAPI:
		return callerKindFacts{Name: "callerSubscriptionRemover", Auth: "any", code: apicode.OAuthScopeRequired, Path: "session_id",
			refuse: refuseRemovalOfAnotherSession, LateGate: (*Server).gateSubscriptionRemover}
	case CallerUnscopedForAPI:
		return callerKindFacts{Name: "callerUnscoped", Auth: "any", code: apicode.ProjectScope,
			message: "a project-scoped credential cannot list Legion admission blocks",
			Refuses: func(s *Server, r *http.Request, _ model.Actor, _ bool) bool {
				_, scoped, err := s.CallerProject(r)
				return err != nil || scoped
			}}
	case CallerProjectControllerForAPI:
		return callerKindFacts{Name: "callerProjectController", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			refuse: refuseControllerWriter, LateGate: (*Server).gateProjectController}
	case CallerIssueCreatorForAPI:
		return callerKindFacts{Name: "callerIssueCreator", Auth: "any", code: apicode.IssueCreateScopeRequired,
			refuse: refuseIssueCreateWithNeitherScope, Refuses: refusesIssueCreator}
	case CallerStepWriterForAPI:
		return callerKindFacts{Name: "callerStepWriter", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, LateGate: (*Server).gateDaemonWriter}
	case CallerProjectDaemonForAPI:
		return callerKindFacts{Name: "callerProjectDaemon", Auth: "any", code: apicode.RoleHolderForbidden, Path: "key",
			message:  "only this project's Legion daemon, on its own broker token that holds legion-status, makes this write",
			LateGate: (*Server).gateProjectDaemon}
	case callerPageOrBrokerToken:
		return callerKindFacts{Name: "callerPageOrBrokerToken", Auth: "any", code: apicode.DocSocketCredentialRefused,
			message: DocSocketCredentialRefusal, SocketGate: (*Server).refuseDocumentSocketCredential}
	case CallerThePersonForAPI:
		return callerKindFacts{Name: "callerThePerson", Auth: "any", Scopes: V2PersonScope, IntoAnotherSession: true, code: apicode.PersonPodToken,
			message: PersonPodDecisionRefusal("this route makes the person's own decision"),
			Refuses: refusesAPersonsPod}
	case CallerPersonalCredentialForAPI:
		return callerKindFacts{Name: "callerPersonalCredential", Auth: "any", code: apicode.RunNeedsPersonCredential,
			message: "start a run with your own sign-in or personal agent token", LateGate: (*Server).gateRunGrant}
	case CallerAdminForAPI:
		return callerKindFacts{Name: "callerAdmin", Auth: "any", Scopes: V2PersonScope, code: apicode.AdminRequired,
			message: adminRequiredText, LateRefuses: refusesAllButAnAdmin}
	case CallerAdminApproveForAPI:
		return callerKindFacts{Name: "callerAdminApprove", Auth: "any", Scopes: V2SettlesScope, code: apicode.AdminRequired,
			message: adminRequiredText, LateRefuses: refusesAllButAnAdmin}
	case CallerSettingsForAPI:
		return callerKindFacts{Name: "callerSettings", Auth: "any", Scopes: SettingsScope}
	case CallerSettingsOrControllerForAPI:
		return callerKindFacts{Name: "callerSettingsOrController", Auth: "any", Scopes: SettingsScope, Alternative: ControllerRuleForAPI}
	case CallerExclusionRosterReaderForAPI:
		return callerKindFacts{Name: "callerExclusionRosterReader", Auth: "any", code: apicode.ServiceCallerRequired, Path: ExclusionRosterPath,
			message: "only the read-only broker service configured for this project reads its exclusion roster",
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				return !readsExclusionRoster(actor, s.Deps.ExclusionRosterReaders[r.PathValue(ExclusionRosterPath)])
			}}
	case CallerBoxSessionForAPI:
		return callerKindFacts{Name: "callerBoxSession", Auth: "any", code: apicode.NotAuthor,
			message: "only a session's own box sign-in token may reserve the move of its id",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesBoxSession(actor)
			}}
	case CallerSessionMoveConsumerForAPI:
		return callerKindFacts{Name: "callerSessionMoveConsumer", Auth: "any", code: apicode.SessionMoveConsumerRequired,
			Services: serviceListSessionMoveConsumers, LateRefusesUnlisted: true,
			message: "only a verified service-account token listed in DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment"}
	case CallerBrowserSignInForAPI:
		return callerKindFacts{Name: "callerBrowserSignIn", Auth: "browser", code: apicode.BrowserSignInRequired,
			message:      "sign in to Dispatch in a browser to use this route",
			ScopeRefuses: func(_ *Server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case CallerSignInPersonForAPI:
		return callerKindFacts{Name: "callerSignInPerson", Auth: "sign-in", Scopes: V2PersonScope, code: apicode.OAuthScopeRequired,
			message: "sign in yourself to review or undo a command run", LateGate: (*Server).gateSignedRunGrant}
	case CallerSignInApproveForAPI:
		return callerKindFacts{Name: "callerSignInApprove", Auth: "sign-in", Scopes: V2SettlesScope, code: apicode.OAuthScopeRequired,
			message: "sign in yourself to review or undo a command run", LateGate: (*Server).gateSignedRunGrant}
	case CallerProvenSessionForAPI:
		return callerKindFacts{Name: "callerProvenSession", Auth: "any", code: apicode.ParentApproverRequired,
			message: "Only the child's parent architect can approve it. Use that session's proven credential.",
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				_, session, err := s.CallerSession(r)
				return err != nil || !session || !actor.Proven
			}}
	case CallerWorkflowWaitSessionForAPI:
		return callerKindFacts{Name: "callerWorkflowWaitSession", Auth: "any", code: apicode.RoleHolderForbidden,
			message: "write a workflow wait using your own proven session credential",
			LateRefuses: func(_ *Server, _ *http.Request, actor model.Actor, _ bool) bool {
				return WorkflowPeopleSession(actor) == ""
			}}
	case CallerPrivacyStoreForAPI:
		return callerKindFacts{Name: "callerPrivacyStore", Auth: "any", code: apicode.PrivacyStoreRequired, message: privacyStoreMessage,
			Services: serviceListPrivacyStores, LateRefusesUnlisted: true,
			LateRefuses: func(s *Server, r *http.Request, actor model.Actor, _ bool) bool {
				named := r.PathValue(ProjectPrivacyStorePath)
				return named != "" && named != s.PrivacyStoreOf(actor)
			}}
	case CallerReportSessionForAPI:
		return callerKindFacts{Name: "callerReportSession", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true,
			message: reportSessionRefusal, LateGate: (*Server).gateRunReport}
	case CallerReportDaemonForAPI:
		return callerKindFacts{Name: "callerReportDaemon", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true, Path: "key",
			message: ReportDaemonRefusal, LateGate: (*Server).gateRunReport}
	case CallerNamedSessionForAPI:
		return callerKindFacts{Name: "callerNamedSession", Auth: "bearer", code: apicode.SessionScope, BrowserLate: true, Path: "session_id",
			message: "only the session itself reads its unsubscribe requests and reports them", LateGate: (*Server).gateNamedSession}
	case CallerIssuePlanForAPI:
		return callerKindFacts{Name: "callerIssuePlan", Auth: "any", code: apicode.StepWriter, Path: "key", Record: true,
			refuse: (*Server).refuseNotTheDaemon, Refuses: refusesAPerson, LateGate: (*Server).gateIssuePlan}
	case CallerTaskExecutionDaemonForAPI:
		return callerKindFacts{Name: "callerTaskExecutionDaemon", Auth: "bearer", code: apicode.RunReportForbidden, BrowserLate: true,
			message:  "only the proven daemon of the team that took the task records its launch execution",
			LateGate: (*Server).gateTaskCustodyWriter}
	case CallerTaskReleaseForAPI:
		return callerKindFacts{Name: "callerTaskRelease", Auth: "any", code: apicode.RunReportForbidden, Path: "key",
			message:  "only a signed-in person, the issue's own proven daemon or the proven daemon of a team that executes the task's attempt can release task custody",
			LateGate: (*Server).gateTaskCustodyWriter}
	case CallerIssueCloserForAPI:
		return callerKindFacts{Name: "callerIssueCloser", Auth: "any", code: apicode.CloseCallerForbidden, Path: "key",
			message:  "only the issue's proven project daemon or a person can close an issue on Dispatch's verified basis",
			LateGate: (*Server).gateIssueCloser}
	case CallerResultSupersession:
		return callerKindFacts{Name: "callerResultSupersession", Auth: "any", code: apicode.ResultSupersessionForbidden,
			message: "a signed-in person or a credential that proves its session must record the explanation",
			Path:    "id", LateGate: (*Server).gateResultSupersession}
	}
	return callerKindFacts{}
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

func (facts callerKindFacts) Lacks() string {
	refusesUnlisted := facts.RefusesUnlisted || facts.LateRefusesUnlisted
	refuses := refusesUnlisted || facts.ScopeRefuses != nil || facts.Refuses != nil || facts.FenceRefuses != nil || facts.LateRefuses != nil || facts.LateGate != nil || facts.SocketGate != nil
	switch {
	case facts.Auth == "":
		return "states no auth, which the route indexes name"
	case refuses && facts.code.IsZero() && facts.refuse == nil:
		return "refuses a caller and states no code to refuse it with"
	case !facts.code.IsZero() && !refuses:
		return "states a code, " + facts.code.Name() + ", and no part of the caller gate that gives it (scopeRefuses, refuses, refusesUnlisted, fenceRefuses, lateRefuses, lateRefusesUnlisted, lateGate, socketGate)"
	case !facts.code.IsZero() && facts.refuse == nil && facts.message == "":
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
	facts := CallerKindFactsOf(rule.Kind)
	if facts.refuse != nil {
		facts.refuse(s, w, r, rule)
		return
	}
	WriteError(w, r, CallerRuleRefusalCode(rule), facts.message)
}

func refuseBearer(_ *Server, w http.ResponseWriter, r *http.Request, rule CallerRule) {
	message, _ := BearerRefusalMessage(rule.Refusal)
	WriteError(w, r, rule.Refusal, message)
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
