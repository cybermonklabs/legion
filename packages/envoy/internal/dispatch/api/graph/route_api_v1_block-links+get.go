package graph

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/block-links",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightOpenOnly,
	Description: "Links from blocks of one document to blocks of another: ?from=<document ref>&to=<document ref>; both block nodes, the edge kind, and when and in which version the source wrote each, newest first." +
		" from and to accept a reference to an issue spec, another issue document or a project document. Both " +
		"parameters can name the same document. Dispatch parses the reference without applying the text index " +
		"length limit. The response is {from, to, links}. Each link contains kind, both block nodes and the " +
		"source block’s created_at and created_version for the link. The newest link comes first. Each " +
		"document and block node exposes made_by, made_at, changed_by, changed_at, parent and parent_version " +
		"where available, and always state (live, gone, proposed, settled or overtaken) and visibility " +
		"(project, or author for a node its author alone reads), live and project for a node the node and " +
		"tuple store holds no row of. Both blocks must still be current. A block[] pointer appears only while the target " +
		"has an allowed type. An invalid document reference returns 400 INVALID_REFERENCE. A missing document " +
		"returns 404 NOT_FOUND.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getBlockLinks(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/block-links"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:     core.RouteShape{Status: http.StatusOK, Response: model.BlockLinks{}, Params: blockLinksQuery{}},
})
