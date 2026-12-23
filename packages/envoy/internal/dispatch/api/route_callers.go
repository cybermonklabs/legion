package api

// route_callers.go is who may call each route: the caller rule every row of the route table and
// each socket beside it declares (routeDecl.Caller, routeRow.Caller, socketMounts), and the
// router's enforcement of the rule. register refuses a table in which a route or a socket states no
// rule (callerRuleRefusals), and holds every request to its route's rule before the route's handler
// runs, outside every layer that reads the request's query, body or path ids: the scope part, which
// resolves the caller and holds it to the scopes the rule implies (gateCallerScopes), then on a
// write the login and sign-in checks (refuseChangedLogin, writeNeedsASignedInPerson), then the rest
// of the early part, which reads the caller's credential alone (gateCallerRule, and each socket's
// gate, socketGate); and the late part, of the rules whose refusal waits for the body, for the
// sight gate or for the project check, each as its kind states it in callerKind.facts
// (gateCallerRuleLate), with the controller gate behind the project check for a kind that states
// an alternative to its scopes (gateControllerRule). A handler still builds the actor it records
// (actingPerson, requireActor, bearerSessionActor, subscriptionRemover), and still makes each check
// that reads a value of the request or a row it loaded: a scope that one value needs (an authority rule of
// gateV2Authorities, refuseP0WithoutScope), the project an issue create or a going request names
// in its body, an ask's kind, a delivery attempt's session, a controller binding's null session.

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

// callerKind is the kind of caller a route admits. Its zero value, callerUndeclared, is a route
// that states no rule, which register refuses to mount (callerRuleRefusals).
type callerKind uint8

const (
	// callerUndeclared is the zero value: the route states no rule.
	callerUndeclared callerKind = iota
	// callerNone admits a request with no credential.
	callerNone
	// callerSignedIn admits a browser sign-in or a bearer token.
	callerSignedIn
	// callerBearer admits a bearer token only, refusing a person at a browser with the code its
	// route names (callerRule.Refusal).
	callerBearer
	// callerBrowser admits a person at a browser: a sign-in cookie or an Identity-Aware Proxy
	// assertion. A row of the table that states it refuses every other credential 403
	// BROWSER_SIGN_IN_REQUIRED (gateCallerRule).
	callerBrowser
	// callerPerson admits a credential that holds the scope person.
	callerPerson
	// callerPersonApprove admits a credential that holds the scopes person and approve.
	callerPersonApprove
	// callerOwnSession admits the caller's own session: a credential that proved a session is held
	// to the session the path names (refusesSessionOtherThanProved), and to the actor its body
	// names once the body is read (gateCallerRuleLate). A /api/v2 body's sessions are
	// gateV2Authorities' (sessionAddressing).
	callerOwnSession
	// callerLegionDaemon admits the Legion daemon, as isIssueDaemon decides it, to write the record
	// its rule names (callerRule.Record): a step's rating and experiment, an issue's plans and its
	// attestations.
	callerLegionDaemon
	// callerRoleHolderDaemon admits the daemon callerLegionDaemon admits to publish the sessions that
	// hold an issue's roles; it differs from that rule in its code and in the refusal's message,
	// which names the publication rather than a record (refuseNotTheDaemon).
	callerRoleHolderDaemon
	// callerResultsToken admits a CI job's results token: a credential the secrets broker minted
	// for one GitHub Actions run (model.Credential.ResultsOnly), which names that run
	// (model.Credential.CI). It is the rule of the route the job writes the result of a check of
	// the spec files with (recordSpecCheckResult).
	callerResultsToken
	// callerAuthor admits a credential that names an author: a session, a person or a workload,
	// as graphstore.ProvesAuthor decides it. Every author-private read of the graph asks that
	// rule too, so a credential it refuses, the deployment's shared token, is the credential
	// those reads call nobody: what it wrote would be nobody's to read. It is the rule of a going
	// request, whose run is read back by its author alone (createGoingRequestFrom).
	callerAuthor
	// callerFollower is the rule of an ask's followers and a comment thread's: it admits a person,
	// at a browser or on a credential that holds person, for any session, and every other
	// credential for the session its path names alone, refusing the rest 403 FOLLOWER_FORBIDDEN
	// (gateCallerRuleLate). Its routes write an ask's or a thread's followers, not the rows of one
	// session, so it is no callerOwnSession rule.
	callerFollower
	// callerProjectRepositoryReader admits a verified service-account token that acts for no
	// person and whose subject and issuer an entry of Deps.ProjectRepositoryReaders
	// (DISPATCH_PROJECT_REPOSITORY_READERS) names (listsServiceAccount), refusing every other
	// credential 403 PROJECT_REPOSITORY_READER_REQUIRED. It is the rule of the read of a project's
	// repositories, which the secrets broker makes with its own workload's token.
	callerProjectRepositoryReader
	// callerAccessAccount admits a verified service-account token that acts for no person and whose
	// subject and issuer an entry of Deps.AccessAccounts (DISPATCH_ACCESS_ACCOUNTS) names
	// (listsServiceAccount), refusing every other credential 403 ACCESS_ACCOUNT_REQUIRED in the
	// late part, once the query decoder and the sight gate have answered, as the answers' handler
	// refused it (lateRefuses). It is the rule of the two access answers the secrets broker reads with its
	// own account's token (access_answer.go), which name a private project's owner and any person's
	// member kind.
	callerAccessAccount
	// callerServiceAlone admits the two credentials that name a service, no person and no project
	// (provesServiceAlone): a verified service-account token, and the broker token of an account
	// entry that names no person and no project. It refuses every other credential 403
	// SERVICE_CALLER_REQUIRED. It is the rule of the read of the covered repositories, which hold
	// the repositories of private projects.
	callerServiceAlone
	// callerSubscriptionRemover is the rule of the removal of a session's subscription to an issue
	// or a document: it admits a person, at a browser or on a credential that holds person, for any
	// session, and every other credential for the session its path names alone, refusing the rest
	// 403 OAUTH_SCOPE_REQUIRED naming the person scope (gateCallerRuleLate). Its routes write an
	// issue's or a document's subscribers, not the rows of one session, so it is no
	// callerOwnSession rule.
	callerSubscriptionRemover
	// callerUnscoped admits every caller that resolves but a credential that names one project
	// (callerProject), which it refuses 403 PROJECT_SCOPE. It is the rule of the read of every
	// project's Legion admission blocks, which no credential held to one project reads.
	callerUnscoped
	// callerProjectController is the rule of the write of a project's Legion controller: it admits
	// the project's own Legion daemon on its broker token (issueWriter.provesProjectDaemon) and a
	// credential that holds person, and refuses every other writer 403 ROLE_HOLDER_FORBIDDEN, in
	// the late part alone, once the sight gate and the project check have answered and the writer
	// the body names is built, whose refusal (400 ACTOR_KIND) comes first (gateProjectController).
	// A clear takes away the controller's P0 writes until the daemon publishes again, so only the
	// daemon, which revokes its own publication, and a person may make one.
	callerProjectController
	// callerIssueCreator is the rule of an issue's create. With Deps.IssueCreateScope
	// (DISPATCH_ISSUE_CREATE_SCOPE) off it admits every caller callerSignedIn admits; with it on, a
	// credential that holds person or issue-create alone, refusing every other 403
	// ISSUE_CREATE_SCOPE_REQUIRED under the challenge of the issue-create scope (gateCallerRule).
	// The create still holds a credential that holds issue-create and not person, and names one
	// project, to that project, a value of its body (refuseIssueCreateWithoutScope).
	callerIssueCreator
	// callerStepWriter is the rule of the step write and the commits write: it admits the daemon
	// callerLegionDaemon admits, and a credential that holds person, whose write the transaction
	// holds to an acceptance the issue's assignee makes (stepWriter, refuseAllButTheAssignee). It
	// refuses every other writer 403 STEP_WRITER in the late part alone, once the body names its
	// writer (gateDaemonWriter), with words that name both writers (refuseNotTheDaemon).
	callerStepWriter
	// callerProjectDaemon admits the Legion daemon of the project its path names on that daemon's
	// own broker token alone: a credential that holds no person, proves the session
	// legion-daemon:<key>, names the project key and holds legion-status. Its late part answers the
	// refusal of the writer first (400 ACTOR_KIND for a credential that proves no session), then
	// refuses a credential that names another project as a key of no project is refused, and every
	// other writer 403 ROLE_HOLDER_FORBIDDEN (gateProjectDaemon). It is the rule of a project's
	// Legion outage, which that daemon writes from its own outbox.
	callerProjectDaemon
	// callerSignInOrBrokerToken admits a person at a browser, by the deployment's sign-in, or a
	// token the secrets broker issued, presented under DPoP. It is the document socket's rule, and
	// its gate is that socket's credential rule (refuseDocumentSocketCredential), which a socket
	// alone mounts (socketGate): a broker token the limited-token gate refuses is answered as on
	// GET /ws/live, any other bearer 401 DOC_SOCKET_CREDENTIAL_REFUSED, and a request with no
	// credential as every route answers one.
	callerSignInOrBrokerToken
	// callerExclusionRosterReader admits the read-only broker service that
	// Deps.ExclusionRosterReaders names for the project its path names, on that service's own token
	// (readsExclusionRoster), and refuses every other caller 403 SERVICE_CALLER_REQUIRED in the
	// late part, once the sight gate has answered (lateRefuses). It is the rule of the read of a
	// project's exclusion roster, which holds its members' addresses.
	callerExclusionRosterReader
	// callerThePerson admits the person themself: a credential that holds person and is no
	// person's pod's token (model.Credential.IsPerson), whose agent holds the scope and acts for its
	// person without being that person. It refuses a pod's token 403 PERSON_POD_TOKEN in the early
	// part, before the body and the key are read, and every credential without person as
	// callerPerson does. It is the rule of the /api/v1 routes that make a person's own decision of an
	// ask: its answer, its decline and handing it to another person. The /api/v2 routes that make
	// those decisions take them from a value of the body, so their handlers refuse the pod's token
	// (refusePersonPodDecision), with the same words (personPodDecisionRefusal).
	callerThePerson
	// callerPersonalCredential admits a person on a credential a command-bar run's grant names
	// (goingGrantOf): their own sign-in, under a deployment sign-in a grant names, or a personal
	// token of theirs, holding person; never a broker-issued token or the command bar's own run. It
	// refuses every other credential 403 RUN_NEEDS_PERSON_CREDENTIAL, and a credential a grant names
	// that holds no person 403 OAUTH_SCOPE_REQUIRED under the person scope's challenge, in the late
	// part, once the project check has answered, and hands the grant it built to the handler
	// (gateRunGrant). It is the rule of a command-bar run's create.
	callerPersonalCredential
	// callerAdmin admits an administrator of the deployment (Deps.Admins) who is a full member, on
	// their own sign-in (adminReaches with no project), whose credential holds person. It refuses
	// every other credential that holds person 403 ADMIN_REQUIRED in the late part, once the sight
	// gate has read the caller's viewer, reading no body (refusesAllButAnAdmin), and every
	// credential without person as callerPerson does. It is the rule of the read of the
	// deployment's members.
	callerAdmin
	// callerAdminApprove is callerAdmin on a route that needs the scopes person and approve: the
	// change of a person's member kind.
	callerAdminApprove
	// callerSettings admits a credential that holds the scope settings, which every write of a
	// setting needs: a person's browser holds it, and a credential the deployment configured holds
	// none.
	callerSettings
	// callerSettingsOrController admits what callerSettings admits and the registered Legion
	// controller of the project the route writes, on a broker credential that proves the
	// controller's session, for its own project alone (callerKindFacts.alternative): the scope
	// part passes a credential that proves a session without the scope, and the controller gate,
	// once the project check has named the project, admits that project's controller and refuses
	// every other credential that lacks the scope 403 OAUTH_SCOPE_REQUIRED (gateControllerRule). A
	// controller replaced or cleared before the write commits is refused the same way and nothing
	// is written (recheckAdmittedController).
	callerSettingsOrController
	// callerBoxSession admits a session's own box sign-in token (provesBoxSession): a credential
	// that proves the session it names, minted on a box for that session's person, holding person,
	// neither delegated nor a person's pod's token. It refuses every other credential 403 NOT_AUTHOR
	// in the late part (lateRefuses). It is the rule of the reservation of a session's move.
	callerBoxSession
	// callerSessionMoveConsumer admits a verified service-account token that acts for no person and
	// whose subject and issuer an entry of Deps.SessionMoveConsumers (DISPATCH_SESSION_MOVE_CONSUMERS)
	// names (listsServiceAccount), refusing every other credential 403 SESSION_MOVE_CONSUMER_REQUIRED
	// in the late part, once the sight gate has answered (lateRefuses). It is the rule of the
	// assignment and the consumption of a session's move.
	callerSessionMoveConsumer
)

// callerKindFacts is everything this file states of one kind of caller rule, kept in one table
// (callerKind.facts) so a kind added later is named, rendered, coded and gated in one place or not
// at all: register refuses a rule of a kind the table does not hold or holds in part, and a route
// whose path or class is not the one its kind's facts need (callerRuleRefusals). Each part of the
// caller gate is mounted where the kind states it: the early part (gateCallerRule) where refuses
// is set, the late part (gateCallerRuleLate) where lateRefuses or lateGate is, the controller gate
// (gateControllerRule) where alternative is, and a socket's whole gate where socketGate is.
type callerKindFacts struct {
	// name is the kind's name as this file declares it (String).
	name string
	// auth is who may call a route of the kind as the route indexes and the OpenAPI documents name
	// it (callerRule.auth).
	auth string
	// scopes is the OAuth scopes every request to a route of the kind needs, which the scope part
	// of the gate holds it to (callerRule.scopes).
	scopes routeScopeSet
	// alternative is the rule that admits a caller in place of scopes, which the OpenAPI documents
	// name (x-oauth-alternative) and the route indexes do not: controllerRule, for which the scope
	// part passes a credential that proves a session and the controller gate decides it, mounted
	// just inside the project check, since it reads the project the route writes
	// (gateControllerRule).
	alternative scopeRule
	// noCredential marks the kind that admits a request with no credential: no part of the gate is
	// mounted on its routes, so nothing behind reads a caller the gate admitted.
	noCredential bool
	// code is the kind's own refusal (refusalCode): zero for a kind that has none, and for
	// callerBearer, whose routes each name theirs (callerRule.Refusal).
	code apicode.Code
	// message is the refusal's message, for a kind refuse writes no message of its own for.
	message string
	// refuse writes the refusal of a kind whose answer reads a value of the route or of the
	// request, or carries a challenge: callerBearer's code, the issue and its daemon, the session of
	// a removal, the write a controller's body asks for, the issue-create scope's challenge.
	refuse func(s *server, w http.ResponseWriter, r *http.Request, rule callerRule)
	// refuses is the early part's test of the caller the scope part admitted, true for one the
	// kind refuses there.
	refuses func(s *server, r *http.Request, actor model.Actor, human bool) bool
	// lateRefuses is the late part's test of that caller, for a kind whose late part reads nothing
	// but the caller and the route's path, mounted as refuses is (refusingGate).
	lateRefuses func(s *server, r *http.Request, actor model.Actor, human bool) bool
	// lateGate is the late part's gate of a route of the kind, for a kind whose late part reads the
	// request's body or the project the path names. It hands next the writer it was given and sets
	// no header on a request it passes on, since the late part sets the route's Cache-Control
	// around it for its refusals and takes it off for next (gateCallerRuleLate).
	lateGate func(s *server, route apiRoute, next http.HandlerFunc) http.HandlerFunc
	// socketGate is the whole gate of a socket of the kind, for a kind only a socket states: register
	// refuses a row of the table that states it, since no part of a row's chain mounts it.
	socketGate func(s *server, next http.HandlerFunc) http.HandlerFunc
	// browserLate marks the kind that admits no person at a browser and refuses one in its late
	// part, not its early one: the sight gate of a sightPath row passes such a caller on unread
	// (holdToSightClass), so the rule's refusal answers it whatever row the path names.
	browserLate bool
	// ownSession marks the kind that holds a write to the caller's own session: in the early part
	// to the session its route's path names (refusesSessionOtherThanProved), on a route that writes
	// into one (addressesOneSession), as every route of the kind must; and in the late part to the
	// writer named by a body the decoder does not read (gateUploadActor).
	ownSession bool
	// intoAnotherSession marks the kinds whose routes may write into the rows of the one session
	// their path names whatever session the credential proved: a person's own writes.
	intoAnotherSession bool
	// path is the path value the kind's gate reads, which every route of the kind names: an
	// issue's or a project's key, or the session a follower or a removal names; "" for none.
	path string
	// record marks the kind whose refusal names the record its rule states (callerRule.Record).
	record bool
}

// facts is what this file states of kind: the zero facts, whose name is empty, for a kind it does
// not declare.
func (kind callerKind) facts() callerKindFacts {
	switch kind {
	case callerUndeclared:
		return callerKindFacts{name: "callerUndeclared"}
	case callerNone:
		return callerKindFacts{name: "callerNone", auth: "public", noCredential: true}
	case callerSignedIn:
		return callerKindFacts{name: "callerSignedIn", auth: "any"}
	case callerBearer:
		return callerKindFacts{name: "callerBearer", auth: "bearer", refuse: refuseBearer,
			refuses: func(_ *server, _ *http.Request, _ model.Actor, human bool) bool { return human }}
	case callerBrowser:
		// The words are the GitHub-account routes', the rows that state the rule.
		return callerKindFacts{name: "callerBrowser", auth: "any", code: apicode.BrowserSignInRequired,
			message: "a GitHub account is linked to a person's verified browser sign-in, and this request's credential is no verified browser sign-in",
			refuses: func(_ *server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case callerPerson:
		return callerKindFacts{name: "callerPerson", auth: "any", scopes: v2PersonScope, intoAnotherSession: true}
	case callerPersonApprove:
		return callerKindFacts{name: "callerPersonApprove", auth: "any", scopes: v2SettlesScope, intoAnotherSession: true}
	case callerOwnSession:
		return callerKindFacts{name: "callerOwnSession", auth: "any", ownSession: true}
	case callerLegionDaemon:
		return callerKindFacts{name: "callerLegionDaemon", auth: "any", code: apicode.StepWriter, path: "key", record: true,
			refuse: (*server).refuseNotTheDaemon, refuses: refusesAPerson, lateGate: (*server).gateDaemonWriter}
	case callerRoleHolderDaemon:
		return callerKindFacts{name: "callerRoleHolderDaemon", auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			refuse: (*server).refuseNotTheDaemon, refuses: refusesAPerson, lateGate: (*server).gateDaemonWriter}
	case callerResultsToken:
		return callerKindFacts{name: "callerResultsToken", auth: "any", code: apicode.ResultsScopeRequired,
			message: "only a CI job's results token writes the result of a spec check, and this request's credential is not one",
			lateRefuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesResultsToken(actor.Credential)
			}}
	case callerAuthor:
		return callerKindFacts{name: "callerAuthor", auth: "any", code: apicode.GoingAskerNamesNobody,
			message: "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !graphstore.ProvesAuthor(actor.Recorded())
			}}
	case callerFollower:
		return callerKindFacts{name: "callerFollower", auth: "any", code: apicode.FollowerForbidden, path: "session_id",
			message:  "a session may follow or unfollow only itself; acting for another session needs the person scope",
			lateGate: (*server).gatePathSession}
	case callerAccessAccount:
		return callerKindFacts{name: "callerAccessAccount", auth: "bearer", code: apicode.AccessAccountRequired, browserLate: true,
			message: "only a verified service-account token that DISPATCH_ACCESS_ACCOUNTS names reads the access answers",
			lateRefuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.AccessAccounts)
			}}
	case callerProjectRepositoryReader:
		return callerKindFacts{name: "callerProjectRepositoryReader", auth: "any", code: apicode.ProjectRepositoryReaderRequired,
			message: "only a verified service-account token whose subject and issuer an entry of DISPATCH_PROJECT_REPOSITORY_READERS names reads a project's repositories",
			refuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.ProjectRepositoryReaders)
			}}
	case callerServiceAlone:
		return callerKindFacts{name: "callerServiceAlone", auth: "any", code: apicode.ServiceCallerRequired,
			message: "only a verified service-account token, or the broker token of an account entry that names no person and no project, reads the covered repositories",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool { return !provesServiceAlone(actor) }}
	case callerSubscriptionRemover:
		return callerKindFacts{name: "callerSubscriptionRemover", auth: "any", code: apicode.OAuthScopeRequired, path: "session_id",
			refuse: refuseRemovalOfAnotherSession, lateGate: (*server).gatePathSession}
	case callerUnscoped:
		return callerKindFacts{name: "callerUnscoped", auth: "any", code: apicode.ProjectScope,
			message: "a project-scoped credential cannot list Legion admission blocks",
			refuses: func(s *server, r *http.Request, _ model.Actor, _ bool) bool {
				_, scoped, err := s.callerProject(r)
				return err != nil || scoped
			}}
	case callerProjectController:
		return callerKindFacts{name: "callerProjectController", auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			refuse: refuseControllerWriter, lateGate: (*server).gateProjectController}
	case callerIssueCreator:
		return callerKindFacts{name: "callerIssueCreator", auth: "any", code: apicode.IssueCreateScopeRequired,
			refuse: refuseIssueCreateWithNeitherScope, refuses: refusesIssueCreator}
	case callerStepWriter:
		return callerKindFacts{name: "callerStepWriter", auth: "any", code: apicode.StepWriter, path: "key", record: true,
			refuse: (*server).refuseNotTheDaemon, lateGate: (*server).gateDaemonWriter}
	case callerProjectDaemon:
		return callerKindFacts{name: "callerProjectDaemon", auth: "any", code: apicode.RoleHolderForbidden, path: "key",
			message:  "only this project's Legion daemon, on its own broker token that holds legion-status, makes this write",
			lateGate: (*server).gateProjectDaemon}
	case callerSignInOrBrokerToken:
		return callerKindFacts{name: "callerSignInOrBrokerToken", auth: "any", code: apicode.DocSocketCredentialRefused,
			message: docSocketCredentialRefusal, socketGate: (*server).refuseDocumentSocketCredential}
	case callerThePerson:
		return callerKindFacts{name: "callerThePerson", auth: "any", scopes: v2PersonScope, intoAnotherSession: true, code: apicode.PersonPodToken,
			message: personPodDecisionRefusal("this route makes the person's own decision"),
			refuses: refusesAPersonsPod}
	case callerPersonalCredential:
		return callerKindFacts{name: "callerPersonalCredential", auth: "any", code: apicode.RunNeedsPersonCredential,
			message: "start a run with your own sign-in or personal agent token", lateGate: (*server).gateRunGrant}
	case callerAdmin:
		return callerKindFacts{name: "callerAdmin", auth: "any", scopes: v2PersonScope, code: apicode.AdminRequired,
			message: adminRequiredText, lateRefuses: refusesAllButAnAdmin}
	case callerAdminApprove:
		return callerKindFacts{name: "callerAdminApprove", auth: "any", scopes: v2SettlesScope, code: apicode.AdminRequired,
			message: adminRequiredText, lateRefuses: refusesAllButAnAdmin}
	case callerSettings:
		return callerKindFacts{name: "callerSettings", auth: "any", scopes: settingsScope}
	case callerSettingsOrController:
		return callerKindFacts{name: "callerSettingsOrController", auth: "any", scopes: settingsScope, alternative: controllerRule}
	case callerExclusionRosterReader:
		return callerKindFacts{name: "callerExclusionRosterReader", auth: "any", code: apicode.ServiceCallerRequired, path: exclusionRosterPath,
			message: "only the read-only broker service configured for this project reads its exclusion roster",
			lateRefuses: func(s *server, r *http.Request, actor model.Actor, _ bool) bool {
				return !readsExclusionRoster(actor, s.deps.ExclusionRosterReaders[r.PathValue(exclusionRosterPath)])
			}}
	case callerBoxSession:
		return callerKindFacts{name: "callerBoxSession", auth: "any", code: apicode.NotAuthor,
			message: "only a session's own box sign-in token may reserve the move of its id",
			lateRefuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !provesBoxSession(actor)
			}}
	case callerSessionMoveConsumer:
		return callerKindFacts{name: "callerSessionMoveConsumer", auth: "any", code: apicode.SessionMoveConsumerRequired,
			message: "only a verified service-account token listed in DISPATCH_SESSION_MOVE_CONSUMERS can record or read a session move assignment",
			lateRefuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !listsServiceAccount(actor, s.deps.SessionMoveConsumers)
			}}
	}
	return callerKindFacts{}
}

// lacks is what facts, the facts of a kind this file declares, leave unstated that the router
// needs: the auth the route indexes name; a code, or a writer of the refusal, for a kind a part of
// whose gate refuses a caller; a part of the gate that gives a code the kind states; the message
// that code is written with; and the late part a kind that refuses a browser late
// (browserLate) refuses it in. It is "" for facts that state each.
func (facts callerKindFacts) lacks() string {
	refuses := facts.refuses != nil || facts.lateRefuses != nil || facts.lateGate != nil || facts.socketGate != nil
	switch {
	case facts.auth == "":
		return "states no auth, which the route indexes name"
	case refuses && facts.code.IsZero() && facts.refuse == nil:
		return "refuses a caller and states no code to refuse it with"
	case !facts.code.IsZero() && !refuses:
		return "states a code, " + facts.code.Name() + ", and no part of the caller gate that gives it (refuses, lateRefuses, lateGate, socketGate)"
	case !facts.code.IsZero() && facts.refuse == nil && facts.message == "":
		return "states a code, " + facts.code.Name() + ", and no message to write it with"
	case facts.browserLate && facts.lateRefuses == nil && facts.lateGate == nil:
		return "marks browserLate and states no late part to refuse a browser in"
	}
	return ""
}

// refusesAPersonsPod is callerThePerson's early test of the caller its scope part admitted, which
// holds person: a person's pod's token, so the rule admits a credential that is the person
// (model.Credential.IsPerson) alone.
func refusesAPersonsPod(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential != nil && actor.Credential.PersonPod
}

// refusesAPerson is the early test of the two Legion daemon rules: a credential that holds person,
// which writes no issue's records as its daemon (isIssueDaemon), whatever session its body names.
func refusesAPerson(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
	return actor.Credential.Holds(model.ScopePerson)
}

// String is the kind's name as this file declares it.
func (kind callerKind) String() string {
	if name := kind.facts().name; name != "" {
		return name
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

// callerRule is who may call a route: the kind of caller it admits, and what the kind leaves to
// the route.
type callerRule struct {
	Kind callerKind
	// Refusal is the code a callerBearer route answers a person at a browser with, since each
	// bearer route names its own (bearerRefusalMessage). Every other kind's code is its kind's
	// (refusalCode), and register refuses a rule of another kind that names one.
	Refusal apicode.Code
	// Record is the record a callerLegionDaemon or callerStepWriter route writes, as its refusal of
	// a writer that is no daemon of the issue names it: "a step record", "a plan"
	// (refuseNotTheDaemon).
	Record string
}

// auth is who may call the route as the route indexes (GET /api/v1, GET /api/v2) and the OpenAPI
// documents' x-auth name it, as its kind states it in callerKind.facts (callerKindFacts.auth).
func (rule callerRule) auth() string {
	return rule.Kind.facts().auth
}

// scopes is the OAuth scopes every request to the route needs of the credential that calls it, as
// its kind states them in callerKind.facts (callerKindFacts.scopes). The scope part of the caller
// gate enforces them (gateCallerScopes), and GET /api/v1, GET /api/v2, the OpenAPI documents and
// `envoy-dispatch routes` list them. callerSubscriptionRemover names the person scope in its
// refusal and needs it of no request: a session removes its own subscription without it.
//
// The scoped kinds imply `person`, `person` and `approve`, or `settings`, as callerKind.facts
// states. The settings kinds need no person scope; callerSettingsOrController also admits the
// project's registered controller through gateControllerRule. A person's browser holds those
// three scopes, `p0` and `issue-create`. No kind implies `p0` or `issue-create`: callerIssueCreator
// checks the latter itself (refusesIssueCreator). A write that makes work P0 checks `p0`, since a
// route declares no request's priority. Such a write names 0 on an issue whose own priority is
// not 0 (refuseP0WithoutScope or decidePatchP0), moves an issue under another parent or clears its
// own priority so that it, or an issue under it that takes its priority from it, goes to P0
// (decidePatchP0), or files a new issue with no priority under a parent that reads P0 from a
// session that is not that parent's architect (refuseNewChildP0WithoutScope). Their personal tokens
// hold the set each token's row names. A broker-issued token that acts for its person holds
// `person` alone (brokerTokenActor), except three: an approve-only token, which holds `person` and
// `approve` and may call the routes of the approve list and caller-introspection routes; a
// confirmed box sign-in's token, which holds `person` and `approve` (brokerSignInApproveScopes) and
// is refused 403 BROWSER_SIGN_IN_REQUIRED on the routes that create or approve a credential
// (CreatesCredential, refuseLimitedToken); and a Dispatch sign-in's token, which holds the ones of
// `person`, `p0`, `settings` and `issue-create` its person approved; beside it, only the broker
// token of a pod BROKER_EXCHANGE_ISSUE_CREATE_PODS names holds `issue-create`, and alone
// (issueCreateScopes), and no other broker-issued token holds `p0` or `settings`. The shared
// token, a pod's service-account token, a project-scoped session's token and a broker-issued
// token that names a service and no person hold none of them.
//
// The scope `read` a read-only token holds is never one of these: a scope here is one the caller
// must hold, and no person holds that one. The limited-token gate (refuseLimitedToken) admits a
// read-only credential on the GET routes classed as reads (Read) and on caller-introspection
// routes. The scope `results` is never one of these either: the same gate admits a results token
// on routes that state ResultsScope or CallerIntrospection.
//
// A route that takes an id written short needs no scope of its own for it: the prefix layer
// (resolveIDPrefixes, ID) runs inside the caller gate, so a credential that holds none of the
// route's scopes is refused before any id is read, and the one check a request meets ahead of the
// route's scopes is whether a limited token may call the route at all (refuseLimitedToken). The
// layer only rewrites the path value, so a short id reaches exactly the scopes the whole id
// reaches.
func (rule callerRule) scopes() routeScopeSet {
	return rule.Kind.facts().scopes
}

// alternative is the rule that admits a caller in place of the rule's scopes
// (callerKindFacts.alternative), noScopeRule for a kind that states none.
func (rule callerRule) alternative() scopeRule {
	return rule.Kind.facts().alternative
}

// refusalCode is the code the rule answers a caller of a kind it refuses with (refuseCaller):
// the code a callerBearer route names (Refusal), and otherwise its kind's (callerKindFacts.code).
// It is the zero code for a kind that has none of its own: callerNone, which refuses nobody;
// callerSignedIn, which refuses only a caller that resolves to nobody, as every rule does;
// callerPerson, callerPersonApprove and callerSettings, whose refusal is the scope part's
// (scopes); callerSettingsOrController, whose refusal is the scope part's or, for a credential
// that proves a session, the controller gate's (gateControllerRule); and callerOwnSession,
// whose refusal of another session is 403 SESSION_SCOPE
// (refusesSessionOtherThanProved). callerSignInOrBrokerToken's is the one its socket's credential
// rule answers a bearer with, beside the API's own answers it gives too
// (refuseDocumentSocketCredential). callerIssueCreator's is its own with Deps.IssueCreateScope off
// too, where it refuses nobody.
func (rule callerRule) refusalCode() apicode.Code {
	if rule.Kind == callerBearer {
		return rule.Refusal
	}
	return rule.Kind.facts().code
}

// callerRuleRefusals names, sorted, each route of the table and each socket of sockets whose
// caller rule register cannot mount, by the facts its kind states (callerKind.facts): one that
// states no rule (callerUndeclared), one of a kind this file does not declare, and one of a kind
// whose facts are not whole (callerKindFacts.lacks); a callerBearer rule that names no Refusal, or
// one no bearer route gives (bearerRefusalMessage), and a rule of any other kind that names one,
// since its kind fixes its code (refusalCode); and a rule of a kind whose refusal names the
// route's record (callerKindFacts.record) that names no Record. Of a route of the table it also
// names one whose path does not name the value its kind's gate reads (callerKindFacts.path); a
// write into the rows of the one session its path names (addressesOneSession) whose kind neither
// holds that session to the one the credential proved (callerKindFacts.ownSession: callerOwnSession)
// nor writes as a person into another session (callerKindFacts.intoAnotherSession: callerPerson,
// callerPersonApprove and callerThePerson); a rule of the first kind on a route that writes into
// no one session its path names, which would hold no session; and a rule of the kind that admits no credential
// (callerKindFacts.noCredential: callerNone) on a route that writes, states an authority rule, takes
// an idempotency key or resolves an id written short (resolveIDPrefixes), each of which reads the
// caller the gate admitted where no gate runs. register refuses to mount a table this names
// anything for, so a route or a socket added later is mounted only once its declaration says who
// may call it, and a kind added later only once the table states each of its facts.
func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule) {
		facts := rule.Kind.facts()
		switch lack := facts.lacks(); {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case facts.name == "":
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+", which is no kind route_callers.go declares")
		case lack != "":
			refused = append(refused, name+": its caller rule is "+facts.name+", whose kind "+lack)
		case rule.Kind == callerBearer:
			if _, known := bearerRefusalMessage(rule.Refusal); !known {
				refused = append(refused, name+": its caller rule is callerBearer and names no Refusal, or one no bearer route gives "+
					"(bearerRefusalMessage), the code the route answers a person at a browser with")
			}
		case !rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+facts.name+", whose refusal is its kind's ("+
				rule.refusalCode().Name()+"), and it names the Refusal "+rule.Refusal.Name()+": only a callerBearer rule names its own")
		case facts.record && rule.Record == "":
			refused = append(refused, name+": its caller rule is "+facts.name+" and names no Record, the record its refusal names")
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		refuse(name, route.Caller)
		facts := route.Caller.Kind.facts()
		switch oneSession := addressesOneSession(route); {
		case oneSession && !facts.ownSession && !facts.intoAnotherSession:
			refused = append(refused, name+": writes into the session its path names, and its caller rule is "+
				route.Caller.Kind.String()+", which holds no session: state callerOwnSession, or callerPerson for a person's write into another session")
		case facts.ownSession && !oneSession:
			refused = append(refused, name+": its caller rule is "+facts.name+", and it writes into no one session its path names, so the rule holds no session")
		}
		switch {
		case facts.socketGate != nil:
			refused = append(refused, name+": its caller rule is "+facts.name+", a socket's rule, whose gate no row of the table mounts")
		case facts.path != "" && !patternNames(route.Pattern, facts.path):
			refused = append(refused, name+": its caller rule is "+facts.name+", whose gate reads {"+facts.path+"}, and its path names none")
		case facts.noCredential && (route.Method != http.MethodGet || len(route.Authorities) > 0 || keyedMethod(route) || route.IDs != nil && route.IDs.resolves()):
			refused = append(refused, name+": its caller rule is "+facts.name+", which admits no credential, and it writes, states an authority rule, "+
				"takes an idempotency key or resolves an id written short, each of which reads the caller")
		}
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller)
	}
	sort.Strings(refused)
	return refused
}

// socketMounts is the declaration of each socket register mounts beside the route table, at its
// whole pattern: GET /ws/live, which a browser sign-in or a bearer token opens, and GET
// /ws/doc/{room}, which a person at a browser or a broker-issued token opens. register mounts each
// through the one function that builds its chain (liveSocketHandler, documentSocketHandler), whose
// caller gate reads its rule here (socketGate).
var socketMounts = []routeDecl{
	{Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}},
	{Method: http.MethodGet, Pattern: documentSocketPattern, Caller: callerRule{Kind: callerSignInOrBrokerToken}},
}

// declaredSocket is the declaration socketMounts holds for the socket at pattern. Every chain a
// socket is mounted behind reads its rule here, so a socket without one is a mistake register
// would have refused (callerRuleRefusals), and it panics naming the pattern.
func declaredSocket(pattern string) routeDecl {
	for _, socket := range socketMounts {
		if socket.Pattern == pattern {
			return socket
		}
	}
	panic("api: socketMounts declares no socket at " + pattern)
}

// gateCallerScopes is the scope part of the route's caller rule, the first place the router holds
// a request to who may call its route. routeHandler wraps every row of the table in it, inside the
// limited-token gate (refuseLimitedToken), which answers a limited credential first, and outside
// the login and sign-in checks of a write, the rest of the early part (gateCallerRule) and every
// layer that reads the request's query, body or path ids: the as_of gate, the decoder, the
// stored-text check, the id resolver, the write checks, the keyed layer and the handler. So a
// caller it does not admit is refused whatever else its request holds, costs no lookup of an id
// and reads no body, and claims no idempotency key, so the person who ticks a scope back is not
// answered a stored refusal under the same key. It reads the caller optionalActor resolves, once,
// and carries the caller it admits to every layer behind it on a key only the gate sets
// (admittedCallerKey), which each of them reads (admittedCaller); where nothing outside the gate
// decided the caller, it carries it as the decided caller too (resolvedCallerKey), so a layer
// behind that resolves the caller again, as each member of a read of several records does, reads
// that one (optionalActor). The kind that admits no credential
// (callerKindFacts.noCredential: callerNone) admits every caller, so the gate is not mounted. On
// every other kind:
//
//   - A caller that resolves to nobody is refused as writeAuthenticationError answers it: 401
//     NO_IDENTITY for a request with no credential, the credential's own refusal for one that does
//     not resolve (an unknown or revoked token, a broker token that names no session), and 503
//     SIGNIN_UNAVAILABLE for a person whose confirmation could not be renewed.
//   - On a write of a project's settings (sightProjectSettings), a limited member is refused 403
//     RESTRICTED_MEMBER (holdOpenViewer) before its credential's scopes are read, so a limited
//     member learns nothing from which scope or check its write would need.
//   - A credential that does not hold a scope the rule implies (callerRule.scopes), the first in
//     that order, is refused 403 OAUTH_SCOPE_REQUIRED under the challenge RFC 6750 section 3.1
//     gives it (refuseMissingScope), but a credential that proves a session on a rule whose
//     alternative is the controller rule, which the controller gate judges (gateControllerRule).
//
// The resolution is the request's time on authentication (authTime), which ends before anything
// is answered or the layer behind it runs.
func (s *server) gateCallerScopes(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	facts := route.Caller.Kind.facts()
	if facts.noCredential {
		return next
	}
	// The closure keeps the scopes and their alternative alone, not the route: apiRoute is large,
	// and a closure that held it would copy it to the heap for every route the table mounts.
	scopes, alternative := facts.scopes, facts.alternative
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
		ctx := r.Context()
		if _, decided := ctx.Value(resolvedCallerKey{}).(resolvedCaller); !decided {
			ctx = context.WithValue(ctx, resolvedCallerKey{}, caller)
		}
		admitted(w, r.WithContext(context.WithValue(ctx, admittedCallerKey{}, caller)))
	}
}

// gateCallerRule is the rest of the early part of the route's caller rule: the parts that read the
// caller's credential alone, past its scopes. routeHandler wraps every row of the table in it,
// inside the scope part (gateCallerScopes), and, on a write, inside the login and sign-in checks
// that follow the scope part (refuseChangedLogin, writeNeedsASignedInPerson), so a caller with a
// changed Dispatch-Login and a machine nobody signed in on are answered those first, whatever
// else the rule refuses them for; and outside every layer the scope part is outside of. It reads
// the caller the scope part admitted (admittedCaller). It gates the rule of the kind that holds a
// write to the caller's own session (callerKindFacts.ownSession) on a write to the rows of the one
// session its path names, and the rule of every kind that states an early test
// (callerKindFacts.refuses) by that test; every other rule it returns next unwrapped. By the
// rule's kind:
//
//   - callerBearer refuses a person at a browser (a sign-in cookie or an Identity-Aware Proxy
//     assertion: a request that presents no Authorization header) with the code its route names.
//   - callerBrowser refuses every credential but a person at a browser 403
//     BROWSER_SIGN_IN_REQUIRED, in the words of the GitHub-account routes, its rows.
//   - callerOwnSession refuses, on a write to the rows of the one session its path names
//     (addressesOneSession), a credential that proved a session other than that one, 403
//     SESSION_SCOPE (refusesSessionOtherThanProved), reading the path value as it was sent, before
//     anything looked it up. A credential that proves no session, a cookie or a personal token,
//     names the session it writes as in its body, and the route judges that.
//   - callerLegionDaemon and callerRoleHolderDaemon refuse a credential that holds person with
//     their code (refusesAPerson): a person at a browser, a personal token, a broker token that acts
//     for its person. No such credential writes an issue's records as its daemon, whatever session
//     its body names (isIssueDaemon). Every other credential is judged by the actor its body names,
//     once the body is read (gateCallerRuleLate).
//   - callerStepWriter refuses nobody here: a credential that holds person is the person it acts
//     for, whose acceptance the write's transaction holds to the issue's assignee, and every other
//     credential is judged by the actor its body names, once the body is read (gateDaemonWriter).
//   - callerAuthor refuses a credential that names no author (graphstore.ProvesAuthor) 403
//     GOING_ASKER_NAMES_NOBODY: the deployment's shared token, which names nobody. The refusal
//     comes before anything is recorded, so no run of a going request is stored and no quota is
//     spent on an answer that nobody could read.
//   - callerProjectRepositoryReader refuses every credential but a verified service-account token
//     that acts for no person and whose subject and issuer an entry of
//     Deps.ProjectRepositoryReaders names (listsServiceAccount), 403
//     PROJECT_REPOSITORY_READER_REQUIRED.
//   - callerServiceAlone refuses every credential but the two provesServiceAlone admits, 403
//     SERVICE_CALLER_REQUIRED, naming no project.
//   - callerUnscoped refuses a credential that names one project (callerProject) 403
//     PROJECT_SCOPE.
//   - callerIssueCreator, with Deps.IssueCreateScope on, refuses a credential that holds neither
//     person nor issue-create 403 ISSUE_CREATE_SCOPE_REQUIRED under the challenge of the
//     issue-create scope (refusesIssueCreator), before the body that names the project is read;
//     with it off it holds nothing past the scope part.
//   - callerThePerson refuses a person's pod's token, which holds person, 403 PERSON_POD_TOKEN.
//   - callerSignedIn, callerPerson, callerPersonApprove and callerSettings hold nothing past the
//     scope part. callerSettingsOrController leaves its alternative to the controller gate behind
//     the project check (gateControllerRule). callerResultsToken, callerFollower,
//     callerSubscriptionRemover, callerProjectController, callerProjectDaemon,
//     callerExclusionRosterReader, callerAccessAccount, callerPersonalCredential, callerAdmin,
//     callerAdminApprove, callerBoxSession and callerSessionMoveConsumer give their refusal in the
//     late part alone (callerKindFacts.lateRefuses, lateGate).
func (s *server) gateCallerRule(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	facts := rule.Kind.facts()
	if facts.ownSession {
		if !addressesOneSession(route) {
			return next
		}
		// The closure keeps the few fields it reads, not the route (gateCallerScopes says why).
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

// refusingGate is next behind refuses, a test of the caller the gate's scope part admitted
// (admittedCaller): the early part of every kind that states one (callerKindFacts.refuses), and the
// late part of a kind whose late part reads nothing more (lateRefuses). A caller it refuses gets
// the rule's refusal in the place of the route's handler, with the Cache-Control that handler sets
// before its checks (routeRow.CacheControl). It names no Idempotency-Key, and nothing is stored
// under the key: the keyed layer behind the gate never judged it, and a client reads an answer
// that names no key as a refusal made before the key's claim.
func (s *server) refusingGate(route apiRoute, refuses func(s *server, r *http.Request, actor model.Actor, human bool) bool, next http.HandlerFunc) http.HandlerFunc {
	// The closure keeps the few facts it reads, not the route (gateCallerScopes says why).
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

// errNoAdmittedCaller is the fault of code behind the caller gate that reads the caller the gate
// admitted on a request that carries none (admittedCaller, admittedCallerOf).
var errNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

// admittedCallerKey carries the caller the route's caller gate admitted a request as. Two gates
// set it: the scope part (gateCallerScopes, on a row of the table and on the live socket, which
// socketGate mounts it on), and the document socket's credential rule for a broker-issued token
// (refuseDocumentSocketCredential), whose sign-in branch hands its caller on through
// documentSocketReaderKey instead. So a request that reaches code behind the gate without passing
// it carries none, whatever caller a layer outside the gate decided (resolvedCallerKey).
type admittedCallerKey struct{}

// admittedCallerOf is the caller the route's caller gate admitted r as: the actor its credential
// resolved to, and whether that is a person at a browser (admittedCallerKey), so each layer and
// handler behind the gate reads the caller here and resolves no credential of its own. ok is
// false for a request that never passed the gate: the code that reads it is mounted where no gate
// runs ahead of it, the server's own fault. A helper that writes no answer of its own reads it
// here and fails closed; every other reads it through admittedCaller.
func admittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	return admittedCallerIn(r.Context())
}

// admittedCallerIn is admittedCallerOf for a helper that holds the request's context, not the
// request.
func admittedCallerIn(ctx context.Context) (actor model.Actor, human, ok bool) {
	caller, ok := ctx.Value(admittedCallerKey{}).(resolvedCaller)
	return caller.actor, caller.human, ok
}

// admittedCaller is admittedCallerOf for code that writes its own answer: a request that never
// passed the gate is answered 500 through writeHandlerError and ok is false, never a refusal a
// caller could act on.
func (s *server) admittedCaller(w http.ResponseWriter, r *http.Request) (actor model.Actor, human, ok bool) {
	actor, human, ok = admittedCallerOf(r)
	if !ok {
		s.writeHandlerError(w, r, errNoAdmittedCaller)
	}
	return actor, human, ok
}

// admittedCredential is the credential of the caller the route's caller gate admitted r as
// (admittedCaller), for a layer or a handler behind the gate that holds a limited credential to
// less than its route: an approve-only token to approval requests, a box sign-in to the states
// that create no credential, a read-only token to its cut. A caller with no credential reads as
// one that holds nothing (scopelessCredential). ok is false once it has answered 500 a request
// that never passed the gate. The limited-token gate, which runs outside the caller gate, reads
// the caller decided before it instead (resolvedCredential).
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

// refuseCaller answers a caller the rule refuses for its kind with the rule's code (refusalCode)
// and the message of its kind (callerKindFacts): its own writer where the answer reads a value of
// the route or the request or carries a challenge, and otherwise its message.
func (s *server) refuseCaller(w http.ResponseWriter, r *http.Request, rule callerRule) {
	facts := rule.Kind.facts()
	if facts.refuse != nil {
		facts.refuse(s, w, r, rule)
		return
	}
	writeError(w, r, rule.refusalCode(), facts.message)
}

// refuseBearer is callerBearer's refusal of a person at a browser: the code its route names, with
// that code's message (bearerRefusalMessage).
func refuseBearer(_ *server, w http.ResponseWriter, r *http.Request, rule callerRule) {
	message, _ := bearerRefusalMessage(rule.Refusal)
	writeError(w, r, rule.Refusal, message)
}

// refuseRemovalOfAnotherSession is callerSubscriptionRemover's refusal: the removal of the
// session the path names, under the challenge of the person scope (refuseMissingScope).
func refuseRemovalOfAnotherSession(_ *server, w http.ResponseWriter, r *http.Request, rule callerRule) {
	refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
		"a session may remove only its own subscription; removing session %s's needs the %s scope",
		r.PathValue(rule.Kind.facts().path), model.ScopePerson))
}

// bearerRefusalMessage is the message of the 403 a callerBearer route answers a person at a
// browser with, by the code its route names, and known false for a code no bearer route gives,
// which register refuses (callerRuleRefusals).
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

// refuseNotTheDaemon answers a writer of a Legion daemon's route that is no writer of the records
// of the issue its path names, with the rule's code (refusalCode), by the rule's kind:
// callerRoleHolderDaemon, the publication of the issue's role holders; callerStepWriter, the
// writes of a step record and of its commits, whose words name the assignee's acceptance too; and
// callerLegionDaemon, the writes of a step's rating and experiment, of its plans and of its
// attestations, naming the record the rule states (callerRule.Record) and whose.
func (s *server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule callerRule) {
	key := r.PathValue(rule.Kind.facts().path)
	daemon := legionDaemonSessionOf(key)
	switch rule.Kind {
	case callerRoleHolderDaemon:
		writeError(w, r, rule.refusalCode(), fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, legionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	case callerStepWriter:
		writeError(w, r, rule.refusalCode(), fmt.Sprintf(
			"only %s; or, for a run of role %s alone, the issue's assignee, on a credential that holds the %s scope",
			issueDaemonText(rule.Record, key), workflowstore.RoleAcceptance, model.ScopePerson))
	default:
		writeError(w, r, rule.refusalCode(), "only "+issueDaemonText(rule.Record, key))
	}
}

// socketGate is the caller gate of the socket socketMounts declares at pattern, by its rule: the
// gate of a kind only a socket states (callerKindFacts.socketGate), the document socket's
// credential rule, and otherwise a row's early gate, its scope part and the rest (gateCallerScopes,
// gateCallerRule), with the socket's own declaration, which the live socket's chain runs behind
// the limited-token gate, as a row's does.
func (s *server) socketGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	socket := declaredSocket(pattern)
	if gate := socket.Caller.Kind.facts().socketGate; gate != nil {
		return gate(s, next)
	}
	route := apiRoute{routeRow: routeRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}
	return s.gateCallerScopes(route, s.gateCallerRule(route, next))
}
