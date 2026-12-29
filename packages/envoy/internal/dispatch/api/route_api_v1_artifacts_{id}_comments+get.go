package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/comments",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "List a document's comments. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304." +
		" The list includes suggestions. The document must not belong to an issue or to an agent " +
		"conversation.",
	Handler:      (*server).listArtifactComments,
	Successor:    successorIs(http.MethodGet, "/artifacts/{id}/comments"),
	ID:           &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfCommentListAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: []displaymodel.ShapedComment{}, Params: asOfQuery{}},
	AbsentFields: asof.CommentFields("/*"),
})
