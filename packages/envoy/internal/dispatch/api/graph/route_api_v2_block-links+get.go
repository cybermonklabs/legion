package graph

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/block-links", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOpenOnlyForAPI,
		Read:  core.ReadNoHistory,
		Description: "Links from blocks of one document to blocks of another: from=<document ref> and to=<document " +
			"ref> (dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>; one " +
			"document may be both), newest first; a link counts only while both its blocks are " +
			"current blocks of their documents, and a block[] pointer only while its target has an allowed type. " +
			"The answer's from and to are the two document nodes. Each link has its kind, both block nodes, and created_at and " +
			"created_version, when and in which version its source block wrote it. Each node has made_by, made_at, " +
			"changed_by, changed_at, parent and parent_version where available, and always state (live, gone, proposed, " +
			"settled or overtaken) and visibility (project, or author for a node its author alone reads), live and " +
			"project for a node the node and tuple store holds no row of. limit 1 to 200 (default 50) and offset. A from or a to that names no document reference is 400 " +
			"INVALID_REFERENCE, and one naming a document that does not exist 404 ARTIFACT_NOT_FOUND.",
		Handler:  (&Server{Server: s}).getBlockLinksV2,
		Resource: "block-links", Kind: core.KindCollectionForAPI,
		Query:       blockLinksV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: blockLinksV2{}},
		Refusals:    core.ListRefusals(core.DocumentMissingRefusal, referenceInvalidRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
