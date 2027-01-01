package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/reference-row-count", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered,
		Read:  core.ReadNoHistory,
		Description: "How many rows an issue's Referenced by list holds on one surface of the dashboard, {count}: the rows the " +
			"pages of GET /api/v2/reference-rows hold joined, read with the same to, surface, kind and node_kind, which mean what " +
			"they mean there and are refused as they are there (400 INVALID_REFERENCE for a target that is no issue, 400 " +
			"INVALID_QUERY for a surface, a kind or a node_kind missing). It tests the issue's own row, as the page tests " +
			"the issue, and counts the list in one statement, from each link's ids, with every check " +
			"GET /api/v1/references?to=<the issue> makes, less each edge whose source belongs to a project " +
			"or a conversation the caller may not read, or that is a person, a session or a role the caller may not read, or a " +
			"page of such a role or session, and " +
			"no read of a node, so it costs about what that read's statement " +
			"costs, without that read's node reads, shaping and encoding. 404 NOT_FOUND for an issue that does not exist, the " +
			"caller may not see, or of a project the caller may not read.",
		Handler:  (&Server{Server: s}).getReferenceRowCountV2,
		Resource: "reference-row-count", Kind: routing.KindReport,
		Query: referencedByCountV2Query{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: referencedByCountV2{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, referenceInvalidRefusal, referencedByIncompleteRefusal, core.ActingSessionMismatchRefusal,
			{Condition: apicode.ReferenceNodeMissing, Code: apicode.NotFound},
		},
	}
})
