package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// InternalPrefix is the root of the calls that only Dispatch's own programs make. The public
// document and the index of /api/v2 name none of them.
const InternalPrefix = routing.InternalRoot

// Program is a program that an internal call is for. It gives the program no right: the row's caller
// rule decides who may call.
type Program string

// The programs that call /api/internal.
const (
	AnyProgram           Program = "any program"
	LegionDaemon         Program = "the Legion daemon"
	WebPage              Program = "the web page"
	DispatchCommand      Program = "the dispatch command"
	LegionWorker         Program = "the dispatch command of a Legion worker"
	Launcher             Program = "the worker's launcher"
	Worker               Program = "the worker of the launch"
	LegionTool           Program = "the plugins' legion tool"
	PrivacyStore         Program = "a store that holds a copy"
	AgentPlugin          Program = "the plugin of an agent's session"
	CtxMemory            Program = "ctx-memory"
	TheoremSession       Program = "theorem-session"
	SessionWatch         Program = "the session watch"
	SessionDatabaseGuard Program = "the guard of the session databases"
	SecretsBroker        Program = "the secrets broker"
	SearchMeasure        Program = "scripts/search-measure"
	CoverageProbe        Program = "the probe of the search index"
	RankReaders          Program = "legion rank-readers"
)

// InternalAddress is the address of a row under InternalPrefix. An empty Method or Pattern is the
// row's own.
type InternalAddress struct {
	Programs []Program
	Method   string
	Pattern  string
}

// Stated says that the row has an address under InternalPrefix.
func (address InternalAddress) Stated() bool {
	return len(address.Programs) > 0 || address.Method != "" || address.Pattern != ""
}

// RowAddress is the method and the pattern that a row declares, without the prefix.
type RowAddress struct {
	Method  string
	Pattern string
}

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
