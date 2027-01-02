package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/deleted-projects", Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Read:  core.ReadNoHistory,
		Description: "List the deleted projects that the caller can read, the last deleted first: key, name, owner (absent for a " +
			"project with none), deleted_at and deleted_by. The owner and an administrator can restore one with " +
			"POST /api/v2/projects/{key}/restores. limit 1 to 200 (default 50) and offset.",
		Handler:  (&Server{Server: s}).listDeletedProjects,
		Resource: "deleted-projects", Kind: routing.KindCollection, Key: "{key}",
		Query:    core.PageQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[deletedProject]{}},
		Refusals: core.ListRefusals(),
	}
})
