//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodPost,
	Pattern: "/api/v1/artifacts/{id}/_test/delete-mark",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Test hook: {action: mark} marks the document deleted by the caller and adds one to its count of deletes, " +
		"announcing the removal to every process and closing this process's room of it; {action: clear} clears the mark " +
		"and keeps the count. Answers 204. A mark of a marked document, and a clear of a live one, write nothing. An " +
		"artifact that is no document of an issue or a project is 400 ARTIFACT_KIND_MISMATCH.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).writeDeleteMarkHook(arg0, arg1)
	},
	TestHook:   true,
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Shape:      core.RouteShape{Status: http.StatusNoContent, Request: deleteMarkInput{}},
})
