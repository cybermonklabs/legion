package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/members", Caller: routing.Caller{Kind: routing.CallerAdmin}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "List the people Dispatch holds, in email order, each with their member kind: full, or restricted to " +
			"the projects whose lists name them. Only an administrator (DISPATCH_ADMINS) signed in as themselves reads it: " +
			"an agent credential acting for one, whatever its project list, is 403 ADMIN_REQUIRED, as is any other caller. " +
			"limit 1 to 100 (default 100) and offset; {items, total, limit, offset}.",
		Going:    goingapi.Declared{Of: "/members/{email}", Noun: "person", Label: "email"},
		Handler:  (&Server{Server: s}).listMembers,
		Read:     core.ReadNoHistory,
		Query:    core.PageQuery{},
		List:     routing.ListBounds{Default: maxMemberPage, Max: maxMemberPage},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[model.Member]{}},
		Resource: "members", Kind: routing.KindCollection, Key: "{email}",
		Refusals:    core.ListRefusals(adminRequiredRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
