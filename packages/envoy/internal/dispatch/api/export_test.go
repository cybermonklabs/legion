package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

func SetComposition(mount func(RouteMux, context.Context, Deps) Background, routes func(Deps) []Route) {
	composedByApp = composition{Mount: mount, Routes: routes}
}

func CoverageScratchBindings(deps Deps) []Route {
	var routes []Route
	for _, route := range Bindings(deps) {
		switch {
		case route.route.Method == http.MethodPost && route.route.Pattern == "/api/v2/issues/{key}/comments":
			route.module = "coverage-scratch"
			route.route.Pattern = "/api/v2/issues/{key}/coverage-comment"
			route.route.TargetsPathIssue = false
			routes = append(routes, route)
		case route.route.Method == http.MethodGet && route.route.Pattern == "/api/v2/projects":
			route.module = "coverage-scratch"
			route.route.Pattern = "/api/v2/coverage-read"
			routes = append(routes, route)
		}
	}
	if len(routes) != 2 {
		panic("the coverage scratch module needs its comment and read templates")
	}
	return routes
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

// RouteDescription is the description the route's declaration states.
func RouteDescription(route Route) string { return route.route.Description }

// BodyTypes is the types that route's body can have, one for each arm of a union.
func BodyTypes(route Route) []reflect.Type { return bodyTypes(route.route.Body) }

// Errorf is a refusal of the server's own, as a body's check gives one.
func Errorf(code apicode.Code, format string, args ...any) error {
	return errorf(code, format, args...)
}

// MadeUpWritesSession is the one session that the caller of MadeUpWrites proves.
const MadeUpWritesSession = brokerTestSession

// MadeUpWrites serves a made-up /api/v2 write for each name of declared, which takes a body of that
// value's type, and sends each a body as a caller whose credential proves MadeUpWritesSession.
func MadeUpWrites(t *testing.T, declared map[string]any) (send func(name, body string) *httptest.ResponseRecorder) {
	t.Helper()
	rig, caller := newBrokerTokenRig(t), newBrokerCaller(t)
	const token = "a-token-for-one-session"
	rig.broker.Says(token, liveNamedToken(caller.jkt))
	var rows []routeRow
	for name, body := range declared {
		write := madeUpRow()
		write.Versions, write.Method, write.Pattern, write.Kind = onlyV2, http.MethodPatch, "/widget-"+name+"/{id}", kindItem
		write.Scope, write.Body = scopeSession, requestBody{Kind: bodyJSON, Type: body}
		rows = append(rows, write)
	}
	handler := mountMadeUpRows(rig.served, new(atomic.Int32), rows...)
	return func(name, body string) *httptest.ResponseRecorder {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, caller.presenting(t, http.MethodPatch, "/api/v2/widget-"+name+"/one", token, json.RawMessage(body)))
		return response
	}
}

// CallerAuth is the auth the route indexes print for a caller rule.
func CallerAuth(rule Caller) string { return callerRuleAuth(rule) }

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
		if route.ref.row || seen[route.ref] {
			continue
		}
		seen[route.ref] = true
		declared = append(declared, packageRegistries().of(route.ref.module).declarations()[route.ref.index])
	}
	return declared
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
