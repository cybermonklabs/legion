package conversations

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var RoutePostV1CommentsIdResolve = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/comments/{id}/resolve",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Resolve a comment thread.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).resolveComment(arg0, arg1)
	},
	Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: s}).rereadComment(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass: routing.ScopeProject,
	Delegation: routing.DelegationResolve,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedComment{}, Request: core.ActorInput{}, OptionalRequest: true},
})
