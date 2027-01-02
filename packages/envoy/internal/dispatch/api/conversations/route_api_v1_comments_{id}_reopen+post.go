package conversations

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:     http.MethodPost,
	Pattern:    "/api/v1/comments/{id}/reopen",
	Caller:     routing.Caller{Kind: routing.CallerSignedIn},
	Sight:      routing.SightPath,
	OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree},
	Description: "Reopen a resolved comment thread. The reopen records the writer: a session names itself in actor where its credential proves none; a person's own credential - a browser cookie, or a personal token holding the person scope - is that person and names nothing." +
		" To reopen a thread, name its root comment, not a reply or a comment in an ask thread.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).reopenComment(arg0, arg1)
	},
	GoingExempt: core.GoingWriteLeftOutToolCall,
	Reread: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request, arg2 string, arg3 int, arg4 []byte) {
		(&Server{Server: s}).rereadComment(arg0, arg1, arg2, arg3, arg4)
	},
	Successor:  core.SuccessorIs(http.MethodPut, "/comments/{id}/state"),
	WriteClass: routing.ScopeProject,
	ID:         &routing.IDRoute{Kind: "comment", NotFound: apicode.NotFound},
	HidesRow:   core.MissingRowV1,
	Shape:      core.RouteShape{Status: http.StatusOK, Response: displaymodel.ShapedComment{}, Request: core.ActorInput{}, OptionalRequest: true},
})
