package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/block-links",
	Auth:    authAny,
<<<<<<< 05a4f6ee
	Sight:   sightFiltered,
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	Sight:   sightUntilPrivate,
>>>>>>> origin/legion/i19-e812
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
	Handler:   (*server).getBlockLinks,
	Successor: successorIs(http.MethodGet, "/block-links"),
	Read:      readEntry{Writes: readWritesNothing, AsOf: asOfNoHistory},
	Shape:     routeShape{Status: http.StatusOK, Response: model.BlockLinks{}, Params: blockLinksQuery{}},
})
