package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		Sight:      sightFiltered,
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings},
		Read:       s.declaredRead("GET /api/v1/settings/new-issue"),
		Description: "What the dashboard's search bar files a person's unmatched typed words as: " +
			"the label and session set by PUT /api/v2/settings/new-issue. Until a pair is stored, " +
			"DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty, " +
			"and while any project is private so is the session for a caller who may not see it. " +
			"Each upgraded process reads the stored pair, which survives a restart. An older server reads only its environment; " +
			"wait until all processes are upgraded before writing the pair. Rolling back to an older server reads its environment " +
			"but leaves the stored pair for a later upgrade.",
		Handler:  s.getNewIssueSettings,
		Resource: "new-issue", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
