package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/folders", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "List every live folder of the issue that issue= names, at any depth, oldest first: each with its id, " +
			"issue_key, project, name, parent_id (the folder it is filed in, null at the top of the list), documents (the ids " +
			"of the live documents filed directly in it) and who made it and when. A document filed in no folder stands at " +
			"the top. issue= is required. {items, total, limit, offset}. 404 ISSUE_NOT_FOUND for an issue that does not " +
			"exist and, with the same words, for one the caller may not see.",
		Handler:  (&Server{Server: s}).listFoldersV2,
		Resource: "folders", Kind: routing.KindCollection, Key: "{id}",
		Query:    folderListQuery{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[FolderV2]{}},
		Refusals: core.ListRefusals(documentkit.IssueMissingRefusal),
	}
})
