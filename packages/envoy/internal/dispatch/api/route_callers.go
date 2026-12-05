package api

// route_callers.go is who may call each route: the caller rule
// every row of the route table and each socket beside it declares (routeDecl.Caller,
// routeRow.Caller), the sockets' own declarations (socketMounts), and the router's enforcement of
// the rule. register refuses a table in which a route or a socket states no rule
// (callerRuleRefusals), and holds every request to its route's rule before the route's handler
// runs: the early part, which reads the caller's credential alone, outside every layer that reads
// the request's query, body or path ids (gateCallerRule, and each socket's gate, socketGate), and
// the late part, inside the project check, of the rules whose refusal waits for it: those that
// judge a writer a body names, once the body is read, the results token's and a follower's
// (gateCallerRuleLate). No handler refuses a caller for its route's rule again: each layer and
// handler behind the gate reads the caller it admitted (admittedCaller). A handler still builds
// the actor it records (actingPerson, requireActor, bearerSessionActor, goingAsker), and still
// makes each check that reads a value of the request or a row it loaded: a scope that one value of
// a request needs (requireActingPerson, an authority rule of gateV2Authorities), the project an
// issue create or a going request names in its body, an ask's kind, a delivery attempt's session.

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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// callerKind is the kind of caller a route admits. Its zero value, callerUndeclared, is a route
// that states no rule. TestEveryRouteDeclaresWhoMayCallIt fails for every row and socket that
// states none.
type callerKind uint8

const (
	// callerUndeclared is the zero value: the route states no rule.
	callerUndeclared callerKind = iota
	// callerNone admits a request with no credential.
	callerNone
	// callerSignedIn admits a browser sign-in or a bearer token.
	callerSignedIn
	// callerBearer admits a bearer token only.
	callerBearer
	// callerBrowser admits a person at a browser: a sign-in cookie or an Identity-Aware Proxy
	// assertion.
	callerBrowser
	// callerPerson admits a credential that holds the scope person.
	callerPerson
	// callerPersonApprove admits a credential that holds the scopes person and approve.
	callerPersonApprove
	// callerOwnSession admits the caller's own session: a credential that proved a session is held
	// to the session the path names (refusesSessionOtherThanProved), and to the sessions and the
	// actor its body names once the body is read (gateV2Authorities, gateCallerRuleLate).
	callerOwnSession
	// callerLegionDaemon admits the Legion daemon, as isIssueDaemon decides it, to write the record
	// its rule names (callerRule.Record): an issue's step records and their ratings, experiments
	// and commits, and its plans.
	callerLegionDaemon
	// callerRoleHolderDaemon admits the Legion daemon to publish the sessions that hold an issue's
	// roles: the daemon callerLegionDaemon admits, and, with Deps.LegionStatusScope on, a daemon's
	// own broker token alone (roleHoldersDaemonProven).
	callerRoleHolderDaemon
	// callerResultsToken admits a CI job's results token: a credential the secrets broker minted
	// for one GitHub Actions run (model.Credential.ResultsOnly), which names that run
	// (model.Credential.CI). It is the rule of the route the job writes the result of a check of
	// the spec files with (recordSpecCheckResult).
	callerResultsToken
	// callerAuthor admits a credential that names an author: a session, a person or a workload,
	// as graphstore.ProvesAuthor decides it. That rule lives beside the store that records an
	// author, and every author-private read of the graph asks it too, in Go and in SQL
	// (graphstore.AuthorIsSQL), so a credential this rule refuses, the deployment's shared token,
	// is the credential those reads call nobody: what it wrote would be nobody's to read. It is the
	// rule of a going request, whose run is read back by its author alone (goingAsker).
	callerAuthor
	// callerFollower is the rule of an ask's followers and a comment thread's: it admits a person,
	// at a browser or on a credential that holds person, for any session, and every other
	// credential for the session its path names alone, refusing the rest with the rule's Refusal,
	// FOLLOWER_FORBIDDEN (gateCallerRuleLate). Its routes write an ask's or a thread's followers,
	// not the rows of one session, so it is no callerOwnSession rule, and a route that states it
	// with no Refusal is refused at register (refusesWithItsOwnCode).
	callerFollower
	// callerAccessAccount admits a verified service account that Deps.AccessAccounts lists, and
	// no other credential, refusing every other caller with the rule's Refusal,
	// ACCESS_ACCOUNT_REQUIRED (isAccessAccount). It is the rule of the access answers the secrets
	// broker reads with its own workload's token.
	callerAccessAccount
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
	case callerAccessAccount:
		return "callerAccessAccount"
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

// callerRule is who may call a route: the kind of caller it admits, and, where the code a refused
// caller gets depends on the route rather than on the kind (a bearer route, a Legion daemon's
// route, a results token's route, an author's route, a follower's route and an access answer's
// route), that code.
type callerRule struct {
	Kind    callerKind
	Refusal apicode.Code
	// Record is the record a callerLegionDaemon route writes, as its refusal of a writer that is no
	// daemon of the issue names it: "a step record", "a plan" (refuseNotTheDaemon).
	Record string
}

// auth is who may call the route as the route indexes (GET /api/v1, GET /api/v2) and the OpenAPI
// documents' x-auth name it: public for callerNone, bearer for callerBearer and
// callerAccessAccount, and any for every other kind.
func (rule callerRule) auth() string {
	switch rule.Kind {
	case callerNone:
		return "public"
	case callerBearer, callerAccessAccount:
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
// `approve` and calls only the routes that state ApproveOnly; a confirmed box sign-in's token,
// which holds `person` and `approve` (brokerSignInApproveScopes) and is refused 403
// BROWSER_SIGN_IN_REQUIRED on the routes that create or approve a credential (CreatesCredential,
// refuseLimitedToken); and a Dispatch sign-in's token, which holds the ones of `person` and `p0`
// its person approved; no other broker-issued token holds `p0`. The shared token, a pod's
// service-account token, a project-scoped session's token and a broker-issued token that names a
// service and no person hold none of them.
//
// The scope `read` a read-only token holds is never one of these: a scope here is one the caller
// must hold, and no person holds that one. The routes such a credential may call are the GET
// routes whose declarations class them as reads (Read), which its own gate reads
// (refuseLimitedToken). The scope `results` a results token holds is never one of these either:
// the routes that token may call are the routes that state ResultsScope, which the same gate
// reads.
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
// caller rule register cannot mount: one that states no rule (callerUndeclared); a callerBearer,
// callerLegionDaemon, callerRoleHolderDaemon, callerResultsToken, callerAuthor, callerFollower or
// callerAccessAccount rule that names no Refusal, the code such a route gives the caller it
// refuses; a callerLegionDaemon rule that names no Record, the record its refusal names; and a
// route of the table whose rule is callerBrowser, which only a socket's gate serves (socketGate,
// gateBrowserCaller): the caller gate of a row has no part for it. register refuses to mount a
// table this names anything for, so a route or a socket added later is mounted only once its
// declaration says who may call it.
func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule, row bool) {
		switch {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case refusesWithItsOwnCode(rule.Kind) && rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+
				" and names no Refusal, the code the route gives a caller the rule refuses")
		case rule.Kind == callerLegionDaemon && rule.Record == "":
			refused = append(refused, name+": its caller rule is callerLegionDaemon and names no Record, the record its refusal names")
		case row && rule.Kind == callerBrowser:
			refused = append(refused, name+": its caller rule is callerBrowser, which only a socket's gate serves (gateBrowserCaller)")
		}
	}
	for _, route := range routes {
		refuse(route.Method+" "+route.Pattern, route.Caller, true)
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller, false)
	}
	sort.Strings(refused)
	return refused
}

// refusesWithItsOwnCode is whether a rule of kind gives the caller it refuses its route's own code
// (callerRule.Refusal), which callerRuleRefusals then requires the declaration to name.
func refusesWithItsOwnCode(kind callerKind) bool {
	switch kind {
	case callerBearer, callerLegionDaemon, callerRoleHolderDaemon, callerResultsToken, callerAuthor, callerFollower, callerAccessAccount:
		return true
	}
	return false
}

// docSocketPattern is the path of the document socket, which register mounts beside the table when
// the document service serves HTTP (Deps.Docs).
const docSocketPattern = "/ws/doc/{room}"

// socketMounts is the declaration of each socket register mounts beside the route table, at its
// whole pattern: GET /ws/live, which a browser sign-in or a bearer token opens, and GET
// /ws/doc/{room}, which only a person at a browser opens. register mounts each from here, behind
// the gate its rule names (socketGate). Handler is the server's method that serves a socket; the
// document socket has none, since the document service serves it. The live socket's OwnerRules are
// what its server and the views it starts on its request's context reach (liveSocketHandler,
// socketHandlersInSource): the backlink counts, whose document arms call the two arms of
// graph_edges (refs.BacklinkCounts).
var socketMounts = []routeDecl{
	{
		Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).serveLiveSocket,
		OwnerRules: []store.OwnerRule{store.OwnerLookupDocumentAnchoredAsks, store.OwnerLookupDocumentAnchoredComments},
	},
	{Method: http.MethodGet, Pattern: docSocketPattern, Caller: callerRule{Kind: callerBrowser}},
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

// The layers of a route's chain that make owner operations of their own, outside the route's
// handler (layerOwnerRules).
const (
	// projectScopeLayer is the project check of a write (withinProjectScope), whose resolvers read
	// the project a write's target belongs to as the owner (ownerProject).
	projectScopeLayer = "withinProjectScope"
	// brokerTokenLayer is the decision of a presented broker token (decideBrokerToken), which ties
	// the session the token proves to its person (access.TieSession).
	brokerTokenLayer = "decideBrokerToken"
)

// layerOwnerRules is the owner rules of each layer of a route's chain that makes owner operations
// of its own, outside every route's handler, by the layer's name: the project check's resolvers
// (store.OwnerProjectOf), which answer a hidden target as a missing one, and the broker token's
// session tie (store.OwnerSessionTie). A layer is no handler, so no route's declaration names
// them: the layer names its own rules here, once, and runs its owner operations under them
// (withLayerOwnerRules), and a route's handler runs under its declaration's alone
// (withRouteOwnerRules). TestOwnerReadsAreTheListedRules reads the rules from the declarations and
// from here.
var layerOwnerRules = map[string][]store.OwnerRule{
	projectScopeLayer: {store.OwnerProjectOf},
	brokerTokenLayer:  {store.OwnerSessionTie},
}

// withLayerOwnerRules is ctx carrying the owner rules of layer (layerOwnerRules), for the layer's
// own owner operations: each one its rules do not name fails (store.ErrOwnerRuleNotNamed).
func withLayerOwnerRules(ctx context.Context, layer string) context.Context {
	return store.WithOwnerRules(ctx, layer, layerOwnerRules[layer])
}

// withRouteOwnerRules serves handler on a context that carries rules, the owner operations the
// declaration of the mount named name says its handler may make (routeDecl.OwnerRules,
// routeRow.OwnerRules, socketMounts), so each one the declaration does not name fails when it runs
// (store.ErrOwnerRuleNotNamed). routeHandler wraps the route's handler in it and no layer, so no
// layer's own work runs under the route's rules; the keyed layer runs the route's replay, reread
// and refuse under the same rules (keyedRoute.underOwnerRules), and the live socket's chain wraps
// the socket's server in the socket's. Work the handler starts keeps the rules, detached work
// (context.WithoutCancel) included, since it keeps the context's values.
func withRouteOwnerRules(name string, rules []store.OwnerRule, handler http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		handler(w, r.WithContext(store.WithOwnerRules(r.Context(), name, rules)))
	}
}

// chainLayer names a layer of a route's chain, or of a socket's, that tells chainProbe as a
// request passes it.
type chainLayer uint8

const (
	// chainCallerGate is the caller gate admitting a request: gateCallerRule, or a socket's gate.
	chainCallerGate chainLayer = iota + 1
	// chainQuery is a layer that reads the query: the as_of gate (asOfGate), which every row
	// runs, or the decoder's query layer (readV2Query).
	chainQuery
	// chainBody is a decoder reading the body: the decoder's (readV2Body), or the late part of a
	// caller rule reading a /api/v1 body's actor (gateCallerRuleLate).
	chainBody
	// chainIDs is the id resolver (resolveIDPrefixes) on a route whose path holds an id.
	chainIDs
)

// passed tells chainProbe that r passed layer. A server the deployment builds sets no probe, and
// this reads one field and tells nothing.
func (s *server) passed(r *http.Request, layer chainLayer) {
	if s.chainProbe != nil {
		s.chainProbe(r, layer)
	}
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
//   - callerBrowser is no rule of a row: register refuses a row that states it
//     (callerRuleRefusals), and the one socket whose rule it is has a gate of its own
//     (socketGate, gateBrowserCaller).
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
//   - callerAccessAccount refuses every credential but a verified service account that
//     Deps.AccessAccounts lists (isAccessAccount) with the rule's Refusal: a person at a browser,
//     a personal token, the shared token, a broker-issued token, which proves a session even where
//     it names a service, and a service account the list does not name. The refusal comes before
//     the access answer's query or the system pool is read.
func (s *server) gateCallerRule(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	rule := route.Caller
	if rule.Kind == callerNone {
		return next
	}
	scopes := rule.scopes()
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
		case callerPerson, callerPersonApprove:
			for _, scope := range scopes {
				if !actor.Credential.Holds(scope) {
					refuseMissingScope(w, r, scope, fmt.Sprintf(
						"this request's credential does not hold the %s scope, which this route requires", scope))
					return
				}
			}
		case callerOwnSession:
			if sessionPath != "" && s.refusesSessionOtherThanProved(w, r, route, r.PathValue(sessionPath)) {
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
		case callerAccessAccount:
			if !s.isAccessAccount(actor) {
				writeError(w, r, rule.Refusal, ruleRefusalMessage(rule.Refusal))
				return
			}
		}
		r = r.WithContext(context.WithValue(r.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor, human: human}))
		s.passed(r, chainCallerGate)
		next(w, r)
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
//     caller and that member as the handler builds it (recordedActor, which requireActor and
//     requestWriter run), and answer its refusal as they answer it: 400 ACTOR_KIND for a
//     credential that proves no session and a body that names none, 403 ACTOR_SESSION_MISMATCH for
//     a body naming a writer other than the session the credential proved. Each then refuses with
//     the rule's Refusal an actor that is no writer of the records of the path's issue
//     (isIssueDaemon), and callerRoleHolderDaemon, where Deps.LegionStatusScope is on, any
//     credential but a Legion daemon's own broker token (roleHoldersDaemonProven).
//   - callerResultsToken refuses every credential but a CI job's results token, one that names the
//     run it was minted for (model.Credential.ResultsOnly and CI), with the rule's Refusal. It
//     reads no body.
//   - callerFollower admits a person at a browser and a credential that holds person, for any
//     session. Every other credential acts
//     as the session bearerSessionActor names, the one its broker token proved, else the one its
//     body's actor names, read as the handler reads it (bodyActor, which answers a /api/v1 body
//     that is no JSON 415 as decodeJSON does). It refuses that session, when it is not the
//     session the path names, with the rule's Refusal, and leaves bearerSessionActor's own refusal
//     (400 ACTOR_KIND, 403 ACTOR_SESSION_MISMATCH) to the handler, which answers the ask or the
//     comment the path names first.
//   - callerOwnSession, on any other /api/v1 route, refuses a credential that proved a session and
//     a JSON body whose actor names another writer, 403 ACTOR_SESSION_MISMATCH
//     (bearerSessionActor). The sessions a /api/v2 body names are gateV2Authorities'
//     (sessionAddressing). An upload sent as a multipart form, or as any body the upload reads as
//     no JSON, is left to the handler: the upload's reader reads the actor of a form from its part,
//     and the handler refuses the same mismatch as it builds the actor (requireActor).
func (s *server) gateCallerRuleLate(route apiRoute, next http.HandlerFunc) http.HandlerFunc {
	switch rule := route.Caller; {
	case rule.Kind == callerLegionDaemon, rule.Kind == callerRoleHolderDaemon:
		roleHolders := rule.Kind == callerRoleHolderDaemon
		return func(w http.ResponseWriter, r *http.Request) {
			supplied, ok := s.bodyActor(w, r, route)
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
			key := r.PathValue("key")
			writes := s.isIssueDaemon(r, caller, actor, key)
			if roleHolders && s.deps.LegionStatusScope {
				writes = roleHoldersDaemonProven(caller.Credential, key, writes)
			}
			if !writes {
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
			supplied, ok := s.bodyActor(w, r, route)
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
			supplied, ok := s.bodyActor(w, r, route)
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
// route the body is read here whole, within the route's body bound (readBounded), its actor is
// decoded as decodeJSON decodes a body (readJSONBody), and the bytes are put back as r.Body for the
// handler, which decodes the whole body itself, as readV2Body puts them back for the keyed layer:
// a body this cannot read is answered as decodeJSON answers it, 415 for one that is no JSON, 400
// INVALID_JSON, and the route's 413 among them. ok is false once it has written that answer.
func (s *server) bodyActor(w http.ResponseWriter, r *http.Request, route apiRoute) (supplied *model.Actor, ok bool) {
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
	s.passed(r, chainBody)
	if refusal := jsonContentTypeRefusal(r); refusal != nil {
		s.writeHandlerError(w, r, refusal)
		return nil, false
	}
	data, err := readBounded(r, route.BodyLimit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	if _, err := readJSONBody(r, &body, route.BodyLimit.Bytes, route.BodyLimit.TooLarge); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	r.Body = io.NopCloser(bytes.NewReader(data))
	return body.Actor, true
}

// roleHoldersDaemonProven is whether credential is a Legion daemon's own broker token for the
// role holders of the issue key: it holds legion-status, which the broker grants to a daemon's
// token alone, and proves the session of the issue's project's daemon, or that of another
// project's daemon whose project it names (issueDaemon, isIssueDaemon's answer for the
// publication's actor). With Deps.LegionStatusScope on, only such a token publishes the set
// (gateCallerRuleLate), and each pair a publication stores records whether it was such a token
// (putIssueRoleHoldersFrom).
func roleHoldersDaemonProven(credential *model.Credential, key string, issueDaemon bool) bool {
	return credential != nil && credential.Holds(model.ScopeLegionStatus) &&
		(credential.Session == legionDaemonSessionOf(key) || issueDaemon)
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

// ruleRefusalMessage is the message of the 403 a callerResultsToken rule, a callerAuthor rule, a
// callerFollower rule and a callerAccessAccount rule answer a caller they do not admit with, by
// the rule's Refusal.
func ruleRefusalMessage(refusal apicode.Code) string {
	switch refusal {
	case apicode.ResultsScopeRequired:
		return "only a CI job's results token writes the result of a spec check, and this request's credential is not one"
	case apicode.GoingAskerNamesNobody:
		return "this credential names nobody, so the run it asked for would be nobody's to read: ask under a credential that names a session, a person or a workload"
	case apicode.FollowerForbidden:
		return "a session may follow or unfollow only itself; acting for another session needs the person scope"
	case apicode.AccessAccountRequired:
		return "this route requires a verified service account listed in DISPATCH_ACCESS_ACCOUNTS"
	}
	return "this route's caller rule does not admit this request's credential"
}

// refuseNotTheDaemon answers a writer of a Legion daemon's route that is no writer of the records
// of the issue its path names, with the rule's Refusal, by the rule's kind: callerRoleHolderDaemon,
// the publication of the issue's role holders, naming what Deps.LegionStatusScope asks of it, and
// callerLegionDaemon, the writes of its step records, their ratings, experiments and commits, and
// its plans, naming the record the rule states (callerRule.Record) and whose.
func (s *server) refuseNotTheDaemon(w http.ResponseWriter, r *http.Request, rule callerRule) {
	key := r.PathValue("key")
	daemon := legionDaemonSessionOf(key)
	switch {
	case rule.Kind == callerRoleHolderDaemon && s.deps.LegionStatusScope:
		writeError(w, r, rule.Refusal, fmt.Sprintf(
			"only a Legion daemon's own broker token publishes the roles of %s. It holds the %s scope, and it proves session %s, or it proves session legion-daemon:<P> and names project P.",
			key, model.ScopeLegionStatus, daemon))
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
// socket's chain runs it behind the limited-token gate, as a row's does.
func (s *server) socketGate(pattern string, next http.HandlerFunc) http.HandlerFunc {
	socket := declaredSocket(pattern)
	if socket.Caller.Kind == callerBrowser {
		return s.gateBrowserCaller(next)
	}
	return s.gateCallerRule(apiRoute{routeRow: routeRow{Method: socket.Method, Pattern: socket.Pattern, Caller: socket.Caller}}, next)
}

// gateBrowserCaller is callerBrowser's gate on the document socket, ahead of the document
// service's admission. It admits a request the deployment's sign-in (Deps.Identity) reads as a
// person, which is a sign-in cookie or an Identity-Aware Proxy assertion, and refuses every other
// as that admission refuses a caller it does not resolve: 503 SIGNIN_UNAVAILABLE for a person
// whose lapsed confirmation the sign-in issuer could not renew (identity.WriteError), and a plain
// 401 for every other, a bearer token among them, since the document service reads no bearer.
// The chain has no decideBrokerToken, so the gate reads no token: a DPoP proof the request
// carries is never spent here. The login it admitted rides the request (docs.WithAdmittedLogin),
// and the document service admits the socket as that person without reading the sign-in again,
// so an admission resolves its caller once.
func (s *server) gateBrowserCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Identity == nil {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		login, err := s.deps.Identity.Login(r)
		if err != nil {
			if errors.Is(err, identity.ErrSignInUnavailable) {
				identity.WriteError(w, err)
				return
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		r = r.WithContext(docs.WithAdmittedLogin(r.Context(), login))
		s.passed(r, chainCallerGate)
		next(w, r)
	}
}
