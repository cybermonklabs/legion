//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/artifacts/{id}/_test/ask-attributes",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: read the attributes each ask block of a document holds in this process's live tree, the tree a browser edits, which no rendering filters: {blocks: {block id: {attribute: value, ...}}}, every attribute but the block's id.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).getLiveAskAttributes(arg0, arg1)
	},
	TestHook: true,
	ID:       &routing.IDRoute{Reason: "a test hook's document id, naming a live room rather than a stored document"},
	Read:     routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape:    core.RouteShape{Status: http.StatusOK, Response: liveAskAttributes{}},
})
