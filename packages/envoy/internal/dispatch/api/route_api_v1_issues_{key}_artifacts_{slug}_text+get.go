package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/issues/{key}/artifacts/{slug}/text", ProjectOf: projectPathIssue, DocumentOwner: DocumentOwnerIssue,
	Auth:        authAny,
	Sight:       sightPath,
	Description: "An issue document's canonical markdown, whole-document token, version, unsettled and asks, by slug or unambiguous filename, as GET /api/v1/artifacts/{id}/text answers them with and without Dispatch-Asks: 1, and each ask block's state and answer in asks: version is the newest version whose stored markdown is that markdown, and " + unsettledText + "; ?blocks=true carries its blocks beside them, from the one tree.",
	Handler:     (*server).getArtifactText,
	Successor:   deletedFor(http.MethodGet, "/issues/{key}/artifacts?slug={slug}&include=text"),
	Read:        readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: docsCompactionNote},
	Judge:       &JudgeAdmission{Slug: "spec"},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactText{}, Params: artifactTextQuery{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: outsideSchemaText{}}},
	},
	VariesOnAsks: true,
})
