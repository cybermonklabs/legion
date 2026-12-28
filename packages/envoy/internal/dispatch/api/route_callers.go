package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strconv"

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
	CallerFenceRaiser
)

type callerKindFacts struct {
	auth               string
	scopes             routeScopeSet
	alternative        scopeRule
	noCredential       bool
	code               apicode.Code
	message            string
	refuse             func(s *server, w http.ResponseWriter, r *http.Request, rule callerRule)
	scopeRefuses       func(s *server, r *http.Request, actor model.Actor, human bool) bool
	refuses            func(s *server, r *http.Request, actor model.Actor, human bool) bool
	fenceRefuses       func(s *server, r *http.Request, actor model.Actor, human bool) bool
	lateRefuses        func(s *server, r *http.Request, actor model.Actor, human bool) bool
	lateGate           func(s *server, route apiRoute, next http.HandlerFunc) http.HandlerFunc
	socketGate         func(s *server, next http.HandlerFunc) http.HandlerFunc
	browserLate        bool
	ownSession         bool
	intoAnotherSession bool
	path               string
	record             bool
}

func callerKindFactsOf(kind CallerKind) callerKindFacts {
	switch kind {
	case callerNone:
		return callerKindFacts{auth: "public", noCredential: true}
	case callerSignedIn:
		return callerKindFacts{auth: "any"}
	case callerBearer:
		return callerKindFacts{auth: "bearer", refuse: refuseBearer,
			refuses: func(_ *server, _ *http.Request, _ model.Actor, human bool) bool { return human }}
	case callerBrowser:
		return callerKindFacts{auth: "any", code: apicode.BrowserSignInRequired,
			message: "a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in",
			refuses: refusesAllButABrowser}
	case callerPerson:
		return callerKindFacts{auth: "any", scopes: v2PersonScope, intoAnotherSession: true}
	case callerPersonApprove:
		return callerKindFacts{auth: "any", scopes: v2SettlesScope, intoAnotherSession: true}
	case callerOwnSession:
		return callerKindFacts{auth: "any", ownSession: true}
	case callerLegionDaemon:
		return callerKindFacts{auth: "any", code: apicode.StepWriter, path: "key", record: true,
			refuse: (*server).refuseNotTheDaemon, refuses: refusesAPerson, lateGate: (*server).gateDaemonWriter}
	case callerRoleHolderDaemon:
		return callerKindFacts{auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			refuse: (*server).refuseNotTheDaemon, refuses: refusesAPerson, lateGate: (*server).gateDaemonWriter}
	case callerNoticeDaemon:
		return callerKindFacts{name: "callerNoticeDaemon", auth: "any", code: apicode.NoticeDaemonRequired,
			message: "only the credential-proven daemon of this issue's project can post a notice",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return actor.Kind != "session" || actor.Project == nil || actor.ID != legionDaemonSessionPrefix+*actor.Project
			}}
	case callerResultsToken:
		return callerKindFacts{auth: "any", code: apicode.ResultsScopeRequired,
			message: "only a CI job's results token writes the result of a spec check, and this request's credential is not one",
			lateRefuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesResultsToken(actor.Credential)
			}}
	case callerAuthor:
		return callerKindFacts{auth: "any", code: apicode.GoingAskerNamesNobody,
			message: "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !graphstore.ProvesAuthor(actor.Recorded())
			}}
	case callerFollower:
		return callerKindFacts{auth: "any", code: apicode.FollowerForbidden, path: "session_id",
			message:  "a session may follow or unfollow only itself; acting for another session needs the person scope",
			lateGate: (*server).gatePathSession}
	case callerAccessAccount:
		return callerKindFacts{auth: "bearer", code: apicode.AccessAccountRequired, browserLate: true,
			message: "only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers",
			lateRefuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.AccessAccounts)
			}}
	case callerProjectRepositoryReader:
		return callerKindFacts{auth: "any", code: apicode.ProjectRepositoryReaderRequired,
			message: "only a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories",
			refuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.ProjectRepositoryReaders)
			}}
	case callerServiceAlone:
		return callerKindFacts{auth: "any", code: apicode.ServiceCallerRequired,
			message: "only a verified service-account token, or the broker token of an account entry that names no person and no project, reads the covered repositories",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool { return !provesServiceAlone(actor) }}
	case callerSubscriptionRemover:
		return callerKindFacts{auth: "any", code: apicode.OAuthScopeRequired, path: "session_id",
			refuse: refuseRemovalOfAnotherSession, lateGate: (*server).gatePathSession}
	case callerUnscoped:
		return callerKindFacts{auth: "any", code: apicode.ProjectScope,
			message: "a project-scoped credential cannot list Legion admission blocks",
			refuses: func(s *server, r *http.Request, _ model.Actor, _ bool) bool {
				_, scoped, err := s.callerProject(r)
				return err != nil || scoped
			}}
	case callerProjectController:
		return callerKindFacts{auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			refuse: refuseControllerWriter, lateGate: (*server).gateProjectController}
	case callerIssueCreator:
		return callerKindFacts{auth: "any", code: apicode.IssueCreateScopeRequired,
			refuse: refuseIssueCreateWithNeitherScope, refuses: refusesIssueCreator}
	case callerStepWriter:
		return callerKindFacts{auth: "any", code: apicode.StepWriter, path: "key", record: true,
			refuse: (*server).refuseNotTheDaemon, lateGate: (*server).gateDaemonWriter}
	case callerProjectDaemon:
		return callerKindFacts{auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			message:  "only this project's Legion daemon, on its own broker token that holds legion-status, makes this write",
			lateGate: (*server).gateProjectDaemon}
	case callerPageOrBrokerToken:
		return callerKindFacts{auth: "any", code: apicode.DocSocketCredentialRefused,
			message: docSocketCredentialRefusal, socketGate: (*server).refuseDocumentSocketCredential}
	case callerThePerson:
		return callerKindFacts{auth: "any", scopes: v2PersonScope, intoAnotherSession: true, code: apicode.PersonPodToken,
			message: personPodDecisionRefusal("this route makes the person's own decision"),
			refuses: refusesAPersonsPod}
	case callerPersonalCredential:
		return callerKindFacts{auth: "any", code: apicode.RunNeedsPersonCredential,
			message: "start a run with your own sign-in or personal agent token", lateGate: (*server).gateRunGrant}
	case callerAdmin:
		return callerKindFacts{auth: "any", scopes: v2PersonScope, code: apicode.AdminRequired,
			message: adminRequiredText, lateRefuses: refusesAllButAnAdmin}
	case callerAdminApprove:
		return callerKindFacts{auth: "any", scopes: v2SettlesScope, code: apicode.AdminRequired,
			message: adminRequiredText, lateRefuses: refusesAllButAnAdmin}
	case callerSettings:
		return callerKindFacts{auth: "any", scopes: settingsScope}
	case callerSettingsOrController:
		return callerKindFacts{auth: "any", scopes: settingsScope, alternative: controllerRule}
	case callerExclusionRosterReader:
		return callerKindFacts{auth: "any", code: apicode.ServiceCallerRequired, path: exclusionRosterPath,
			message: "only the read-only broker service configured for this project reads its exclusion roster",
			lateRefuses: func(s *server, r *http.Request, actor model.Actor, _ bool) bool {
				return !readsExclusionRoster(actor, s.deps.ExclusionRosterReaders[r.PathValue(exclusionRosterPath)])
			}}
	case callerBoxSession:
		return callerKindFacts{auth: "any", code: apicode.NotAuthor,
			message: "only a session's own box sign-in token may reserve the move of its id",
			lateRefuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesBoxSession(actor)
			}}
	case callerSessionMoveConsumer:
		return callerKindFacts{auth: "any", code: apicode.SessionMoveConsumerRequired,
			message: "only a verified service-account token listed in DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment",
			lateRefuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.SessionMoveConsumers)
			}}
	case callerBrowserSignIn:
		return callerKindFacts{auth: "browser", code: apicode.BrowserSignInRequired,
			message:      "sign in to Dispatch in a browser to use this route",
			scopeRefuses: refusesAllButABrowser}
	case callerSignInPerson:
		return callerKindFacts{auth: "sign-in", scopes: v2PersonScope, code: apicode.OAuthScopeRequired,
			message: "sign in yourself to review or undo a command run", lateGate: (*server).gateSignedRunGrant}
	case callerSignInApprove:
		return callerKindFacts{auth: "sign-in", scopes: v2SettlesScope, code: apicode.OAuthScopeRequired,
			message: "sign in yourself to review or undo a command run", lateGate: (*server).gateSignedRunGrant}
	case callerProvenSession:
		return callerKindFacts{auth: "any", code: apicode.ParentApproverRequired,
			message: "Only the child's parent architect can approve it. Use that session's proven credential.",
			lateRefuses: func(s *server, r *http.Request, actor model.Actor, _ bool) bool {
				_, session, err := s.callerSession(r)
				return err != nil || !session || !actor.Proven
			}}
	case callerPrivacyStore:
		return callerKindFacts{auth: "any", code: apicode.PrivacyStoreRequired, message: privacyStoreMessage,
			lateRefuses: func(s *server, r *http.Request, actor model.Actor, _ bool) bool {
				listed, named := s.privacyStoreOf(actor), r.PathValue(projectPrivacyStorePath)
				return listed == "" || (named != "" && named != listed)
			}}
	case callerReportSession:
		return callerKindFacts{auth: "bearer", code: apicode.RunReportForbidden, browserLate: true,
			message: reportSessionRefusal, lateGate: (*server).gateRunReport}
	case callerReportDaemon:
		return callerKindFacts{auth: "bearer", code: apicode.RunReportForbidden, browserLate: true, path: "key",
			message: reportDaemonRefusal, lateGate: (*server).gateRunReport}
	case callerFenceRaiser:
		return callerKindFacts{name: "callerFenceRaiser", auth: "any", code: apicode.FenceWriter, path: "key",
			refuse: (*server).refuseFenceRaiser, fenceRefuses: refusesFenceRaiser}
	}
	return callerKindFacts{}
}

func (facts callerKindFacts) lacks() string {
	refuses := facts.scopeRefuses != nil || facts.refuses != nil || facts.fenceRefuses != nil || facts.lateRefuses != nil || facts.lateGate != nil || facts.socketGate != nil
	switch {
	case facts.auth == "":
		return "states no auth, which the route indexes name"
	case refuses && facts.code.IsZero() && facts.refuse == nil:
		return "refuses a caller and states no code to refuse it with"
	case !facts.code.IsZero() && !refuses:
		return "states a code, " + facts.code.Name() + ", and no part of the caller gate that gives it (scopeRefuses, refuses, fenceRefuses, lateRefuses, lateGate, socketGate)"
	case !facts.code.IsZero() && facts.refuse == nil && facts.message == "":
		return "states a code, " + facts.code.Name() + ", and no message to write it with"
	case facts.browserLate && facts.lateRefuses == nil && facts.lateGate == nil:
		return "marks browserLate and states no late part to refuse a browser in"
	}
	return ""
}

func refusesAPersonsPod(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential != nil && actor.Credential.PersonPod
}

func refusesAPerson(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential.Holds(model.ScopePerson)
}

<<<<<<< 70c2b3fbc28a0034a84f8ffce0625b8e31b65d46
func refusesAllButABrowser(_ *server, _ *http.Request, _ model.Actor, human bool) bool {
	return !human
}

// String is the kind's name as this file declares it.
func (kind callerKind) String() string {
	if name := kind.facts().name; name != "" {
||||||| ce31f9b3036ef
// String is the kind's name as this file declares it.
func (kind callerKind) String() string {
	if name := kind.facts().name; name != "" {
=======
// Name is the kind's name as this file declares it, from the one list of the kinds' names, and
// whether the list names the kind: a kind past its end or in a gap of it has none.
func (kind CallerKind) Name() (string, bool) {
	names := [...]string{
		CallerUndeclared: "callerUndeclared", CallerNone: "callerNone", CallerSignedIn: "callerSignedIn",
		CallerBearer: "callerBearer", CallerBrowser: "callerBrowser", CallerPerson: "callerPerson",
		CallerPersonApprove: "callerPersonApprove", CallerOwnSession: "callerOwnSession",
		CallerLegionDaemon: "callerLegionDaemon", CallerRoleHolderDaemon: "callerRoleHolderDaemon",
		CallerResultsToken: "callerResultsToken", CallerAuthor: "callerAuthor", CallerFollower: "callerFollower",
		CallerProjectRepositoryReader: "callerProjectRepositoryReader", CallerAccessAccount: "callerAccessAccount",
		CallerServiceAlone: "callerServiceAlone", CallerSubscriptionRemover: "callerSubscriptionRemover",
		CallerUnscoped: "callerUnscoped", CallerProjectController: "callerProjectController",
		CallerIssueCreator: "callerIssueCreator", CallerStepWriter: "callerStepWriter",
		CallerProjectDaemon: "callerProjectDaemon", CallerPageOrBrokerToken: "callerPageOrBrokerToken",
		CallerExclusionRosterReader: "callerExclusionRosterReader", CallerThePerson: "callerThePerson",
		CallerPersonalCredential: "callerPersonalCredential", CallerAdmin: "callerAdmin",
		CallerAdminApprove: "callerAdminApprove", CallerSettings: "callerSettings",
		CallerSettingsOrController: "callerSettingsOrController", CallerBoxSession: "callerBoxSession",
		CallerSessionMoveConsumer: "callerSessionMoveConsumer", CallerBrowserSignIn: "callerBrowserSignIn",
		CallerProvenSession: "callerProvenSession", CallerPrivacyStore: "callerPrivacyStore",
		CallerSignInPerson: "callerSignInPerson", CallerSignInApprove: "callerSignInApprove",
		CallerReportSession: "callerReportSession", CallerReportDaemon: "callerReportDaemon",
	}
	if int(kind) < len(names) && names[kind] != "" {
		return names[kind], true
	}
	return "", false
}

// String is the kind's name, and a numbered name for a kind that Name does not name.
func (kind CallerKind) String() string {
	if name, declared := kind.Name(); declared {
>>>>>>> refs/t/15479
		return name
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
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

func callerRuleAuth(rule Caller) string {
	return callerKindFactsOf(rule.Kind).auth
}

func callerRuleScopes(rule Caller) Scopes {
	return callerKindFactsOf(rule.Kind).scopes
}

func callerRuleAlternative(rule Caller) ScopeRule {
	return callerKindFactsOf(rule.Kind).alternative
}

<<<<<<< 70c2b3fbc28a0034a84f8ffce0625b8e31b65d46
func (rule callerRule) raisesFence() bool {
	return rule.Kind.facts().fenceRefuses != nil
}

func (rule callerRule) refusalCode() apicode.Code {
	if rule.Kind == callerBearer {
||||||| ce31f9b3036ef
func (rule callerRule) refusalCode() apicode.Code {
	if rule.Kind == callerBearer {
=======
func callerRuleRefusalCode(rule Caller) apicode.Code {
	if rule.Kind == CallerBearer {
>>>>>>> refs/t/15479
		return rule.Refusal
	}
	return callerKindFactsOf(rule.Kind).code
}

func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule) {
		facts := callerKindFactsOf(rule.Kind)
		kind, declared := rule.Kind.Name()
		switch lack := facts.lacks(); {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case !declared:
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+", which is no kind route_callers.go declares")
		case lack != "":
			refused = append(refused, name+": its caller rule is "+kind+", whose kind "+lack)
		case rule.Kind == callerBearer:
			if _, known := bearerRefusalMessage(rule.Refusal); !known {
				refused = append(refused, name+": its caller rule is callerBearer and names no Refusal, or one no bearer route gives "+
					"(bearerRefusalMessage), the code the route answers a person at a browser with")
			}
		case !rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+kind+", whose refusal is its kind's ("+
				callerRuleRefusalCode(rule).Name()+"), and it names the Refusal "+rule.Refusal.Name()+": only a callerBearer rule names its own")
		case facts.record && rule.Record == "":
			refused = append(refused, name+": its caller rule is "+kind+" and names no Record, the record its refusal names")
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		refuse(name, route.Caller)
		facts, kind := callerKindFactsOf(route.Caller.Kind), route.Caller.Kind.String()
		switch oneSession := addressesOneSession(route); {
		case oneSession && !facts.ownSession && !facts.intoAnotherSession:
			refused = append(refused, name+": writes into the session its path names, and its caller rule is "+
				route.Caller.Kind.String()+", which holds no session: state callerOwnSession, or callerPerson for a person's write into another session")
		case facts.ownSession && !oneSession:
			refused = append(refused, name+": its caller rule is "+kind+", and it writes into no one session its path names, so the rule holds no session")
		}
		switch {
		case facts.socketGate != nil:
<<<<<<< 70c2b3fbc28a0034a84f8ffce0625b8e31b65d46
			refused = append(refused, name+": its caller rule is "+facts.name+", a socket's rule, whose gate no row of the table mounts")
		case facts.fenceRefuses != nil && route.Method == http.MethodGet:
			refused = append(refused, name+": its caller rule is "+facts.name+", whose gate stands where a write's fence check does, and it is a read")
||||||| ce31f9b3036ef
			refused = append(refused, name+": its caller rule is "+facts.name+", a socket's rule, whose gate no row of the table mounts")
=======
			refused = append(refused, name+": its caller rule is "+kind+", a socket's rule, whose gate no row of the table mounts")
>>>>>>> refs/t/15479
		case facts.path != "" && !PatternNames(route.Pattern, facts.path):
			refused = append(refused, name+": its caller rule is "+kind+", whose gate reads {"+facts.path+"}, and its path names none")
		case facts.noCredential && (route.Method != http.MethodGet || len(route.Authorities) > 0 || keyedMethod(route) || route.IDs != nil && resolves(*route.IDs)):
			refused = append(refused, name+": its caller rule is "+kind+", which admits no credential, and it writes, states an authority rule, "+
				"takes an idempotency key or resolves an id written short, each of which reads the caller")
		}
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller)
	}
	sort.Strings(refused)
	return refused
}

var socketMounts = []routeDecl{
	{Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}},
	{Method: http.MethodGet, Pattern: documentSocketPattern, Caller: callerRule{Kind: callerPageOrBrokerToken}},
}

func declaredSocket(pattern string) routeDecl {
	for _, socket := range socketMounts {
		if socket.Pattern == pattern {
			return socket
		}
	}
	panic("api: socketMounts declares no socket at " + pattern)
}

func (s *server) gateCallerScopes(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := callerKindFactsOf(route.Caller.Kind)
	if facts.noCredential {
		return next
	}
	scopes, alternative := facts.scopes, facts.alternative
	if facts.scopeRefuses != nil {
		next = s.refusingGate(route, facts.scopeRefuses, next)
	}
	admitted := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		actor, _, _ := admittedCallerOf(r)
		timed := authTimeOf(r.Context())
		timed.start()
		lacked := -1
		if !(alternative == controllerRule && provesControllerSession(actor)) {
			lacked = slices.IndexFunc(scopes, func(scope string) bool {
				return !actor.Credential.Holds(scope)
			})
		}
		timed.stop()
		if lacked >= 0 {
			refuseMissingScope(w, r, scopes[lacked], fmt.Sprintf(
				"this request's credential does not hold the %s scope, which this route requires", scopes[lacked]))
			return
		}
		next(w, r)
	})
	if route.Sight == sightProjectSettings {
		admitted = s.holdOpenViewer("limited members cannot change project settings", admitted)
	}
	return func(w http.ResponseWriter, r *http.Request) {
		timed := authTimeOf(r.Context())
		timed.start()
		actor, human, err := s.optionalActor(r)
		timed.stop()
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		caller := resolvedCaller{actor: actor, human: human}
		admitted(w, admitCaller(r, caller))
	}
}

func (s *server) gateCallerRule(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	facts := callerKindFactsOf(rule.Kind)
	if facts.ownSession {
		if !addressesOneSession(route) {
			return next
		}
		method, pattern, sessionPath := route.Method, route.Pattern, route.SessionPath
		return func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := s.admittedCaller(w, r); !ok {
				return
			}
			if s.refusesSessionOtherThanProved(w, r, method, pattern, r.PathValue(sessionPath)) {
				return
			}
			next(w, r)
		}
	}
	if facts.refuses == nil {
		return next
	}
	return s.refusingGate(route, facts.refuses, next)
}

func (s *server) refusingGate(route apiRoute, refuses func(s *server, r *http.Request, actor model.Actor, human bool) bool, next http.HandlerFunc) http.HandlerFunc {
	rule, cacheControl := route.Caller, route.CacheControl
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if refuses(s, r, actor, human) {
			if cacheControl != "" {
				w.Header().Set("Cache-Control", cacheControl)
			}
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

var errNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

type admittedCallerKey struct{}

func admittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	return admittedCallerIn(r.Context())
}

func admitCaller(r *http.Request, caller resolvedCaller) *http.Request {
	ctx := r.Context()
	if _, decided := ctx.Value(resolvedCallerKey{}).(resolvedCaller); !decided {
		ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
	}
	return r.WithContext(context.WithValue(ctx, admittedCallerKey{}, caller))
}

func admittedCallerIn(ctx context.Context) (actor model.Actor, human, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(resolvedCaller)
	return caller.actor, caller.human, ok
}

func (s *server) admittedCaller(w http.ResponseWriter, r *http.Request) (actor model.Actor, human, ok bool) {
	actor, human, ok = admittedCallerOf(r)
	if !ok {
		s.writeHandlerError(w, r, errNoAdmittedCaller)
	}
	return actor, human, ok
}

func (s *server) admittedCredential(w http.ResponseWriter, r *http.Request) (*model.Credential, bool) {
	caller, _, ok := s.admittedCaller(w, r)
	switch {
	case !ok:
		return nil, false
	case caller.Credential == nil:
		return scopelessCredential, true
	}
	return caller.Credential, true
}

func (s *server) refuseCaller(w http.ResponseWriter, r *http.Request, rule callerRule) {
	facts := callerKindFactsOf(rule.Kind)
	if facts.refuse != nil {
		facts.refuse(s, w, r, rule)
		return
	}
	writeError(w, r, callerRuleRefusalCode(rule), facts.message)
}

func refuseBearer(_ *server, w http.ResponseWriter, r *http.Request, rule callerRule) {
	message, _ := bearerRefusalMessage(rule.Refusal)
	writeError(w, r, rule.Refusal, message)
}

func refuseRemovalOfAnotherSession(_ *server, w http.ResponseWriter, r *http.Request, rule callerRule) {
	refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
		"a session may remove only its own subscription; removing session %s's needs the %s scope",
		r.PathValue(callerKindFactsOf(rule.Kind).path), model.ScopePerson))
}

func bearerRefusalMessage(refusal apicode.Code) (message string, known bool) {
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

func (s *server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule callerRule) {
	key := r.PathValue(callerKindFactsOf(rule.Kind).path)
	daemon := legionDaemonSessionOf(key)
	switch rule.Kind {
	case callerRoleHolderDaemon:
		writeError(w, r, callerRuleRefusalCode(rule), fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, legionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	case callerStepWriter:
		writeError(w, r, callerRuleRefusalCode(rule), fmt.Sprintf(
			"only %s; or, for a run of role %s alone, the issue's assignee, on a credential that holds the %s scope",
			issueDaemonText(rule.Record, key), workflowstore.RoleAcceptance, model.ScopePerson))
	default:
		writeError(w, r, callerRuleRefusalCode(rule), "only "+issueDaemonText(rule.Record, key))
	}
}

func (s *server) socketGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	socket := declaredSocket(pattern)
	if gate := callerKindFactsOf(socket.Caller.Kind).socketGate; gate != nil {
		return gate(s, next)
	}
	route := apiRoute{routeRow: routeRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}
	return s.gateCallerScopes(route, s.gateCallerRule(route, next))
}
