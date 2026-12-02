package api

// route_callers.go is who may call each route (R1 of dispatch://INFRA-7328/spec): the caller rule
// every row of the route table and each socket beside it declares (routeDecl.Caller,
// routeRow.Caller), and the sockets' own declarations (socketMounts).

import (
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
	// callerNone admits a request with no credential (authPublic).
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

// socketMounts is the declaration of each socket register mounts beside the route table, GET
// /ws/live and GET /ws/doc/{room}, at its whole pattern. It is empty, so
// TestEveryRouteDeclaresWhoMayCallIt names each socket register mounts as a mount no declaration
// names.
var socketMounts []routeDecl
