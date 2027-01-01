package inbox

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodPut,
	Pattern:     "/api/v1/me/issues/{key}/state",
	Caller:      routing.Caller{Kind: routing.CallerPerson},
	Sight:       routing.SightPath,
	ProjectOf:   routing.ProjectPathIssue,
	Description: "Update the caller's read state for an issue. last_read_seq is from 0 to 2147483647 (the largest event position the store holds); any other is 400 INVALID_STATE.",
	Handler: func(apiMoveServer *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: apiMoveServer}).putUserState(arg0, arg1)
	},
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=issue", "id={key}"),
	WriteClass:  routing.ScopeSession,
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: model.UserIssueState{}, Request: userIssueStateInput{},
		Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: userStateStaleError{}}},
	},
})
