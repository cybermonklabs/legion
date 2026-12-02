package api

// route_callers.go is who may call each route (R1 of dispatch://INFRA-7328/spec): the caller rule
// every row of the route table and each socket beside it declares (routeDecl.Caller,
// routeRow.Caller), and the sockets' own declarations (socketMounts). register refuses a table
// in which a route or a socket states no rule (callerRuleRefusals).
//
// The router does not yet enforce the whole rule. It holds a request to the parts it enforced
// before the rule was declared: the scopes callerPerson and callerPersonApprove imply
// (callerRule.scopes, gateRouteScopes), and on a callerOwnSession write the session its path names
// (withinSessionScope). Every other part of a rule describes a check the route's handler or the
// document service still makes: the refusal of a caller that resolves to nobody on a route whose
// rule implies no scope, a bearer route's refusal of a browser, a Legion daemon's route's refusal
// of every other writer, and the document socket's refusal of a bearer.

import (
	"net/http"
	"sort"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
	// callerOwnSession admits the caller's own session, as withinSessionScope and
	// refusesSessionOtherThanProved decide it, case by case.
	callerOwnSession
	// callerLegionDaemon admits the Legion daemon, as isIssueDaemon decides it with
	// Deps.LegionStatusScope.
	callerLegionDaemon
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
	}
	return "callerKind(" + strconv.Itoa(int(kind)) + ")"
}

// callerRule is who may call a route: the kind of caller it admits, and, where the code a refused
// caller gets depends on the route rather than on the kind (a bearer route, a daemon route), that
// code.
type callerRule struct {
	Kind    callerKind
	Refusal apicode.Code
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
// kind. gateRouteScopes enforces them, and GET /api/v1, GET /api/v2, the OpenAPI documents and
// `envoy-dispatch routes` list them.
//
// The routes whose rule implies any are the routes Dispatch refused every bearer token on until
// INFRA-1017, and two scopes decide them now: `person`, "this credential acts as its person",
// which every one of them needs, and `approve`, the right to settle what a person settles, which
// the routes that decide a credential, a sign-in, a review, a decision's Keep or a token need as
// well. A person's browser holds both and `p0` besides, which no route needs: a write that makes
// work P0 needs it, and the write itself checks it, since a route's declaration names a route and
// not what a request writes. Such a write names a priority of 0 on an issue whose own priority is
// not 0 (refuseP0WithoutScope or decidePatchP0), moves an issue under another parent or clears its
// own priority so that it, or an issue under it that takes its priority from it, goes to P0
// (decidePatchP0), or files a new issue with no priority under a parent that reads P0 from a
// session that is not that parent's architect (refuseNewChildP0WithoutScope). Their personal
// tokens hold the set each token's row names. A broker-issued token that acts for its person holds
// `person` alone (brokerTokenActor), except an approve-only token, which holds `person` and
// `approve` and calls only the routes that state ApproveOnly, and a Dispatch sign-in's token,
// which holds the ones of `person` and `p0` its person approved; no other broker-issued token
// holds `p0`. The shared token, a pod's service-account token, a project-scoped session's token
// and a broker-issued token that names a service and no person hold none of them.
//
// The scope `read` a read-only token holds is never one of these: a scope here is one the caller
// must hold, and no person holds that one. The routes such a credential may call are the GET
// routes whose declarations class them as reads (Read), which its own gate reads
// (refuseLimitedToken). The scope `results` a results token holds is never one of these either:
// the routes that token may call are the routes that state ResultsScope, which the same gate
// reads.
//
// A route that takes an id written short needs no scope of its own for it: the prefix layer
// (resolveIDPrefixes, ID) runs inside the scope gate, so a credential that holds none of the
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
// caller rule register cannot mount: one that states no rule (callerUndeclared), and a
// callerBearer or callerLegionDaemon rule that names no Refusal, the code such a route gives the
// caller it refuses. register refuses to mount a table this names anything for, so a route or a
// socket added later is mounted only once its declaration says who may call it.
func callerRuleRefusals(routes []apiRoute, sockets []routeDecl) []string {
	var refused []string
	refuse := func(name string, rule callerRule) {
		switch {
		case rule.Kind == callerUndeclared:
			refused = append(refused, name+": states no caller rule (Caller)")
		case (rule.Kind == callerBearer || rule.Kind == callerLegionDaemon) && rule.Refusal.IsZero():
			refused = append(refused, name+": its caller rule is "+rule.Kind.String()+
				" and names no Refusal, the code the route gives a caller the rule refuses")
		}
	}
	for _, route := range routes {
		refuse(route.Method+" "+route.Pattern, route.Caller)
	}
	for _, socket := range sockets {
		refuse("the socket "+socket.Method+" "+socket.Pattern, socket.Caller)
	}
	sort.Strings(refused)
	return refused
}

// docSocketPattern is the path of the document socket, which register mounts beside the table when
// the document service serves HTTP (Deps.Docs).
const docSocketPattern = "/ws/doc/{room}"

// socketMounts is the declaration of each socket register mounts beside the route table, at its
// whole pattern: GET /ws/live, which a browser sign-in or a bearer token opens, and GET
// /ws/doc/{room}, which only a person at a browser opens. Handler is the server's method that
// serves a socket; the document socket has none, since the document service serves it.
var socketMounts = []routeDecl{
	{Method: http.MethodGet, Pattern: liveSocketPattern, Caller: callerRule{Kind: callerSignedIn}, Handler: (*server).serveLiveSocket},
	{Method: http.MethodGet, Pattern: docSocketPattern, Caller: callerRule{Kind: callerBrowser}},
}
