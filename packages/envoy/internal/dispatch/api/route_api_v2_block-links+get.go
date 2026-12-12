package api

import (
	"net/http"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/block-links", Auth: authAny, Versions: onlyV2,
		Read: declaredRead("GET /api/v1/block-links"),
		Description: "Links from blocks of one document to blocks of another: from=<document ref> and to=<document " +
			"ref> accept a reference to an issue spec, another issue document or a project document " +
			"(dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>; both may " +
			"name the same document). Dispatch parses each reference without applying the text index length limit. " +
			"Answers {from, to, items, total, limit, offset}, limit 1 to 200 (default 50) and offset, newest first. " +
			"from and to are the two document nodes. Each item contains kind, both block nodes, and the source " +
			"block's created_at and created_version for the link. Each document and block node exposes made_by, " +
			"made_at, changed_by, changed_at, parent and parent_version where available, and always state (live, " +
			"gone, proposed, settled or overtaken) and visibility (project, or author for a node its author alone " +
			"reads), defaulting to live and project when the node and tuple store holds no row for it. Both blocks " +
			"must still be current blocks of their documents, and a block[] pointer appears only while the target " +
			"has an allowed type. 400 INVALID_REFERENCE for an invalid document reference, 404 ARTIFACT_NOT_FOUND " +
			"for a missing document.",
		Handler:  s.getBlockLinksV2,
		Resource: "block-links", Kind: kindCollection,
		Query:    blockLinksV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: blockLinksV2{}},
		Refusals: listRefusals(documentMissingRefusal, referenceInvalidRefusal),
	}
})
