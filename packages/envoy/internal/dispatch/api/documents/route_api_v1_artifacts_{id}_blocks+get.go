package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/blocks",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "A document's blocks with markdown ranges, tokens, reference counts and each block's embedding, where meaning search stands on it (embedded, pending, or none while no window covers it); a typed block carries attributes, its type's attributes in declaration order as its opening line writes them ({name, value, kind}, the value unescaped and unquoted and the kind the one the block schema declares it, so a reader follows a block[] value as the pointers it holds, reads a minutes value, a JSON number, as whole minutes, and reads every other kind as text), and a table block lists its rows and cells by the indexes delete_row and delete_column take.",
	Handler:     func(s *core.Server, w http.ResponseWriter, r *http.Request) { Of(s).GetArtifactBlocks(w, r) },
	Successor:   core.DeletedFor(http.MethodGet, "/artifacts/{id}?include=blocks"),
	ID:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:        routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory, WriteNote: core.DocsCompactionNote},
	Shape:       core.RouteShape{Status: http.StatusOK, Response: []model.ArtifactBlock{}},
})
