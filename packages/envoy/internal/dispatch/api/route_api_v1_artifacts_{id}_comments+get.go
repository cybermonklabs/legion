package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/comments", ProjectOf: projectPathArtifact, DocumentPath: DocumentByID,
	Auth: authAny,
	Description: "List a document's comments. The answer carries an ETag, which moves for every write the list shows, a delivery attempt that appends no event included; If-None-Match answers 304." +
		" The list includes suggestions. The document must not belong to an issue or to an agent " +
		"conversation.",
	Handler:   (*server).listArtifactComments,
	Successor: successorIs(http.MethodGet, "/artifacts/{id}/comments"),
	ID:        &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: asOfCommentListAtACut},
	Shape:     routeShape{Status: http.StatusOK, Response: []shapedComment{}, Params: asOfQuery{}},
	// A post gives no ask's wording: a comment gives only the id of the ask whose thread holds it,
	// and the text of the block that a reply names, a part of an ask too, is left out at every cut.
	AbsentFields: asof.CommentFields("/*"),
})
