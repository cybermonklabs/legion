package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// The programs that call /api/internal.
const (
	DispatchCommand      Program = "the dispatch command"
	Launcher             Program = "the worker's launcher"
	Worker               Program = "the worker of the launch"
	AgentPlugin          Program = "the plugin of an agent's session"
	CtxMemory            Program = "ctx-memory"
	SessionDatabaseGuard Program = "the guard of the session databases"
	SecretsBroker        Program = "the secrets broker"
	SearchMeasure        Program = "scripts/search-measure"
	CoverageProbe        Program = "the probe of the search index"
	MergeBotCheck        Program = "merge-bot-check"
	GroupSetFeed         Program = "the role front's group-set feed"
)

// RowAddress is what the route's row declares. It is the same at each address of the row, so a rule
// that looks a route up by its method and path looks it up by this one. An address under
// InternalPrefix may be another than its row's, so that mount alone keeps the row's.
func (route ApiRoute) RowAddress() RowAddress {
	if route.AtInternal() {
		return route.OfRow
	}
	return RowAddress{Method: route.Method, Pattern: strings.TrimPrefix(route.Pattern, VersionPrefix(route.Version))}
}

// CalledAddress is the method and the pattern that a refusal names: the ones the caller used, also
// where the route is the entry of a case, which answers at no address of its own.
func (route ApiRoute) CalledAddress() (method, pattern string) {
	if route.Called != (RowAddress{}) {
		return route.Called.Method, route.Called.Pattern
	}
	return route.Method, route.Pattern
}

// KeyedAddress is the method and the pattern that the digest of a keyed write covers. A row with a
// public address and an internal one gives its public address at both, so a write that got no answer
// at one of them gets its first answer at the other.
func (route ApiRoute) KeyedAddress() (method, pattern string) {
	if route.AtSecondAddress() {
		row := route.RowAddress()
		return row.Method, VersionPrefix(route.Version) + row.Pattern
	}
	return route.Method, route.Pattern
}

// AtInternal says that the route is its row's mount under InternalPrefix.
func (route ApiRoute) AtInternal() bool {
	return route.Pattern == InternalPrefix || strings.HasPrefix(route.Pattern, InternalPrefix+"/")
}

// AtSecondAddress says that the route is the internal address of a row that has a public one too.
func (route ApiRoute) AtSecondAddress() bool {
	return route.AtInternal() && route.Versions != routing.OnlyInternal
}
