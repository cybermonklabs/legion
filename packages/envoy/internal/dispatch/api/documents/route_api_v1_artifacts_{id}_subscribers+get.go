package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/subscribers",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Sessions subscribed to a document's topics, and each session with an open unsubscribe request on the document that Envoy still knows, for every authenticated caller that sees the document's project. A session the caller may not see is not listed; a document that does not exist, or is of a project the caller does not see, is 404 ARTIFACT_NOT_FOUND. Where Envoy could not read what every agent follows, the answer is 503 ENVOY_UNAVAILABLE, and GET /api/v2/artifacts/{id}/subscribers gives the list and says that it is incomplete.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listArtifactSubscribers(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/subscribers"),
	ID:        &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: []conversationkit.Subscriber{}},
})
