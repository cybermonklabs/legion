package api

import (
	"maps"
	"slices"
	"testing"
)

// The lists and helpers of this package's tests that its external test package walks over the
// composed routes, and the checkers it runs over them. A checker is its test's walk over the routes
// the composition composed, every module's, which the test hands it: served are those of a server
// composed without the test hooks, and hooked those of one composed with them in. The walk's body
// stays beside the lists and the unexported types it reads, and reports each fault through t.

// GoingMutatingRoutesWithNoTool is the writes no dispatch tool performs, by
// "<method> <pattern>" (goingMutatingRoutesWithNoTool), read at each call: the module files add
// to the list as the package initializes, after a package variable here would have copied it.
func GoingMutatingRoutesWithNoTool() []string { return goingMutatingRoutesWithNoTool }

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

// GoingBoundWrites is each tool whose rows of the going table of version (1 or 2) bind a route of
// routes, sorted, by the "<method> <pattern>" of that route at that version, and each tool whose
// row names no route of routes there. Every tool of a route shared by two is kept, so a check of
// the tools is the same whatever order the table's map gives them in.
func GoingBoundWrites(routes []Route, version int) (bound map[string][]string, unresolved []string) {
	served := map[RouteRef]apiRoute{}
	for _, route := range routes {
		if route.route.Version == apiVersion(version) {
			served[route.route.ref] = route.route
		}
	}
	table := goingToolTables[apiVersion(version)]
	bound = map[string][]string{}
	for _, tool := range slices.Sorted(maps.Keys(table)) {
		for _, row := range table[tool] {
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

// declarationsOf is the route file declaration each route of routes was mounted from, a test
// hook's among them, each once and in the order of routes: the declarations a walk reads, of the
// routes the composition composed.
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

// routeRowsOf is the routeRow each route of routes was mounted from, each once and in the order
// of routes, built with a server as routeRows builds it: the rows a walk reads, of the routes the
// composition composed.
func routeRowsOf(routes []apiRoute) []routeRow {
	served := &server{}
	var rows []routeRow
	seen := map[RouteRef]bool{}
	for _, route := range routes {
		if !route.ref.row || seen[route.ref] {
			continue
		}
		seen[route.ref] = true
		rows = append(rows, packageRegistries().of(route.ref.module).rowBuilders()[route.ref.index](served))
	}
	return rows
}

// RoutesTablePinsEveryRegisteredRoute is TestRoutesTablePinsEveryRegisteredRoute's walk.
func RoutesTablePinsEveryRegisteredRoute(t *testing.T, served, hooked []Route) {
	routesTablePinsEveryRegisteredRoute(t, composedRoutes(served, nil), composedRoutes(hooked, nil))
}

// OpenAPIDocumentMarksEveryTestHookAndNothingElse is
// TestOpenAPIDocumentMarksEveryTestHookAndNothingElse's walk.
func OpenAPIDocumentMarksEveryTestHookAndNothingElse(t *testing.T, served, hooked []Route) {
	openAPIDocumentMarksEveryTestHookAndNothingElse(t, composedRoutes(served, nil), composedRoutes(hooked, nil))
}

// EveryGETRowHasADrive is TestEveryGETRowHasADrive's walk.
func EveryGETRowHasADrive(t *testing.T, hooked []Route) {
	everyGETRowHasADrive(t, composedRoutes(hooked, nil))
}

// EveryV2CreateStoresItsNode is TestEveryV2CreateStoresItsNode's walk.
func EveryV2CreateStoresItsNode(t *testing.T, hooked []Route) {
	everyV2CreateStoresItsNode(t, composedRoutes(hooked, nil))
}

// EveryCreateStoresItsNode is TestEveryCreateStoresItsNode's walk.
func EveryCreateStoresItsNode(t *testing.T, hooked []Route) {
	everyCreateStoresItsNode(t, composedRoutes(hooked, nil))
}

// EveryAnswersRouteHasAnEqualityRow is TestEveryAnswersRouteHasAnEqualityRow's walk.
func EveryAnswersRouteHasAnEqualityRow(t *testing.T, hooked []Route) {
	everyAnswersRouteHasAnEqualityRow(t, composedRoutes(hooked, nil))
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

// EveryGETRowNamesItsAsOfKind is TestEveryGETRowNamesItsAsOfKind's walk.
func EveryGETRowNamesItsAsOfKind(t *testing.T, hooked []Route) {
	everyGETRowNamesItsAsOfKind(t, composedRoutes(hooked, nil))
}

// TheAsOfKindsAreThePlansTable is TestTheAsOfKindsAreThePlansTable's walk.
func TheAsOfKindsAreThePlansTable(t *testing.T, hooked []Route) {
	theAsOfKindsAreThePlansTable(t, composedRoutes(hooked, nil))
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

// EveryRouteKeyedByADocumentHasItsDeletedAnswer is
// TestEveryRouteKeyedByADocumentHasItsDeletedAnswer's walk.
func EveryRouteKeyedByADocumentHasItsDeletedAnswer(t *testing.T, served []Route) {
	everyRouteKeyedByADocumentHasItsDeletedAnswer(t, composedRoutes(served, nil))
}

// TheTagLayerServesTheseV1Reads is TestTheTagLayerServesTheseV1Reads's walk.
func TheTagLayerServesTheseV1Reads(t *testing.T, hooked []Route) {
	theTagLayerServesTheseV1Reads(t, composedRoutes(hooked, nil))
}

// TheV1ConditionalReadsAnswerAnETagAndA304 is TestTheV1ConditionalReadsAnswerAnETagAndA304's walk.
func TheV1ConditionalReadsAnswerAnETagAndA304(t *testing.T, served []Route) {
	theV1ConditionalReadsAnswerAnETagAndA304(t, composedRoutes(served, nil))
}

// TheV2TableKeepsTheOneShape is TestTheV2TableKeepsTheOneShape's walk.
func TheV2TableKeepsTheOneShape(t *testing.T, served []Route) {
	theV2TableKeepsTheOneShape(t, composedRoutes(served, nil))
}

// TheShapeRulesRefuseTheV1Rows is TestTheShapeRulesRefuseTheV1Rows's walk.
func TheShapeRulesRefuseTheV1Rows(t *testing.T, served []Route) {
	theShapeRulesRefuseTheV1Rows(t, composedRoutes(served, nil))
}

// TheBrokerCallsDeclareEveryRefusalTheBrokerAnswers is
// TestTheBrokerCallsDeclareEveryRefusalTheBrokerAnswers's walk.
func TheBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t *testing.T, hooked []Route) {
	theBrokerCallsDeclareEveryRefusalTheBrokerAnswers(t, composedRoutes(hooked, nil))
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
func TheStoreAddsNoReachAndNoReadChangesShape(t *testing.T, served, hooked []Route) {
	theStoreAddsNoReachAndNoReadChangesShape(t, composedRoutes(served, nil), composedRoutes(hooked, nil))
}

// EveryRouteAnsweringAnIssueCarriesItsDueDate is TestEveryRouteAnsweringAnIssueCarriesItsDueDate's
// walk.
func EveryRouteAnsweringAnIssueCarriesItsDueDate(t *testing.T, served []Route) {
	everyRouteAnsweringAnIssueCarriesItsDueDate(t, composedRoutes(served, nil))
}

// EveryProjectAddressHasAnAddressedWrite is TestEveryProjectAddressHasAnAddressedWrite's walk.
func EveryProjectAddressHasAnAddressedWrite(t *testing.T, hooked []Route) {
	everyProjectAddressHasAnAddressedWrite(t, composedRoutes(hooked, nil))
}

// EveryAnswerThatCanHoldAReplyBlockCarriesItsQuote is
// TestEveryAnswerThatCanHoldAReplyBlockCarriesItsQuote's walk.
func EveryAnswerThatCanHoldAReplyBlockCarriesItsQuote(t *testing.T, hooked []Route) {
	everyAnswerThatCanHoldAReplyBlockCarriesItsQuote(t, composedRoutes(hooked, nil))
}

// AV1OnlyRowOutsideTheFrozenListFails is TestAV1OnlyRowOutsideTheFrozenListFails's walk.
func AV1OnlyRowOutsideTheFrozenListFails(t *testing.T, served []Route) {
	aV1OnlyRowOutsideTheFrozenListFails(t, composedRoutes(served, nil))
}

// AwaitingV2RoutesMatchTheAwaitingList is TestAwaitingV2RoutesMatchTheAwaitingList's walk.
func AwaitingV2RoutesMatchTheAwaitingList(t *testing.T, served []Route) {
	awaitingV2RoutesMatchTheAwaitingList(t, composedRoutes(served, nil))
}

// EveryV1RowNamesItsV2Route is TestEveryV1RowNamesItsV2Route's walk.
func EveryV1RowNamesItsV2Route(t *testing.T, served []Route) {
	everyV1RowNamesItsV2Route(t, composedRoutes(served, nil))
}

// TheV2GoingTableIsTheSuccessorsOfTheV1Table is TestTheV2GoingTableIsTheSuccessorsOfTheV1Table's
// walk.
func TheV2GoingTableIsTheSuccessorsOfTheV1Table(t *testing.T, served []Route) {
	theV2GoingTableIsTheSuccessorsOfTheV1Table(t, composedRoutes(served, nil))
}
