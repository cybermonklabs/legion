package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodDelete, Pattern: "/priorities/{id}", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Delete a priority, a bearer naming its session in actor: its state is written gone and no row is " +
			"removed, so the listing answers without it while its acts still name who ended it and when. A priority " +
			"already gone is 404 PRIORITY_NOT_FOUND, as is an id no priority carries; 204 otherwise. A credential scoped " +
			"to one project is refused.",
		Going:    goingapi.Declared{Row: "Delete", Example: "remove the mobile app priority"},
		Handler:  (&Server{Server: s}).deletePriorityV2,
		Resource: "priorities", Kind: routing.KindItem, Key: "{id}",
		Body:        routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape:       core.RouteShape{Status: http.StatusNoContent},
		Scope:       routing.ScopeDeployment,
		IDs:         &routing.IDRoute{Reason: "a priority id, a slug of its own and no uuid at all"},
		Refusals:    []apicode.Refusal{core.UndeclaredKeyRefusal, priorityMissingRefusal},
		RefusalForm: routing.RefusalProblem,
	}
})
