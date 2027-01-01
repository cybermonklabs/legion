package core

import (
	"net/http"
	"slices"

	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type RouteDecl struct {
	Method          string
	Pattern         string
	Sight           routing.SightClass
	SightInSnapshot bool
	OwnerRules      []ownerrule.Rule
	Description     string
	Describe        func(*Server) string
	Handler         func(*Server, http.ResponseWriter, *http.Request)
	Recovery        func(*Server) RecoveryRoute

	VariesOnAsks bool

	Caller routing.Caller

	Successor Successor

	TestHook TestHookMark

	WriteClass routing.WriteScope

	WritesContent bool

	ID *routing.IDRoute

	HidesRow func(id string) error

	ResolvesQueryIDPrefix bool

	Read routing.Read

	ResultsScope bool

	FullMembersOnly bool
	Judge           *routing.JudgeAdmission

	DeploysScope bool

	ProjectOf        routing.ProjectPath
	TargetsPathIssue bool
	SendsOnLaterPost bool

	CreatesCredential bool

	ApproveOnly         bool
	ApproveApprovalAsks bool

	Delegation     routing.DelegationWrite
	DelegationRead bool

	Shape RouteShape

	HandlerKey HandlerKey

	BodyLimit         routing.BodyLimit
	Resumes           bool
	Reread            keyedReread
	AnswerHoldsSecret bool

	// AuthorizeStoredSuccess judges a repeat of a kept success and returns the answer that its caller gets: the stored
	// bytes to pass the kept answer through, or a cut of them. Where it returns false it has written the answer itself,
	// and the bytes are ignored.
	AuthorizeStoredSuccess func(*Server, http.ResponseWriter, *http.Request, []byte) ([]byte, bool)
	WithholdsStoredSuccess func(*Server, *http.Request, []byte) (bool, error)

	StatusChangeForm   bool
	RefusesClosedOwner bool
	AbsentFields       []asof.AbsentField
	Freshness          routing.Freshness
	Deadline           time.Duration
	GoingExempt        string
}

var declaredRoutesByName = sync.OnceValue(func() map[string]*RouteDecl {
	return indexRouteDeclarations(PackageRegistries().declarations())
})

func indexRouteDeclarations(routes []RouteDecl) map[string]*RouteDecl {
	index := make(map[string]*RouteDecl, len(routes))
	for i := range routes {
		route := &routes[i]
		name := route.Method + " " + route.Pattern
		if _, exists := index[name]; !exists {
			index[name] = route
		}
	}
	return index
}

func declaredRoute(name string) (RouteDecl, bool) {
	if route := declaredRoutesByName()[name]; route != nil {
		return *route, true
	}
	return RouteDecl{}, false
}

type RegisteredDecl struct {
	Decl RouteDecl `json:"-" dispatch:"private"`
	Ref  RouteRef  `json:"-" dispatch:"private"`
}

type RegisteredRow struct {
	Row RouteRow `json:"-" dispatch:"private"`
	Ref RouteRef `json:"-" dispatch:"private"`
}

func (pair RouteRegistries) SortedDeclarations() []RegisteredDecl {
	var declared []RegisteredDecl
	for _, registry := range []*routeRegistry{pair.Api, pair.V1Legacy} {
		for index, decl := range registry.declarations() {
			declared = append(declared, RegisteredDecl{Decl: decl, Ref: RouteRef{Module: registry.Module, Index: index}})
		}
	}
	slices.SortFunc(declared, func(left, right RegisteredDecl) int { return byPatternThenMethod(left.Decl, right.Decl) })
	return declared
}

func byPatternThenMethod(left, right RouteDecl) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}

func ByRowPatternThenMethod(left, right RouteRow) int {
	return patternThenMethod(left.Pattern, left.Method, right.Pattern, right.Method)
}
