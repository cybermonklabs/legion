package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/issuemap"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/map", Caller: routing.Caller{Kind: routing.CallerSignedIn},
		Sight:       routing.SightPath,
		Description: issuemap.Description,
		Handler:     (&Server{Server: s}).getIssueMap,
		Read:        core.ReadNoHistory,
		Resource:    "map", Kind: routing.KindSingleton,
		Shape:    core.RouteShape{Status: http.StatusOK, Response: issuemap.IssueMapResponse{}, Refusals: issuemap.RefusalBodies()},
		Refusals: issuemap.Refusals(),
	}
})
