package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/access-answers/{key}/held-issues", Auth: authBearer, Versions: onlyV2,
		Description: "Read only the asked project's own held issue keys as a verified service account listed in DISPATCH_ACCESS_ACCOUNTS. Closing or private projects list every key. Public projects list issues with a closing or private ancestor across any project, plus cyclic or excessive-depth chains while another project is closing or private. Keys are sorted byte-wise and unique, with [] for none. One current database snapshot decides the answer. A failed read returns 503 DATABASE_UNAVAILABLE without held_issues or a partial answer.",
		Handler:     s.getProjectHeldIssuesAnswer,
		Resource:    "held-issues", Kind: kindSingleton,
		Read:     readNoHistory,
		Shape:    routeShape{Status: http.StatusOK, Response: projectHeldIssuesAnswer{}},
		Refusals: []apicode.Refusal{undeclaredKeyRefusal, accessAccountRefusal, projectMissingRefusal, databaseUnavailableRefusal},
	}
})
