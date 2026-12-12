package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/settings/new-issue"),
		Description: "What the command bar files a person's words as a new issue with: the label that new issue " +
			"carries and the session it is routed to, as this deployment configured them (DISPATCH_NEW_ISSUE_LABEL, " +
			"DISPATCH_NEW_ISSUE_SESSION). Each is \"\" where it configured none: no label on the issue, and no route. " +
			"The bar posts no message on the issue and sends the session no first message.",
		Handler:  s.getNewIssueSettings,
		Resource: "new-issue", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
