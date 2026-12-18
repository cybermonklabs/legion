package api

// route_callers.go is who may call each route: the caller rule every row of the route table and
// each socket beside it declares (routeDecl.Caller, routeRow.Caller, socketMounts), and the
// router's enforcement of the rule. register refuses a table in which a route or a socket states
// no rule (callerRuleRefusals), and holds every request to its route's rule before the route's
// handler runs: the early part, which reads the caller's credential alone, outside every layer
// that reads the request's query, body or path ids (gateCallerRule, and each socket's gate,
// socketGate), and the late part, of the rules whose refusal waits for the body or for the
// project check: those that judge a writer a body names, once the body is read, the results
// token's and a follower's (gateCallerRuleLate). No handler refuses a caller for its route's
// rule again: each layer and handler behind the gate reads the caller it admitted
// (admittedCaller). A handler still builds the actor it records (actingPerson, requireActor,
// bearerSessionActor, goingAsker), and still makes each check that reads a value of the request
// or a row it loaded: a scope that one value of a request needs (an authority rule of
// gateV2Authorities, refuseP0WithoutScope), the project an issue create or a going request names
// in its body, an ask's kind, a delivery attempt's session, a controller binding's null session.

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
	// callerBearer admits a bearer token only, refusing a person at a browser with the rule's
	// Refusal.
	callerBearer
	// callerBrowser admits a person at a browser: a sign-in cookie or an Identity-Aware Proxy
	// assertion. A row of the table that states it refuses every other credential with the rule's
	// Refusal (gateCallerRule); the document socket's gate refuses one as the document service
	// refuses a sign-in that does not resolve (gateBrowserCaller).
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
	// hold an issue's roles; it differs from that rule in the refusal's message alone, which names
	// the publication rather than a record (refuseNotTheDaemon).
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
	// request, whose run is read back by its author alone (goingAsker).
	callerAuthor
	// callerFollower is the rule of an ask's followers and a comment thread's: it admits a person,
	// at a browser or on a credential that holds person, for any session, and every other
	// credential for the session its path names alone, refusing the rest with the rule's Refusal,
	// FOLLOWER_FORBIDDEN (gateCallerRuleLate). Its routes write an ask's or a thread's followers,
	// not the rows of one session, so it is no callerOwnSession rule.
	callerFollower
	// callerProjectRepositoryReader admits a verified service-account token that acts for no
	// person and whose subject Deps.ProjectRepositoryReaders (DISPATCH_PROJECT_REPOSITORY_READERS)
	// names (readsProjectRepositories), refusing every other credential with the rule's Refusal,
	// PROJECT_REPOSITORY_READER_REQUIRED. It is the rule of the read of a project's repositories,
	// which the secrets broker makes with its own workload's token.
	callerProjectRepositoryReader
)

// String is the kind's name as this file declares it.
func (kind callerKind) String() string {
	switch kind {
	case callerUndeclared:
		return "callerUndeclared"
	case callerNone:
		return "callerNone"
	case callerSignedIn:
		return "callerSignedIn"
	case callerBearer:
		return "callerBearer"
	case callerBrowser:
		return "callerBrowser"
	case callerPerson:
		return "callerPerson"
	case callerPersonApprove:
		return "callerPersonApprove"
	case callerOwnSession:
		return "callerOwnSession"
	case callerLegionDaemon:
		return "callerLegionDaemon"
	case callerRoleHolderDaemon:
		return "callerRoleHolderDaemon"
	case callerResultsToken:
		return "callerResultsToken"
	case callerAuthor:
		return "callerAuthor"
	case callerFollower:
		return "callerFollower"
	case callerProjectRepositoryReader:
		return "callerProjectRepositoryReader"
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

// callerRule is who may call a route: the kind of caller it admits, and, where the code a refused
// caller gets depends on the route rather than on the kind (a bearer route, a browser's row, a
// Legion daemon's route, a results token's route, an author's route, a follower's route and the
// project repositories' reader's route), that code.
type callerRule struct {
	Kind    callerKind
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
// kind. The caller gate enforces them (gateCallerRule), and GET /api/v1, GET /api/v2, the OpenAPI
// documents and `envoy-dispatch routes` list them.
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

// callerRuleRefusals names, sorted, each route of the table and each socket of sockets whose
// caller rule register cannot mount: one that states no rule (callerUndeclared) or a kind this
// file does not declare; a callerBearer, callerLegionDaemon, callerRoleHolderDaemon,
// callerResultsToken, callerAuthor, callerFollower or callerProjectRepositoryReader rule, or a
// callerBrowser rule of a route of the table, that names no Refusal, the code such a route gives
// the caller it refuses (the document socket's callerBrowser refuses as the document service
// does, gateBrowserCaller); a callerLegionDaemon rule that names no Record, the record its
// refusal names; and a write into the rows of the one session its path names
// (addressesOneSession) whose rule is neither callerOwnSession, which holds that session to the
// one the credential proved, nor callerPerson or callerPersonApprove, the person's own writes
// into another session. It also
// names a rule whose gate reads a path value the route's pattern does not hold (a Legion daemon's
// rule, which reads the issue's {key}, and the follower rule, which reads {session_id}), a
// callerOwnSession rule on a route that writes into no one session its path names, which would
// hold no session, and a route that admits no credential and still states an authority rule or
// takes an idempotency key, each of which reads the caller the gate admitted where no gate runs.
// register refuses to mount a table this names anything for, so a route or a socket added later
// is mounted only once its declaration says who may call it.
func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule, row bool) {
		switch {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case rule.Kind > callerProjectRepositoryReader:
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+", which is no kind route_callers.go declares")
		case refusesWithItsOwnCode(rule.Kind, row) && rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+
				" and names no Refusal, the code the route gives a caller the rule refuses")
		case rule.Kind == callerLegionDaemon && rule.Record == "":
			refused = append(refused, name+": its caller rule is callerLegionDaemon and names no Record, the record its refusal names")
		}
	}
	for _, route := range routes {
		name := route.Method + " " + route.Pattern
		refuse(name, route.Caller, true)
		switch route.Caller.Kind {
		case callerOwnSession, callerPerson, callerPersonApprove:
		default:
			if addressesOneSession(route) {
				refused = append(refused, name+": writes into the session its path names, and its caller rule is "+
					route.Caller.Kind.String()+", which holds no session: state callerOwnSession, or callerPerson for a person's write into another session")
			}
		}
		switch kind := route.Caller.Kind; {
		case (kind == callerLegionDaemon || kind == callerRoleHolderDaemon) && !strings.Contains(route.Pattern, "{key}"):
			refused = append(refused, name+": its caller rule is "+kind.String()+", which reads the issue's {key}, and its path names none")
		case kind == callerFollower && !strings.Contains(route.Pattern, "{session_id}"):
			refused = append(refused, name+": its caller rule is callerFollower, which reads {session_id}, and its path names none")
		case kind == callerOwnSession && !addressesOneSession(route):
			refused = append(refused, name+": its caller rule is callerOwnSession, and it writes into no one session its path names, so the rule holds no session")
		case kind == callerNone && (len(route.Authorities) > 0 || keyedMethod(route)):
			refused = append(refused, name+": its caller rule is callerNone, which admits no credential, and it states an authority rule or takes an idempotency key, which read the caller")
		}
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller, false)
	}
	sort.Strings(refused)
	return refused
}

// refusesWithItsOwnCode is whether a rule of kind gives the caller it refuses its route's own code
// (callerRule.Refusal), which callerRuleRefusals then requires the declaration to name: a
// callerBrowser rule does on a row of the table (row), and refuses as the document service does on
// the document socket.
func refusesWithItsOwnCode(kind callerKind, row bool) bool {
	switch kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon, callerResultsToken, callerAuthor, callerFollower, callerProjectRepositoryReader:
		return true
	case callerBrowser:
		return row
	}
	return false
}

// socketMounts is the declaration of each socket register mounts beside the route table, at its
// whole pattern: GET /ws/live, which a browser sign-in or a bearer token opens, and GET
// /ws/doc/{room}, which only a person at a browser opens. register mounts each behind the gate its
// rule names (socketGate). Handler is the server's method that serves a socket; the document
// socket has none, since the document service serves it.
var socketMounts = []routeDecl{
	{Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).serveLiveSocket},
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

// gateCallerRule is the early part of the route's caller rule, the one place the router holds a
// request to who may call its route. routeHandler wraps every row of the table in it, inside the
// limited-token gate (refuseLimitedToken), which answers a limited credential first, and outside
// every layer that reads the request's query, body or path ids: the as_of gate, the decoder, the
// stored-text check, the id resolver, the write checks, the keyed layer and the handler. So a
// caller the rule does not admit is refused whatever else its request holds, costs no lookup of an
// id and reads no body, and claims no idempotency key, so the person who ticks a scope back is
// not answered a stored refusal under the same key. It reads the caller optionalActor resolves,
// once, and carries the caller it admits on the context to every layer behind it
// (resolvedCallerKey), which each of them reads (admittedCaller). By the rule's kind:
//
//   - callerNone admits every caller, so the gate is not mounted.
//   - On every other kind a caller that resolves to nobody is refused as writeAuthenticationError
//     answers it: 401 NO_IDENTITY for a request with no credential, the credential's own refusal
//     for one that does not resolve (an unknown or revoked token, a broker token that names no
//     session), and 503 SIGNIN_UNAVAILABLE for a person whose confirmation could not be renewed.
//   - callerSignedIn admits every caller that resolves.
//   - callerBearer refuses a person at a browser (a sign-in cookie or an Identity-Aware Proxy
//     assertion: a request that presents no Authorization header) with the rule's Refusal.
//   - callerBrowser, on a row, refuses every credential but a person at a browser with the rule's
//     Refusal. The one socket whose rule it is has a gate of its own (socketGate,
//     gateBrowserCaller).
//   - callerPerson and callerPersonApprove refuse a credential that does not hold a scope the rule
//     implies (callerRule.scopes), the first in that order, 403 OAUTH_SCOPE_REQUIRED under the
//     challenge RFC 6750 section 3.1 gives it (refuseMissingScope).
//   - callerOwnSession refuses, on a write to the rows of the one session its path names
//     (addressesOneSession), a credential that proved a session other than that one, 403
//     SESSION_SCOPE (refusesSessionOtherThanProved), reading the path value as it was sent, before
//     anything looked it up. A credential that proves no session, a cookie or a personal token,
//     names the session it writes as in its body, and the route judges that.
//   - callerFollower is held by the late part alone: its routes write an ask's or a comment
//     thread's followers, not the rows of one session.
//   - callerLegionDaemon and callerRoleHolderDaemon refuse a credential that holds person with the
//     rule's Refusal: a person at a browser, a personal token, a broker token that acts for its
//     person. No such credential writes an issue's records as its daemon, whatever session its
//     body names (isIssueDaemon). Every other credential is judged by the actor its body names,
//     once the body is read (gateCallerRuleLate).
//   - callerResultsToken admits every caller that resolves here. The late part refuses every
//     credential but a CI job's results token, once the project check has answered
//     (gateCallerRuleLate).
//   - callerAuthor refuses a credential that names no author (graphstore.ProvesAuthor) with the
//     rule's Refusal: the deployment's shared token, which names nobody. The refusal comes before
//     anything is recorded, so no run of a going request is stored and no quota is spent on an
//     answer that nobody could read.
//   - callerProjectRepositoryReader refuses every credential but a verified service-account token
//     that acts for no person and whose subject Deps.ProjectRepositoryReaders names
//     (readsProjectRepositories), with the rule's Refusal.
func (s *server) gateCallerRule(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	if rule.Kind == callerNone {
		return next
	}
	// The closure keeps the few fields it reads, not the route: apiRoute is large, and a closure
	// that held it would copy it to the heap for every route the table mounts.
	scopes, method, pattern := rule.scopes(), route.Method, route.Pattern
	sessionPath := ""
	if rule.Kind == callerOwnSession && addressesOneSession(route) {
		sessionPath = route.SessionPath
	}
	return func(w http.ResponseWriter, r *http.Request) {
		actor, human, err := s.optionalActor(r)
		if err != nil {
			s.writeAuthenticationError(w, r, err)
			return
		}
		switch rule.Kind {
		case callerBearer:
			if human {
				writeError(w, r, rule.Refusal, bearerRefusalMessage(rule.Refusal))
				return
			}
		case callerBrowser:
			if !human {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
		case callerPerson, callerPersonApprove:
			for _, scope := range scopes {
				if !actor.Credential.Holds(scope) {
					refuseMissingScope(w, r, scope, fmt.Sprintf(
						"this request's credential does not hold the %s scope, which this route requires", scope))
					return
				}
			}
		case callerOwnSession:
			if sessionPath != "" && s.refusesSessionOtherThanProved(w, r, method, pattern, r.PathValue(sessionPath)) {
				return
			}
		case callerLegionDaemon, callerRoleHolderDaemon:
			if actor.Credential.Holds(model.ScopePerson) {
				s.refuseNotTheDaemon(w, r, rule)
				return
			}
		case callerAuthor:
			if !graphstore.ProvesAuthor(actor.Recorded()) {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
		case callerProjectRepositoryReader:
			if !readsProjectRepositories(actor, s.deps.ProjectRepositoryReaders) {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
		}
		next(w, r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human})))
	}
}

// admittedCaller is the caller the route's caller gate admitted: the actor its credential resolved
// to, and whether that is a person at a browser. The gate carries it on the request to every layer
// behind it (resolvedCallerKey: gateCallerRule, on a row of the table and on the live socket,
// which socketGate mounts it on), so each layer and handler behind the gate reads the caller here
// and resolves no credential of its own. A request that reaches it with no caller on it, or with a
// caller whose credential did not resolve, never passed the gate: the code that reads it is mounted
// where no gate runs ahead of it, which is the server's own fault, so it is answered 500 through
// writeHandlerError and ok is false, never a refusal a caller could act on.
func (s *server) admittedCaller(w http.ResponseWriter, r *http.Request) (actor model.Actor, human, ok bool) {
	caller, carried := r.Context().Value(resolvedCallerKey{}).(resolvedCaller)
	if !carried || caller.err != nil {
		s.writeHandlerError(w, r, errors.New("admittedCaller: the request reached a layer behind the caller gate with no caller the gate admitted"))
		return model.Actor{}, false, false
	}
	return caller.actor, caller.human, true
}

// gateCallerRuleLate is the late part of the route's caller rule: the part of the two Legion
// daemon rules and of callerOwnSession that judges the writer a body names, which runs once the
// body is read and before the handler, and the results token's rule and the follower rule,
// which wait for the project check. routeHandler wraps every row in it after the body is read
// where the decoder reads it (readV2Body, gateV2Authorities), inside the project check
// (withinProjectScope), and outside the keyed layer and the upload's spool, so a writer it refuses
// claims no idempotency key; every other rule returns next unwrapped. The caller is the one the
// early part admitted (admittedCaller), and the actor is the body's actor member (bodyActor).
//
// The results token's rule and the follower rule refuse a caller its credential, or its own
// session against the path's, already tells apart, but they run here and not in the early gate
// because the project check answers first: a credential that names another project than the
// path's object is answered 403 PROJECT_SCOPE before the rule judges it, so no answer to a valid
// request changes. The early gate cannot tell that credential apart without the path's project,
// which the project check reads. By the rule's kind:
//
//   - callerLegionDaemon and callerRoleHolderDaemon build the actor the write records from the
//     caller and that member as the handler builds it (recordedActor, which requireActor runs),
//     and answer its refusal as they answer it: 400 ACTOR_KIND for a credential that proves no
//     session and a body that names none, 403 ACTOR_SESSION_MISMATCH for a body naming a writer
//     other than the session the credential proved. Each then refuses with the rule's Refusal an
//     actor that is no writer of the records of the path's issue (isIssueDaemon).
//   - callerResultsToken refuses every credential but a CI job's results token, one that names the
//     run it was minted for (model.Credential.ResultsOnly and CI), with the rule's Refusal. It
//     reads no body.
//   - callerFollower admits a person at a browser and a credential that holds person, for any
//     session. Every other credential acts as the session bearerSessionActor names, the one its
//     broker token proved, else the one its body's actor names, read as the handler reads it
//     (bodyActor, which answers a /api/v1 body that is no JSON 415 as decodeJSON does). It refuses
//     that session, when it is not the session the path names, with the rule's Refusal, and leaves
//     bearerSessionActor's own refusal (400 ACTOR_KIND, 403 ACTOR_SESSION_MISMATCH) to the
//     handler, which answers the ask or the comment the path names first.
//   - callerOwnSession, on any other /api/v1 route, refuses a credential that proved a session and
//     a JSON body whose actor names another writer, 403 ACTOR_SESSION_MISMATCH
//     (bearerSessionActor). The sessions a /api/v2 body names are gateV2Authorities'
//     (sessionAddressing). An upload sent as a multipart form, or as any body the upload reads as
//     no JSON, is left to the handler: the upload's reader reads the actor of a form from its part,
//     and the handler refuses the same mismatch as it builds the actor (requireActor).
func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	// The closures keep the body bound alone, not the route (gateCallerRule says why).
	limit := route.BodyLimit
	switch rule := route.Caller; {
	case rule.Kind == callerLegionDaemon, rule.Kind == callerRoleHolderDaemon:
		return func(w http.ResponseWriter, r *http.Request) {
			supplied, ok := s.bodyActor(w, r, limit)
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
				s.refuseNotTheDaemon(w, r, rule)
				return
			}
			next(w, r)
		}
	case rule.Kind == callerResultsToken:
		return func(w http.ResponseWriter, r *http.Request) {
			caller, _, ok := s.admittedCaller(w, r)
			if !ok {
				return
			}
			if credential := caller.Credential; credential == nil || !credential.ResultsOnly || credential.CI == nil {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
			next(w, r)
		}
	case rule.Kind == callerFollower:
		return func(w http.ResponseWriter, r *http.Request) {
			caller, human, ok := s.admittedCaller(w, r)
			if !ok {
				return
			}
			if human || caller.Credential.Holds(model.ScopePerson) {
				next(w, r)
				return
			}
			supplied, ok := s.bodyActor(w, r, limit)
			if !ok {
				return
			}
			acting, err := bearerSessionActor(r, caller, supplied)
			if err == nil && acting.ID != strings.TrimSpace(r.PathValue("session_id")) {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
			next(w, r)
		}
	case rule.Kind == callerOwnSession && !route.decoded():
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
			supplied, ok := s.bodyActor(w, r, limit)
			if !ok {
				return
			}
			if _, err := bearerSessionActor(r, caller, supplied); err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			next(w, r)
		}
	}
	return next
}

// bodyActor is the writer a JSON body names in its actor member, nil where it names none, for the
// late part of a caller rule (gateCallerRuleLate). On a route the decoder reads it is read from
// the body's bytes the decoder kept (v2Request.raw), which it has decoded already. On every other
// route the body is read here whole, within the route's body bound limit (readBounded), its actor is
// decoded as decodeJSON decodes a body (readJSONBody), and the bytes are put back as r.Body for the
// handler, which decodes the whole body itself, as readV2Body puts them back for the keyed layer:
// a body this cannot read is answered as decodeJSON answers it, 415 for one that is no JSON, 400
// INVALID_JSON, and the route's 413 among them. ok is false once it has written that answer.
func (s *server) bodyActor(w http.ResponseWriter, r *http.Request, limit routeBodyLimit) (supplied *model.Actor, ok bool) {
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

// bearerRefusalMessage is the message of the 403 a callerBearer route answers a person at a
// browser with, by the rule's Refusal.
func bearerRefusalMessage(refusal apicode.Code) string {
	switch refusal {
	case apicode.AcceptForbidden:
		return "accept requires an agent bearer token"
	case apicode.HandoffForbidden:
		return "a handoff is written by an agent session under a bearer token, naming itself in actor"
	case apicode.ReplyForbidden:
		return "reply requires an agent bearer token"
	}
	return "this route takes an agent's bearer token, and this request presents a person's sign-in"
}

// ruleRefusalMessage is the message of the 403 a callerBrowser row, a callerResultsToken rule, a
// callerAuthor rule, a callerFollower rule and a callerProjectRepositoryReader rule answer a
// caller they do not admit with, by the rule's Refusal.
func ruleRefusalMessage(refusal apicode.Code) string {
	switch refusal {
	case apicode.BrowserSignInRequired:
		return "this route answers a person's browser sign-in alone, and this request's credential is no browser sign-in"
	case apicode.ResultsScopeRequired:
		return "only a CI job's results token writes the result of a spec check, and this request's credential is not one"
	case apicode.GoingAskerNamesNobody:
		return "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload"
	case apicode.FollowerForbidden:
		return "a session may follow or unfollow only itself; acting for another session needs the person scope"
	case apicode.ProjectRepositoryReaderRequired:
		return "only a verified service-account token whose subject DISPATCH_PROJECT_REPOSITORY_READERS lists reads a project's repositories"
	}
	return "this route's caller rule does not admit this request's credential"
}

// refuseNotTheDaemon answers a writer of a Legion daemon's route that is no writer of the records
// of the issue its path names, with the rule's Refusal, by the rule's kind: callerRoleHolderDaemon,
// the publication of the issue's role holders, and callerLegionDaemon, the writes of its step
// records, their ratings, experiments and commits, and its plans, naming the record the rule
// states (callerRule.Record) and whose.
func (s *server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule callerRule) {
	key := r.PathValue("key")
	daemon := legionDaemonSessionOf(key)
	switch {
	case rule.Kind == callerRoleHolderDaemon:
		writeError(w, r, rule.Refusal, fmt.Sprintf(
			"only a Legion daemon names the sessions that hold the roles of %s: the daemon of project %s, as session %s on a credential that acts for no person or on its own broker token, which holds %s and proves that session, or another project's daemon, as session legion-daemon:<P> with a broker token that holds %s, names P and proves that session.",
			key, legionProjectOf(key), daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	default:
		writeError(w, r, rule.Refusal, fmt.Sprintf(
			"only a Legion daemon writes %s of %s: the session %s, on a credential that acts for no person or on the daemon's own broker token, which holds %s and proves that session, or the session legion-daemon:<P> of another project's daemon whose broker token holds %s, names P and proves that session",
			rule.Record, key, daemon, model.ScopeLegionStatus, model.ScopeLegionStatus))
	}
}

// socketGate is the caller gate of the socket socketMounts declares at pattern, by its rule: the
// document socket's, which admits a person at a browser alone (gateBrowserCaller), and the live
// socket's, which is a row's gate (gateCallerRule) with the socket's own declaration. The live
// socket's chain runs it behind the limited-token gate, as a row's does. register mounts the
// document socket only where the document service serves it (documentSocket), so that is the
// service whose refusal the document socket's gate answers.
func (s *server) socketGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	socket := declaredSocket(pattern)
	if socket.Caller.Kind == callerBrowser {
		service, serves := s.deps.Docs.(documentSocket)
		if !serves {
			panic("api: the socket " + pattern + " admits a person at a browser, and no document service serves it")
		}
		return s.gateBrowserCaller(service, next)
	}
	return s.gateCallerRule(apiRoute{routeRow: routeRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}, next)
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
