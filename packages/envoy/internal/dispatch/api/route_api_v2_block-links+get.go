package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodGet, Pattern: "/block-links", Caller: callerRule{Kind: callerSignedIn}, Versions: onlyV2,
		OwnerRules: []store.OwnerRule{store.OwnerLookupAskEditEvents},
		Read:       declaredRead("GET /api/v1/block-links"),
		Description: "Links from blocks of one document to blocks of another: from=<document ref> and to=<document " +
			"ref> (dispatch://KEY/spec, dispatch://KEY/artifact/<slug> or dispatch://PROJECT/artifact/<slug>; one " +
			"document may be both), newest first; a link counts only while both its blocks are " +
			"current blocks of their documents. from and to the two document " +
			"nodes; limit 1 to 200 (default 50) and offset. A from or a to that names no document reference is 400 " +
			"INVALID_REFERENCE, and one naming a document that does not exist 404 ARTIFACT_NOT_FOUND.",
		Handler:  s.getBlockLinksV2,
		Resource: "block-links", Kind: kindCollection,
		Query:    blockLinksV2Query{},
		Shape:    routeShape{Status: http.StatusOK, Response: blockLinksV2{}},
		Refusals: listRefusals(documentMissingRefusal, referenceInvalidRefusal),
	}
})
