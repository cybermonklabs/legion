package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/references",
	Caller:  core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:   core.SightPathForAPI,
	Description: "Cross-references to and from a document." +
		" The outgoing list contains the artifact's visible mentions, including links written in its blocks. " +
		"A block target keeps its own kind and ID. It has its document in artifact while the current document " +
		"contains that block. The referenced_by list includes each visible item or document that cites the " +
		"artifact or any current block of the artifact. It lists each source once, not the block in that " +
		"source that contains the link.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).getArtifactReferences(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/artifacts/{id}/references"),
	ID:        &core.IdRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:      core.ReadEntry{Writes: core.ReadWritesNothingForAPI, AsOf: core.AsOfNoHistoryForAPI},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: core.ArtifactReferencesRead{}},
})
