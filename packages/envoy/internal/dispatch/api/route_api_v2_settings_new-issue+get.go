package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/settings/new-issue"),
		Description: "What the dashboard's search bar files a person's unmatched typed words as: " +
			"the label and session set by PUT /api/v2/settings/new-issue. Until a pair is stored, " +
			"DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty.",
		Handler:  s.getNewIssueSettings,
		Resource: "new-issue", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
