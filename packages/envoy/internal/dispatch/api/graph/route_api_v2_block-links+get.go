package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/block-links", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightUntilPrivate,
		Read:  s.DeclaredRead("GET /api/v1/block-links"),
		Description: "Links from blocks of one document to blocks of another: from=<document ref> and to=<document " +
			"ref> (dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>; one " +
			"document may be both), newest first; a link counts only while both its blocks are " +
			"current blocks of their documents. from and to the two document " +
			"nodes; limit 1 to 200 (default 50) and offset. A from or a to that names no document reference is 400 " +
			"INVALID_REFERENCE, and one naming a document that does not exist 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getBlockLinksV2,
		Resource: "block-links", Kind: routing.KindCollection,
		Query:       blockLinksV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: blockLinksV2{}},
		Refusals:    core.ListRefusals(core.DocumentMissingRefusal, referenceInvalidRefusal),
		RefusalForm: routing.RefusalProblem,
	}
})
