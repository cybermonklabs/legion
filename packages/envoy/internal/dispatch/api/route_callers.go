package api

// route_callers.go is who may call each route: the caller rule every row of the route table and
// each socket beside it declares (routeDecl.Caller, routeRow.Caller, socketMounts), and the
// router's enforcement of the rule. register refuses a table in which a route or a socket states
// no rule (callerRuleRefusals), and holds every request to its route's rule before the route's
// handler runs, outside every layer that reads the request's query, body or path ids: the scope
// part, which resolves the caller and holds it to the scopes the rule implies (gateCallerScopes),
// then on a write the login and sign-in checks (refuseChangedLogin, writeNeedsASignedInPerson),
// then the rest of the early part, which reads the caller's credential alone (gateCallerRule, and
// each socket's gate, socketGate); and the late part, of the rules whose refusal waits for the
// body or for the project check: those that judge a writer a body names, once the body is read,
// and the results token's, a follower's and a subscription remover's (gateCallerRuleLate). No
// handler refuses a caller for its route's rule again: each layer and handler behind the gate
// reads the caller it admitted (admittedCaller, admittedCallerOf). A handler still builds the
// actor it records (actingPerson, requireActor, bearerSessionActor, subscriptionRemover), and
// still makes each check that reads a value of the request or a row it loaded: a scope that one
// value of a request needs (an authority rule of gateV2Authorities, refuseP0WithoutScope), the
// project an issue create or a going request names in its body, an ask's kind, a delivery
// attempt's session, a controller binding's null session.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"sort"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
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
	// BROWSER_SIGN_IN_REQUIRED (gateCallerRule); the document socket's gate refuses one as the
	// document service refuses a sign-in that does not resolve (gateBrowserCaller).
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
	// its rule names (callerRule.Record): an issue's step records and their ratings, experiments
	// and commits, and its plans.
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
	// person and whose subject Deps.ProjectRepositoryReaders (DISPATCH_PROJECT_REPOSITORY_READERS)
	// names (readsProjectRepositories), refusing every other credential 403
	// PROJECT_REPOSITORY_READER_REQUIRED. It is the rule of the read of a project's repositories,
	// which the secrets broker makes with its own workload's token.
	callerProjectRepositoryReader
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
	// the project's own Legion daemon on its broker token (projectDaemon) and a credential that
	// holds person, and refuses every other credential 403 ROLE_HOLDER_FORBIDDEN, in the late part
	// alone, once the sight gate and the project check have answered (gateCallerRuleLate). A clear
	// takes away the controller's P0 writes until the daemon publishes again, so only the daemon,
	// which revokes its own publication, and a person may make one.
	callerProjectController
)

// refusalPart is the part of the caller gate that gives a kind's own refusal (refusalCode): the
// early part (gateCallerRule), the late part (gateCallerRuleLate), or the late part for a caller
// whose credential holds no person and the early part for one that holds it.
type refusalPart uint8

const (
	refusedEarly refusalPart = iota
	refusedLate
	refusedLateWithoutPerson
)

// late is whether part is the late part for a caller whose credential holds person or not.
func (part refusalPart) late(holdsPerson bool) bool {
	return part == refusedLate || part == refusedLateWithoutPerson && !holdsPerson
}

// callerKindFacts is everything this file states of one kind of caller rule, kept in one table
// (callerKind.facts) so a kind added later is named, coded and gated in one place or not at all:
// register refuses a rule of a kind the table does not hold (callerRuleRefusals), and each part of
// the gate decides from the kind's code and part whether it gates the kind, and panics at register
// for a kind it would gate with no test of the caller.
type callerKindFacts struct {
	// name is the kind's name as this file declares it (String).
	name string
	// code is the kind's own refusal (refusalCode): zero for a kind that has none, and for
	// callerBearer, whose routes each name theirs (callerRule.Refusal).
	code apicode.Code
	// part is the part of the gate that gives that refusal (refusalIsLate).
	part refusalPart
	// message is the refusal's message, for a kind refuse writes no message of its own for.
	message string
	// refuse writes the refusal of a kind whose message names a value of the route or of the
	// request: callerBearer's code, the issue and its daemon, the session of a removal.
	refuse func(s *server, w http.ResponseWriter, r *http.Request, rule callerRule)
	// refuses is the early part's test of the caller the scope part admitted, true for one the
	// kind refuses, on a kind whose refusal is early for some caller (gateCallerRule).
	refuses func(s *server, r *http.Request, actor model.Actor, human bool) bool
	// lateGate is the late part's gate of a route of the kind, on a kind whose refusal is late
	// for some caller (gateCallerRuleLate).
	lateGate func(s *server, route apiRoute, next http.HandlerFunc) http.HandlerFunc
}

// facts is what this file states of kind: the zero facts, whose name is empty, for a kind it does
// not declare.
func (kind callerKind) facts() callerKindFacts {
	switch kind {
	case callerUndeclared:
		return callerKindFacts{name: "callerUndeclared"}
	case callerNone:
		return callerKindFacts{name: "callerNone"}
	case callerSignedIn:
		return callerKindFacts{name: "callerSignedIn"}
	case callerBearer:
		return callerKindFacts{name: "callerBearer", refuse: refuseBearer,
			refuses: func(_ *server, _ *http.Request, _ model.Actor, human bool) bool { return human }}
	case callerBrowser:
		return callerKindFacts{name: "callerBrowser", code: apicode.BrowserSignInRequired,
			message: "this route answers a person's browser sign-in alone, and this request's credential is no browser sign-in",
			refuses: func(_ *server, _ *http.Request, _ model.Actor, human bool) bool { return !human }}
	case callerPerson:
		return callerKindFacts{name: "callerPerson"}
	case callerPersonApprove:
		return callerKindFacts{name: "callerPersonApprove"}
	case callerOwnSession:
		return callerKindFacts{name: "callerOwnSession"}
	case callerLegionDaemon:
		return callerKindFacts{name: "callerLegionDaemon", code: apicode.StepWriter, part: refusedLateWithoutPerson,
			refuse: (*server).refuseNotTheDaemon, refuses: refusesEveryCaller, lateGate: (*server).gateDaemonWriter}
	case callerRoleHolderDaemon:
		return callerKindFacts{name: "callerRoleHolderDaemon", code: apicode.RoleHolderForbidden, part: refusedLateWithoutPerson,
			refuse: (*server).refuseNotTheDaemon, refuses: refusesEveryCaller, lateGate: (*server).gateDaemonWriter}
	case callerResultsToken:
		return callerKindFacts{name: "callerResultsToken", code: apicode.ResultsScopeRequired, part: refusedLate,
			message:  "only a CI job's results token writes the result of a spec check, and this request's credential is not one",
			lateGate: (*server).gateResultsToken}
	case callerAuthor:
		return callerKindFacts{name: "callerAuthor", code: apicode.GoingAskerNamesNobody,
			message: "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !graphstore.ProvesAuthor(actor.Recorded())
			}}
	case callerFollower:
		return callerKindFacts{name: "callerFollower", code: apicode.FollowerForbidden, part: refusedLate,
			message:  "a session may follow or unfollow only itself; acting for another session needs the person scope",
			lateGate: (*server).gatePathSession}
	case callerProjectRepositoryReader:
		return callerKindFacts{name: "callerProjectRepositoryReader", code: apicode.ProjectRepositoryReaderRequired,
			message: "only a verified service-account token whose subject DISPATCH_PROJECT_REPOSITORY_READERS lists reads a project's repositories",
			refuses: func(s *server, _ *http.Request, actor model.Actor, _ bool) bool {
				return !readsProjectRepositories(actor, s.deps.ProjectRepositoryReaders)
			}}
	case callerServiceAlone:
		return callerKindFacts{name: "callerServiceAlone", code: apicode.ServiceCallerRequired,
			message: "only a verified service-account token, or the broker token of an account entry that names no person and no project, reads the covered repositories",
			refuses: func(_ *server, _ *http.Request, actor model.Actor, _ bool) bool { return !provesServiceAlone(actor) }}
	case callerSubscriptionRemover:
		return callerKindFacts{name: "callerSubscriptionRemover", code: apicode.OAuthScopeRequired, part: refusedLate,
			refuse: refuseRemovalOfAnotherSession, lateGate: (*server).gatePathSession}
	case callerUnscoped:
		return callerKindFacts{name: "callerUnscoped", code: apicode.ProjectScope,
			message: "a project-scoped credential cannot list Legion admission blocks",
			refuses: func(s *server, r *http.Request, _ model.Actor, _ bool) bool {
				_, scoped := s.callerProject(r)
				return scoped
			}}
	case callerProjectController:
		return callerKindFacts{name: "callerProjectController", code: apicode.RoleHolderForbidden, part: refusedLate,
			message: "only this project's Legion daemon, with its own broker credential holding legion-status, publishes its controller, and only that daemon " +
				"or a person, with a credential holding the " + model.ScopePerson + " scope, clears it",
			lateGate: (*server).gateProjectController}
	}
	return callerKindFacts{}
}

// refusesEveryCaller is the early test of the two Legion daemon rules: the early part refuses
// every caller whose refusal is early, a credential that holds person (refusedLateWithoutPerson),
// since no such credential writes an issue's records as its daemon (isIssueDaemon).
func refusesEveryCaller(*server, *http.Request, model.Actor, bool) bool { return true }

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
	// Record is the record a callerLegionDaemon route writes, as its refusal of a writer that is no
	// daemon of the issue names it: "a step record", "a plan" (refuseNotTheDaemon).
	Record string
}

// auth is who may call the route as the route indexes (GET /api/v1, GET /api/v2) and the OpenAPI
// documents' x-auth name it: public for callerNone, bearer for callerBearer, and any for every
// other kind.
func (rule callerRule) auth() string {
	switch rule.Kind {
	case callerNone:
		return "public"
	case callerBearer:
		return "bearer"
	}
	return "any"
}

// scopes is the OAuth scopes every request to the route needs of the credential that calls it:
// person for callerPerson, person and approve for callerPersonApprove, and none for every other
// kind. The scope part of the caller gate enforces them (gateCallerScopes), and GET /api/v1, GET
// /api/v2, the OpenAPI documents and `envoy-dispatch routes` list them. callerSubscriptionRemover
// names the person scope in its refusal and needs it of no request: a session removes its own
// subscription without it.
//
// Two scopes decide the routes whose rule implies any: `person`, "this credential acts as its
// person", which all of them need, and `approve`, the right to settle what a person settles, which
// the routes that decide a credential, a sign-in, a review, a decision's Keep or a token need as
// well. A person's browser holds both and `p0` besides, which no route needs: a write that makes
// work P0 needs it, and the write itself checks it, since a route's declaration names a route and
// not what a request writes. Such a write names a priority of 0 on an issue whose own priority is
// not 0 (refuseP0WithoutScope or decidePatchP0), moves an issue under another parent or clears its
// own priority so that it, or an issue under it that takes its priority from it, goes to P0
// (decidePatchP0), or files a new issue with no priority under a parent that reads P0 from a
// session that is not that parent's architect (refuseNewChildP0WithoutScope). Their personal
// tokens hold the set each token's row names. A broker-issued token that acts for its person holds
// `person` alone (brokerTokenActor), except three: an approve-only token, which holds `person` and
// `approve` and may call the routes of the approve list and caller-introspection routes; a
// confirmed box sign-in's token, which holds `person` and `approve` (brokerSignInApproveScopes)
// and is refused 403 BROWSER_SIGN_IN_REQUIRED on the routes that create or approve a credential
// (CreatesCredential, refuseLimitedToken); and a Dispatch sign-in's token, which holds the ones of
// `person`, `p0` and `issue-create` its person approved; no other broker-issued token holds `p0`
// or `issue-create`. The shared token, a pod's service-account token, a project-scoped session's
// token and a broker-issued token that names a service and no person hold none of them.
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
	switch rule.Kind {
	case callerPerson:
		return v2PersonScope
	case callerPersonApprove:
		return v2SettlesScope
	}
	return nil
}

// refusalCode is the code the rule answers a caller of a kind it refuses with (refuseCaller):
// the code a callerBearer route names (Refusal), and otherwise its kind's (callerKindFacts.code).
// It is the zero code for a kind that has none of its own: callerNone, which refuses nobody;
// callerSignedIn, which refuses only a caller that resolves to nobody, as every rule does;
// callerPerson and callerPersonApprove, whose refusal is the scope part's (scopes); and
// callerOwnSession, whose refusal of another session is 403 SESSION_SCOPE
// (refusesSessionOtherThanProved). callerBrowser's code is its rows': the document socket's gate
// refuses as the document service does (gateBrowserCaller).
func (rule callerRule) refusalCode() apicode.Code {
	if rule.Kind == callerBearer {
		return rule.Refusal
	}
	return rule.Kind.facts().code
}

// refusalIsLate is whether the rule gives its own refusal (refusalCode) of a caller in the late
// part of the gate (gateCallerRuleLate) rather than the early part (gateCallerRule), for a caller
// whose credential holds person or not (callerKindFacts.part): the results token's rule, the
// follower rule, the subscription remover's rule and the project controller's rule always, since
// the project check, and for an issue's removal the check of the issue the caller sees, answers
// first; the two Legion daemon rules for a credential that holds no person, which is judged by the
// writer its body names; and no other. Both parts decide by it whether they gate the rule.
func (rule callerRule) refusalIsLate(holdsPerson bool) bool {
	return rule.Kind.facts().part.late(holdsPerson)
}

// callerRuleRefusals names, sorted, each route of the table and each socket of sockets whose
// caller rule register cannot mount: one that states no rule (callerUndeclared) or a kind this
// file does not declare; a callerBearer rule that names no Refusal, or one no bearer route gives
// (bearerRefusalMessage), and a rule of any other kind that names one, since its kind fixes its
// code (refusalCode); a callerLegionDaemon rule that names no Record, the record its refusal
// names; and a write into the rows of the one session its path names (addressesOneSession) whose
// rule is neither callerOwnSession, which holds that session to the one the credential proved, nor
// callerPerson or callerPersonApprove, the person's own writes into another session. It also
// names a rule whose gate reads a path value the route's pattern does not hold (a Legion daemon's
// rule, which reads the issue's {key}, and the follower and subscription remover rules, which read
// {session_id}), a callerOwnSession rule on a route that writes into no one session its path
// names, which would hold no session, and a route that admits no credential and still writes,
// states an authority rule or takes an idempotency key, each of which reads the caller the gate
// admitted where no gate runs. register refuses to mount a table this names anything for, so a
// route or a socket added later is mounted only once its declaration says who may call it.
func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule) {
		switch {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case rule.Kind.facts().name == "":
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+", which is no kind route_callers.go declares")
		case rule.Kind == callerBearer:
			if _, known := bearerRefusalMessage(rule.Refusal); !known {
				refused = append(refused, name+": its caller rule is callerBearer and names no Refusal, or one no bearer route gives "+
					"(bearerRefusalMessage), the code the route answers a person at a browser with")
			}
		case !rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+", whose refusal is its kind's ("+
				rule.refusalCode().Name()+"), and it names the Refusal "+rule.Refusal.Name()+": only a callerBearer rule names its own")
		case rule.Kind == callerLegionDaemon && rule.Record == "":
			refused = append(refused, name+": its caller rule is callerLegionDaemon and names no Record, the record its refusal names")
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		refuse(name, route.Caller)
		switch route.Caller.Kind {
		case callerOwnSession, callerPerson, callerPersonApprove:
		default:
			if addressesOneSession(route) {
				refused = append(refused, name+": writes into the session its path names, and its caller rule is "+
					route.Caller.Kind.String()+", which holds no session: state callerOwnSession, or callerPerson for a person's write into another session")
			}
		}
		switch kind := route.Caller.Kind; {
		case (kind == callerLegionDaemon || kind == callerRoleHolderDaemon || kind == callerProjectController) && !patternNames(route.Pattern, "key"):
			refused = append(refused, name+": its caller rule is "+kind.String()+", which reads the {key} of an issue or a project, and its path names none")
		case (kind == callerFollower || kind == callerSubscriptionRemover) && !patternNames(route.Pattern, "session_id"):
			refused = append(refused, name+": its caller rule is "+kind.String()+", which reads {session_id}, and its path names none")
		case kind == callerOwnSession && !addressesOneSession(route):
			refused = append(refused, name+": its caller rule is callerOwnSession, and it writes into no one session its path names, so the rule holds no session")
		case kind == callerNone && (route.Method != http.MethodGet || len(route.Authorities) > 0 || keyedMethod(route)):
			refused = append(refused, name+": its caller rule is callerNone, which admits no credential, and it writes, states an authority rule or takes an idempotency key, which read the caller")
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
// /ws/doc/{room}, which only a person at a browser opens. register mounts each through the one
// function that builds its chain (liveSocketHandler, documentSocketHandler), whose caller gate
// reads its rule here (socketGate).
var socketMounts = []routeDecl{
	{Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}},
	{Method: http.MethodGet, Pattern: documentSocketPath.Pattern(), Caller: callerRule{Kind: callerBrowser}},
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
// and carries the caller it admits on the context to every layer behind it (resolvedCallerKey),
// which each of them reads (admittedCaller). callerNone admits every caller, so the gate is not
// mounted. On every other kind:
//
//   - A caller that resolves to nobody is refused as writeAuthenticationError answers it: 401
//     NO_IDENTITY for a request with no credential, the credential's own refusal for one that does
//     not resolve (an unknown or revoked token, a broker token that names no session), and 503
//     SIGNIN_UNAVAILABLE for a person whose confirmation could not be renewed.
//   - A credential that does not hold a scope the rule implies (callerRule.scopes: callerPerson's
//     and callerPersonApprove's), the first in that order, is refused 403 OAUTH_SCOPE_REQUIRED
//     under the challenge RFC 6750 section 3.1 gives it (refuseMissingScope).
func (s *server) gateCallerScopes(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	if route.Caller.Kind == callerNone {
		return next
	}
	// The closure keeps the scopes alone, not the route: apiRoute is large, and a closure that
	// held it would copy it to the heap for every route the table mounts.
	scopes := route.Caller.scopes()
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		for _, scope := range scopes {
			if !actor.Credential.Holds(scope) {
				refuseMissingScope(w, r, scope, fmt.Sprintf(
					"this request's credential does not hold the %s scope, which this route requires", scope))
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})))
	}
}

// gateCallerRule is the rest of the early part of the route's caller rule: the parts that read the
// caller's credential alone, past its scopes. routeHandler wraps every row of the table in it,
// inside the scope part (gateCallerScopes), and, on a write, inside the login and sign-in checks
// that follow the scope part (refuseChangedLogin, writeNeedsASignedInPerson), so a caller with a
// changed Dispatch-Login and a machine nobody signed in on are answered those first, whatever
// else the rule refuses them for; and outside every layer the scope part is outside of. It reads
// the caller the scope part admitted (admittedCaller). It gates callerOwnSession on a write to
// the rows of the one session its path names, and every rule whose refusal (refusalCode) is early
// for a caller that holds person (refusalIsLate), by its kind's test (callerKindFacts.refuses);
// every other rule it returns next unwrapped. By the rule's kind:
//
//   - callerBearer refuses a person at a browser (a sign-in cookie or an Identity-Aware Proxy
//     assertion: a request that presents no Authorization header) with the code its route names.
//   - callerBrowser, on a row, refuses every credential but a person at a browser 403
//     BROWSER_SIGN_IN_REQUIRED. The one socket whose rule it is has a gate of its own (socketGate,
//     gateBrowserCaller).
//   - callerOwnSession refuses, on a write to the rows of the one session its path names
//     (addressesOneSession), a credential that proved a session other than that one, 403
//     SESSION_SCOPE (refusesSessionOtherThanProved), reading the path value as it was sent, before
//     anything looked it up. A credential that proves no session, a cookie or a personal token,
//     names the session it writes as in its body, and the route judges that.
//   - callerLegionDaemon and callerRoleHolderDaemon refuse a credential that holds person with
//     their code (refusalIsLate): a person at a browser, a personal token, a broker token that acts
//     for its person. No such credential writes an issue's records as its daemon, whatever session
//     its body names (isIssueDaemon). Every other credential is judged by the actor its body names,
//     once the body is read (gateCallerRuleLate).
//   - callerAuthor refuses a credential that names no author (graphstore.ProvesAuthor) 403
//     GOING_ASKER_NAMES_NOBODY: the deployment's shared token, which names nobody. The refusal
//     comes before anything is recorded, so no run of a going request is stored and no quota is
//     spent on an answer that nobody could read.
//   - callerProjectRepositoryReader refuses every credential but a verified service-account token
//     that acts for no person and whose subject Deps.ProjectRepositoryReaders names
//     (readsProjectRepositories), 403 PROJECT_REPOSITORY_READER_REQUIRED.
//   - callerServiceAlone refuses every credential but the two provesServiceAlone admits, 403
//     SERVICE_CALLER_REQUIRED, naming no project.
//   - callerUnscoped refuses a credential that names one project (callerProject) 403
//     PROJECT_SCOPE.
//   - callerSignedIn, callerPerson and callerPersonApprove hold nothing past the scope part, and
//     callerResultsToken, callerFollower, callerSubscriptionRemover and callerProjectController
//     give their refusal in the late part alone (refusalIsLate).
func (s *server) gateCallerRule(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	if rule.Kind == callerOwnSession {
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
	if rule.refusalCode().IsZero() || rule.refusalIsLate(true) {
		return next
	}
	facts := rule.Kind.facts()
	if facts.refuses == nil {
		panic("api: the caller rule " + facts.name + " refuses a caller in the early part of the gate and states no test of one (callerKindFacts.refuses)")
	}
	refuses, part := facts.refuses, facts.part
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if refuses(s, r, actor, human) && !part.late(actor.Credential.Holds(model.ScopePerson)) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// errNoAdmittedCaller is the fault of code behind the caller gate that reads the caller the gate
// admitted on a request that carries none (admittedCaller, admittedCallerOf).
var errNoAdmittedCaller = errors.New("api: the request reached a layer behind the caller gate with no caller the gate admitted")

// admittedCallerOf is the caller the route's caller gate admitted r as: the actor its credential
// resolved to, and whether that is a person at a browser. The gate carries it on the request to
// every layer behind it (resolvedCallerKey: gateCallerScopes, on a row of the table and on the
// live socket, which socketGate mounts it on), so each layer and handler behind the gate reads the
// caller here and resolves no credential of its own. ok is false for a request that carries no
// caller, or a caller whose credential did not resolve, which never passed the gate: the code that
// reads it is mounted where no gate runs ahead of it, the server's own fault. A helper that writes
// no answer of its own reads it here and fails closed; every other reads it through
// admittedCaller.
func admittedCallerOf(r *http.Request) (actor model.Actor, human, ok bool) {
	caller, carried := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	if !carried || caller.err != nil {
		return model.Actor{}, false, false
	}
	return caller.actor, caller.human, true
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

// gateCallerRuleLate is the late part of the route's caller rule: the part of the two Legion
// daemon rules and of callerOwnSession that judges the writer a body names, which runs once the
// body is read and before the handler, and the results token's rule, the follower rule and the
// subscription remover's rule, which wait for the project check. routeHandler wraps every row in
// it after the body is read where the decoder reads it (readV2Body, gateV2Authorities), inside the
// project check (withinProjectScope) and the sight gate (holdToSight), and outside the keyed layer
// and the upload's spool, so a writer it refuses claims no idempotency key. It gates every rule
// whose refusal is late for a caller that holds no person (refusalIsLate), with its kind's gate
// (callerKindFacts.lateGate), and callerOwnSession on a route the decoder does not read; every
// other rule returns next unwrapped. The caller is the one the early part admitted
// (admittedCaller), and the actor is the body's actor member (bodyActor).
//
// The results token's rule, the follower rule and the subscription remover's rule refuse a caller
// its credential, or its own session against the path's, already tells apart, but they run here
// and not in the early gate because the project check answers first: a credential that names
// another project than the path's object is answered 403 PROJECT_SCOPE before the rule judges it,
// so no answer to a valid request changes. The early gate cannot tell that credential apart
// without the path's project, which the project check reads. By the rule's kind:
//
//   - callerLegionDaemon and callerRoleHolderDaemon build the actor the write records from the
//     caller and that member as the handler builds it (recordedActor, which requireActor runs),
//     and answer its refusal as they answer it: 400 ACTOR_KIND for a credential that proves no
//     session and a body that names none, 403 ACTOR_SESSION_MISMATCH for a body naming a writer
//     other than the session the credential proved. Each then refuses with its code an actor that
//     is no writer of the records of the path's issue (isIssueDaemon).
//   - callerResultsToken refuses every credential but a CI job's results token, one that names the
//     run it was minted for (model.Credential.ResultsOnly and CI), 403 RESULTS_SCOPE_REQUIRED. It
//     reads no body.
//   - callerFollower and callerSubscriptionRemover admit a person at a browser and a credential
//     that holds person, for any session. Every other credential acts as the session
//     bearerSessionActor names, the one its broker token proved, else the one its body's actor
//     names, read as the handler reads it (bodyActor, which answers a /api/v1 body that is no JSON
//     415 as decodeJSON does, and reads none from a subscriber removal that sends no body, as
//     decodeOptionalJSON reads none). Each refuses that session, when it is not the session the
//     path names, with its code, and leaves bearerSessionActor's own refusal (400 ACTOR_KIND, 403
//     ACTOR_SESSION_MISMATCH) to the handler, which answers the ask, the comment or the document
//     the path names first. Before the body, the removal of an issue's subscriber holds that
//     caller to the issue it sees (requireSeenIssue, 404 ISSUE_NOT_FOUND), as the handler held it
//     before anything else: the handler reads the issue's project from that check
//     (seenIssueKey).
//   - callerProjectController admits a credential that holds person and the Legion daemon of the
//     project the path names on its own broker token (projectDaemon), and refuses every other
//     credential 403 ROLE_HOLDER_FORBIDDEN. It reads no body.
//   - callerOwnSession, on any other /api/v1 route, refuses a credential that proved a session and
//     a JSON body whose actor names another writer, 403 ACTOR_SESSION_MISMATCH
//     (bearerSessionActor), reading the actor within maxJSONRequestBytes (uploadActor). The
//     sessions a /api/v2 body names are gateV2Authorities' (sessionAddressing). An upload sent as
//     a multipart form, or as any body uploadActor does not read to its end as one JSON object,
//     is left to the handler: the upload's reader reads the actor of a form from its part, and the
//     handler refuses the same mismatch as it builds the actor (requireActor).
func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	switch rule := route.Caller; {
	case rule.refusalIsLate(false):
		facts := rule.Kind.facts()
		if facts.lateGate == nil {
			panic("api: the caller rule " + facts.name + " refuses a caller in the late part of the gate and states no gate of it (callerKindFacts.lateGate)")
		}
		return facts.lateGate(s, route, next)
	case rule.Kind == callerOwnSession && !route.decoded():
		return s.gateUploadActor(next)
	}
	return next
}

// gateDaemonWriter is the late part of callerLegionDaemon and callerRoleHolderDaemon
// (gateCallerRuleLate).
func (s *server) gateDaemonWriter(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	// The closure keeps the few facts it reads, not the route (gateCallerScopes says why).
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	return func(w http.ResponseWriter, r *http.Request) {
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		actor, err := recordedActor(r, caller, human, supplied)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if !s.isIssueDaemon(r, actor, r.PathValue("key")) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// provesResultsToken is whether credential is a CI job's results token, one that names the run it
// was minted for (model.Credential.ResultsOnly and CI): callerResultsToken's test, which its late
// gate (gateResultsToken) and the one handler behind it (recordSpecCheckResult) both ask.
func provesResultsToken(credential *model.Credential) bool {
	return credential != nil && credential.ResultsOnly && credential.CI != nil
}

// gateResultsToken is the late part of callerResultsToken (gateCallerRuleLate).
func (s *server) gateResultsToken(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if !provesResultsToken(caller.Credential) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// gatePathSession is the late part of callerFollower and callerSubscriptionRemover
// (gateCallerRuleLate).
func (s *server) gatePathSession(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	// The closure keeps the few facts it reads, not the route (gateCallerScopes says why).
	rule, limit, optional := route.Caller, route.BodyLimit, route.Shape.OptionalRequest
	follower, issue := rule.Kind == callerFollower, rule.Kind == callerSubscriptionRemover && patternNames(route.Pattern, "key")
	return func(w http.ResponseWriter, r *http.Request) {
		caller, human, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if human || caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		if issue {
			key := r.PathValue("key")
			project, ok := s.requireSeenIssue(w, r, key)
			if !ok {
				return
			}
			r = r.WithContext(context.WithValue(r.Context(), seenIssueKey{}, seenIssue{key: key, project: project}))
		}
		supplied, ok := s.bodyActor(w, r, limit, optional)
		if !ok {
			return
		}
		path := r.PathValue("session_id")
		if follower {
			path = strings.TrimSpace(path)
		}
		if acting, err := bearerSessionActor(r, caller, supplied); err == nil && acting.ID != path {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// gateProjectController is the late part of callerProjectController (gateCallerRuleLate).
func (s *server) gateProjectController(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if caller.Credential.Holds(model.ScopePerson) {
			next(w, r)
			return
		}
		project, _ := s.callerProject(r)
		if !projectDaemon(caller, caller.Credential, project, r.PathValue("key")) {
			s.refuseCaller(w, r, rule)
			return
		}
		next(w, r)
	}
}

// gateUploadActor is the late part of callerOwnSession on a route the decoder does not read
// (gateCallerRuleLate).
func (s *server) gateUploadActor(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		caller, _, ok := s.admittedCaller(w, r)
		if !ok {
			return
		}
		if !credentialProvesSession(caller) {
			next(w, r)
			return
		}
		if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType != "application/json" {
			next(w, r)
			return
		}
		if supplied, read := uploadActor(r); read {
			if _, err := bearerSessionActor(r, caller, supplied); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
		}
		next(w, r)
	}
}

// bodyActor is the writer a JSON body names in its actor member, nil where it names none, for the
// late part of a caller rule (gateCallerRuleLate). On a route the decoder reads it is read from
// the body's bytes the decoder kept (v2Request.raw), which it has decoded already. On every other
// route a request that sends no body, where the route's body is optional (optional, as
// decodeOptionalJSON reads it), names none; any other body is read here whole, within the route's
// body bound limit (readBounded), its actor is decoded as decodeJSON decodes a body
// (readJSONBody), and the bytes are put back as r.Body for the handler, which decodes the whole
// body itself, as readV2Body puts them back for the keyed layer: a body this cannot read is
// answered as decodeJSON answers it, 415 for one that is no JSON, 400 INVALID_JSON, and the
// route's 413 among them. ok is false once it has written that answer.
func (s *server) bodyActor(w http.ResponseWriter, r *http.Request, limit routeBodyLimit, optional bool) (supplied *model.Actor, ok bool) {
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if decoded, read := decodedV2(r); read && decoded.bodyRead {
		if len(decoded.raw) > 0 {
			if err := json.Unmarshal(decoded.raw, &body); err != nil {
				s.writeHandlerError(w, r, errorf(apicode.InvalidJSON, "invalid JSON body: %v", err))
				return nil, false
			}
		}
		return body.Actor, true
	}
	if optional && r.ContentLength == 0 {
		return nil, true
	}
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return nil, false
	}
	data, err := readBounded(r, limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if _, err := readJSONBody(r, &body, limit.Bytes, limit.TooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return body.Actor, true
}

// uploadActor is the actor member of a JSON upload's body, nil where it names none, for the late
// part of callerOwnSession (gateCallerRuleLate), read within the bound of a JSON body
// (maxJSONRequestBytes): at most one byte past that bound is read, and put back in front of the
// rest of r.Body, which stays unread for the layers behind, the keyed layer's spool among them.
// read is false for a body longer than the bound, and for one that is no JSON object: the handler
// reads the whole upload and refuses what it holds as it always did (jsonArtifactUpload), the
// writer's mismatch included (requireActor). A body that declares a length past the bound
// (Content-Length) is not read at all, so a client that waits on Expect: 100-continue is sent no
// 100 Continue for a body the route's limit then refuses.
func uploadActor(r *http.Request) (supplied *model.Actor, read bool) {
	if r.ContentLength > maxJSONRequestBytes {
		return nil, false
	}
	head, err := io.ReadAll(io.LimitReader(r.Body, maxJSONRequestBytes+1))
	r.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(head), r.Body), r.Body}
	if err != nil || int64(len(head)) > maxJSONRequestBytes {
		return nil, false
	}
	var body struct {
		Actor *model.Actor `json:"actor"`
	}
	if json.Unmarshal(head, &body) != nil {
		return nil, false
	}
	return body.Actor, true
}

// refuseCaller answers a caller the rule refuses for its kind with the rule's code (refusalCode)
// and the message of its kind (callerKindFacts): its own writer where the message names a value
// of the route or the request, and otherwise its message.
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
func refuseRemovalOfAnotherSession(_ *server, w http.ResponseWriter, r *http.Request, _ callerRule) {
	refuseMissingScope(w, r, model.ScopePerson, fmt.Sprintf(
		"a session may remove only its own subscription; removing session %s's needs the %s scope",
		r.PathValue("session_id"), model.ScopePerson))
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
// callerRoleHolderDaemon, the publication of the issue's role holders, and callerLegionDaemon, the
// writes of its step records, their ratings, experiments and commits, and its plans, naming the
// record the rule states (callerRule.Record) and whose.
func (s *server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule callerRule) {
	key := r.PathValue("key")
	daemon := legionDaemonSessionOf(key)
	switch {
	case rule.Kind == callerRoleHolderDaemon:
		writeError(w, r, rule.refusalCode(), fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, legionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	default:
		writeError(w, r, rule.refusalCode(), fmt.Sprintf(
			"only a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
			rule.Record, key, daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	}
}

// socketGate is the caller gate of the socket socketMounts declares at pattern, by its rule: the
// document socket's, which admits a person at a browser alone and refuses as service, the document
// service register mounts it for, refuses a sign-in (gateBrowserCaller), and the live socket's,
// which is a row's early gate, its scope part and the rest (gateCallerScopes, gateCallerRule),
// with the socket's own declaration. The live socket's chain runs it behind the limited-token
// gate, as a row's does, and names no service.
func (s *server) socketGate(pattern string, service documentSocket, next http.HandlerFunc) http.HandlerFunc {
	socket := declaredSocket(pattern)
	if socket.Caller.Kind == callerBrowser {
		if service == nil {
			panic("api: the socket " + pattern + " admits a person at a browser, and no document service serves it")
		}
		return s.gateBrowserCaller(service, next)
	}
	route := apiRoute{routeRow: routeRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}
	return s.gateCallerScopes(route, s.gateCallerRule(route, next))
}

// gateBrowserCaller is callerBrowser's gate on the document socket, ahead of the sight gate and the
// document check. It admits a request the deployment's sign-in (Deps.Identity) reads as a person,
// which is a sign-in cookie or an Identity-Aware Proxy assertion, and refuses every other as the
// document service refuses a sign-in that does not resolve (documentSocket.RefuseSignIn: 401, or
// 503 where the sign-in issuer could not be asked), a bearer token among them, since the document
// service reads no bearer; a deployment with no Identity signs nobody in. The chain has no
// decideBrokerToken, so the gate reads no token: a DPoP proof the request carries is never spent
// here. The login it admitted rides the request (admittedLogin), so the sight gate and the document
// check behind it read the sign-in no second time.
func (s *server) gateBrowserCaller(service documentSocket, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		login, err := "", error(identity.ErrNoIdentity)
		if s.deps.Identity != nil {
			login, err = s.deps.Identity.Login(r)
		}
		if err != nil {
			service.RefuseSignIn(w, err)
			return
		}
		next(w, r.WithContext(context.WithValue(r.Context(), admittedLoginKey{}, login)))
	}
}

// admittedLoginKey carries the login the document socket's gate admitted a request as
// (gateBrowserCaller).
type admittedLoginKey struct{}

// admittedLogin is the person the document socket's gate admitted r as. ok is false for a request
// that never passed that gate.
func admittedLogin(r *http.Request) (login string, ok bool) {
	login, ok = r.Context().Value(admittedLoginKey{}).(string)
	return login, ok
}
