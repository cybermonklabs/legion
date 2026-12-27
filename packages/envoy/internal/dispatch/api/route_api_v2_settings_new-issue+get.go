package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/settings/new-issue", Auth: authAny, Versions: onlyV2,
<<<<<<< 05a4f6ee
		Sight:      sightDeployment,
		Read:       declaredRead("GET /api/v1/settings/new-issue"),
		OwnerRules: []store.OwnerRule{store.OwnerReadsNewIssueSettings},
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		Sight: sightDeployment,
		Read:  declaredRead("GET /api/v1/settings/new-issue"),
=======
		Sight: sightFiltered,
		Read:  declaredRead("GET /api/v1/settings/new-issue"),
>>>>>>> origin/legion/i19-e812
		Description: "What the dashboard's search bar files a person's unmatched typed words as: " +
			"the label and session set by PUT /api/v2/settings/new-issue. Until a pair is stored, " +
			"DISPATCH_NEW_ISSUE_LABEL and DISPATCH_NEW_ISSUE_SESSION supply the values; unset fields are empty, " +
			"and so is the session for a caller who may not see it. " +
			"Each upgraded process reads the stored pair, which survives a restart. An older server reads only its environment; " +
			"wait until all processes are upgraded before writing the pair. Rolling back to an older server reads its environment " +
			"but leaves the stored pair for a later upgrade.",
		Handler:  s.getNewIssueSettings,
		Resource: "new-issue", Kind: kindSingleton,
		Shape:    routeShape{Status: http.StatusOK, Response: newIssueSettings{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal},
	}
})
