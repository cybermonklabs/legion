package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodDelete,
	Pattern:     "/api/v1/me/asks/{id}/snooze",
	Caller:      core.CallerRule{Kind: core.CallerPersonForAPI},
	Sight:       core.SightPathForAPI,
	ProjectOf:   core.ProjectPathAskForAPI,
	Description: "Un-snooze an inbox row for the caller.",
	Handler:     askRoute((*askroutes.Routes).DeleteSnooze),
	GoingExempt: core.GoingWriteNoToolYet,
	Successor:   core.SuccessorIs(http.MethodPatch, "/me/marks/{kind}/{id}", "kind=ask"),
	WriteClass:  core.ScopeSessionForAPI,
	ID:          &core.IdRoute{Kind: "ask", NoNotFound: true},
	Shape:       core.RouteShape{Status: http.StatusNoContent},
})
