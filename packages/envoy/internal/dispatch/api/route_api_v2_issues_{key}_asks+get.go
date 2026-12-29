package api

import (
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/asks", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight: sightPath,
		Read:  s.declaredRead("GET /api/v1/issues/{key}/asks"),
		Description: "List an issue's asks, oldest first, each as GET /api/v2/asks answers it. state=all (the default), " +
			"open, answered or resolved. " + askRowText + " " + includedPageLimitText(v2AskList, askroutes.IssueAsksV2Query{}) +
			" {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not exist.",
		Handler:  s.listIssueAsksV2,
		Resource: "asks", Kind: kindCollection, Key: "{id}",
		Query:       askroutes.IssueAsksV2Query{},
		List:        v2AskList,
		Shape:       routeShape{Status: http.StatusOK, Response: page[displaymodel.AskV2]{}},
		Authorities: []authorityRule{askMarkAuthority},
		Refusals:    listRefusals(issueMissingRefusal, actingSessionMismatchRefusal),
	}
})
