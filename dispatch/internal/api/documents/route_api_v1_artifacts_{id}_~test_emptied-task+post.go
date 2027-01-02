//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/artifacts/{id}/_test/emptied-task",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Test hook: append, with no editor, a task item whose first paragraph is empty and that holds a list, a task B under it, as a document already stored holds one, so the emptied-task browser test opens such a document.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).injectArtifactEmptiedTask(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent},
})
