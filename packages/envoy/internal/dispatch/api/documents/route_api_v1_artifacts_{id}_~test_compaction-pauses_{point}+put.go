//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/artifacts/{id}/_test/compaction-pauses/{point}",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: pause the next compaction after-fold, after it owns the document and folds its rows, before its write transaction.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).armCompactionPause(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
