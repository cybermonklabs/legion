package api

import (
	"maps"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// WithFrozenHandlerKey is deps for a server whose registries declare the route named name, its
// method and its pattern, with key in place of its handler.
func WithFrozenHandlerKey(t testing.TB, deps Deps, name string, key HandlerKey) Deps {
	t.Helper()
	declared := packageRegistries().declarations()
	index := slices.IndexFunc(declared, func(route routeDecl) bool { return route.Method+" "+route.Pattern == name })
	if index < 0 {
		t.Fatalf("no route file declares %s", name)
	}
	declared[index].Handler, declared[index].HandlerKey = nil, key
	deps.registries = withRouteRegistry(declared)
	return deps
}

// GoingExempt is why the going catalogue leaves the route's write out, as its declaration states
// it, empty where it states none.
func GoingExempt(route Route) string { return route.route.GoingExempt }

// GoingToolsLeftOut is each dispatch tool the catalogue leaves out on purpose (goingToolsLeftOut).
func GoingToolsLeftOut() []string {
	tools := make([]string, len(goingToolsLeftOut))
	for index, left := range goingToolsLeftOut {
		tools[index] = left.Tool
	}
	return tools
}

// BodyTypes is the types that route's body can have, one for each arm of a union.
func BodyTypes(route Route) []reflect.Type { return bodyTypes(route.route.Body) }

// RouteDescription is the description the route's declaration states.
func RouteDescription(route Route) string { return route.route.Description }

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule Caller) string { return callerRuleAuth(rule) }

// NameOperationInGoingTable gives operation's reference, until t ends, to each row of the /api/v1
// going table that names the row of package api at name, as the subject that moves that route does.
// Every server of the process reads the table as it starts, so t runs beside no other test.
func NameOperationInGoingTable(t *testing.T, name string, operation routing.OperationFacts) {
	t.Helper()
	replaced, renamed := servedRef(t, (&server{}).routes(), name), false
	for _, rows := range goingToolRoutes {
		for index := range rows {
			if rows[index].Route == replaced {
				rows[index].Route, renamed = refOf(operation), true
				testcleanup.Add(t, func() { rows[index].Route = replaced })
			}
		}
	}
	if !renamed {
		t.Fatalf("no row of the going table names %s", name)
	}
}

// GoingBoundWrites is each tool whose /api/v1 rows of the going table bind a route of routes,
// sorted, by the "<method> <pattern>" of that route at /api/v1, and each tool whose row names no
// route of routes there. Every tool of a route shared by two is kept, so a check of the tools is
// the same whatever order the table's map gives them in.
func GoingBoundWrites(routes []Route) (bound map[string][]string, unresolved []string) {
	served := map[RouteRef]apiRoute{}
	for _, route := range routes {
		if route.route.Version == apiV1 {
			served[route.route.ref] = route.route
		}
	}
	bound = map[string][]string{}
	for _, tool := range slices.Sorted(maps.Keys(goingToolRoutes)) {
		for _, row := range goingToolRoutes[tool] {
			route, held := served[row.Route]
			if !held {
				unresolved = append(unresolved, tool)
				continue
			}
			if name := route.Method + " " + route.Pattern; !slices.Contains(bound[name], tool) {
				bound[name] = append(bound[name], tool)
			}
		}
	}
	return bound, unresolved
}

func declarationsOf(routes []apiRoute) []routeDecl {
	var declared []routeDecl
	seen := map[RouteRef]bool{}
	for _, route := range routes {
		if route.ref.row || route.ref.namesOperation() || seen[route.ref] {
			continue
		}
		seen[route.ref] = true
		declared = append(declared, packageRegistries().of(route.ref.module).declarations()[route.ref.index])
	}
	return declared
}

// EveryCreateStoresItsNode is TestEveryCreateStoresItsNode's walk.
func EveryCreateStoresItsNode(t *testing.T, hooked []Route) {
	everyCreateStoresItsNode(t, composedRoutes(hooked, nil))
}

// EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen is
// TestEveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen's walk.
func EveryAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t *testing.T, hooked []Route) {
	everyAnswersRouteAnswersAsOfTheCutWhatItAnsweredThen(t, composedRoutes(hooked, nil))
}

// ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends is
// TestACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends's walk.
func ACutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t *testing.T, hooked []Route) {
	aCutTokenIsAnsweredAsOfItsCutWhateverAsOfItSends(t, composedRoutes(hooked, nil))
}

// V2RouteTour is TestV2RouteTour's walk.
func V2RouteTour(t *testing.T, hooked []Route) {
	v2RouteTour(t, composedRoutes(hooked, nil))
}

// V2RouteTourRefusalsAreListedOnTheirOperations is
// TestV2RouteTourRefusalsAreListedOnTheirOperations's walk.
func V2RouteTourRefusalsAreListedOnTheirOperations(t *testing.T, hooked []Route) {
	v2RouteTourRefusalsAreListedOnTheirOperations(t, composedRoutes(hooked, nil))
}

// V2Refusals is TestV2Refusals' walk.
func V2Refusals(t *testing.T, hooked []Route) {
	v2Refusals(t, composedRoutes(hooked, nil))
}

// EveryResolvingIDRouteAnswersTheNotFoundItNames is
// TestEveryResolvingIDRouteAnswersTheNotFoundItNames's walk.
func EveryResolvingIDRouteAnswersTheNotFoundItNames(t *testing.T, hooked []Route) {
	everyResolvingIDRouteAnswersTheNotFoundItNames(t, composedRoutes(hooked, nil))
}

// EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken is
// TestEveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken's walk.
func EveryRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t *testing.T, served []Route) {
	everyRowThatCreatesOrApprovesACredentialRefusesABoxSignInsApproveToken(t, composedRoutes(served, nil))
}

// TheV1ConditionalReadsAnswerAnETagAndA304 is TestTheV1ConditionalReadsAnswerAnETagAndA304's walk.
func TheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, served []Route) {
	theV1ConditionalReadsAnswerAnETagAndA304(t, composedRoutes(served, nil))
}

// ASlugPathOfItsOwnKindReachesItsDocument is TestASlugPathOfItsOwnKindReachesItsDocument's walk.
func ASlugPathOfItsOwnKindReachesItsDocument(t *testing.T, served []Route) {
	aSlugPathOfItsOwnKindReachesItsDocument(t, composedRoutes(served, nil))
}

// ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne is
// TestASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne's walk.
func ASlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t *testing.T, served []Route) {
	aSlugPathWithTheOtherKindOfKeyAnswersAPrivateProjectsDocumentAsAMissingOne(t, composedRoutes(served, nil))
}

// TheStoreAddsNoReachAndNoReadChangesShape is TestTheStoreAddsNoReachAndNoReadChangesShape's walk.
func TheStoreAddsNoReachAndNoReadChangesShape(t *testing.T, served []Route) {
	theStoreAddsNoReachAndNoReadChangesShape(t, composedRoutes(served, nil))
}

// TheV2GoingTableIsTheSuccessorsOfTheV1Table is TestTheV2GoingTableIsTheSuccessorsOfTheV1Table's
// walk.
func TheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, served []Route) {
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, composedRoutes(served, nil))
}
