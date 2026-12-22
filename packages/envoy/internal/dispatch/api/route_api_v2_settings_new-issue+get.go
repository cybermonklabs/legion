package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Auth: authAny, Versions: onlyV2,
		Read:        declaredRead("GET /api/v1/settings/new-issue"),
		Description: "The label that the search bar adds to a new issue, from DISPATCH_NEW_ISSUE_LABEL. An empty value adds no label.",
		Handler:     s.getNewIssueSettings,
		Resource:    "new-issue", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: newIssueLabelSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
