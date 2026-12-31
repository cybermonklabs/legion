//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/compactions",
	Caller:      core.CallerRule{Kind: core.CallerSignedInForAPI},
	Sight:       core.SightPathForAPI,
	Description: "Test hook: compact the document's stored rows now. A positive hold_ms releases its armed pause after that many milliseconds, at most 60000.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).forceCompaction(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: core.ScopeProjectForAPI,
	ID:         &core.IdRoute{Reason: "a test hook's document id, naming the document a compaction will reach"},
	Shape:      core.RouteShape{Status: http.StatusOK, Request: forceCompactionInput{}, Response: docs.ForcedCompaction{}},
})
