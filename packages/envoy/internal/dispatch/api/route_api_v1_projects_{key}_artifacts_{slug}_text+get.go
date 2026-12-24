package api

import (
	"net/http"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/artifacts/{slug}/text", ProjectOf: projectPathProject, DocumentOwner: DocumentOwnerProject,
	Auth:  authAny,
	Sight: SightPath,
	Description: "A project document's canonical markdown, whole-document token, version, unsettled and asks, by slug or unambiguous filename, as GET /api/v1/artifacts/{id}/text answers them with and without Dispatch-Asks: 1, and each ask block's state and answer in asks: version is the newest version whose stored markdown is that markdown, and " + unsettledText + "; ?blocks=true carries its blocks beside them, from the one tree." +
		" The document belongs directly to the project, not to an issue.",
	Handler:   (*server).getArtifactText,
	Successor: deletedFor(http.MethodGet, "/projects/{key}/artifacts?issue=none&slug={slug}&include=text"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory, WriteNote: docsCompactionNote},
	Shape: routeShape{
		Status: http.StatusOK, Response: artifactText{}, Params: artifactTextQuery{},
		Refusals: []routeAnswer{{Status: http.StatusConflict, Body: outsideSchemaText{}}},
	},
	VariesOnAsks: true,
})
