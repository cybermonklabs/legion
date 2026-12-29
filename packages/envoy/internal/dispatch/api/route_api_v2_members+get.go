package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/members", Caller: callerRule{Kind: callerAdmin},
		RefusalForm: RefusalProblem,
		Sight:       sightOpenOnly,
		Description: "List the people Dispatch holds, in email order, each with their member kind: full, or restricted to " +
			"the projects whose lists name them. Only an administrator (DISPATCH_ADMINS) signed in as themselves reads it: " +
			"an agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, as is any other caller. " +
			"limit 1 to 100 (default 100) and offset; {items, total, limit, offset}.",
		Handler:  s.listMembers,
		Read:     readNoHistory,
		Query:    pageQuery{},
		List:     listBounds{Default: maxMemberPage, Max: maxMemberPage},
		Shape:    routeShape{Status: http.StatusOK, Response: page[model.Member]{}},
		Resource: "members", Kind: kindCollection, Key: "{email}",
		Refusals: listRefusals(adminRequiredRefusal),
	}
})
