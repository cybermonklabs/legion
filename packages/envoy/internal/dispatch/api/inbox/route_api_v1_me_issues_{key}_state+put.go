package inbox

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/issues/{key}/state",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightPath,
	ProjectOf:   routing.ProjectPathIssue,
	Description: "Update the caller's read state for an issue. last_read_seq is from 0 to 2147483647 (the largest event position the store holds); any other is 400 INVALID_STATE.",
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).putUserState(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=issue", "id={key}"),
	WriteClass:  routing.ScopeSession,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.UserIssueState{}, Request: userIssueStateInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: userStateStaleError{}}},
	},
})
