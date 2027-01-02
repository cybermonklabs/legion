package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/session-moves/{session_id}", Versions: routing.OnlyInternal,
		Internal: core.InternalAddress{Programs: []core.Program{core.TheoremSession, core.SessionWatch}},
		Description: "Move a session to another Sandbox. With reserved, the session's own live box reserves the move, with the proof of its current Envoy registration. " +
			"The reservation ends after 15 minutes, and a repeat is refused while it holds. " +
			"With assigned, the session watch records the next Sandbox of the session, under the generation of its record. " +
			"Another Sandbox needs a later generation, and a repeat of the current one answers the same. " +
			"With consumed, the watch spends the reservation of the Sandbox that it started. A repeat answers the same.",
		Resource: "session-moves", Kind: routing.KindItem, Key: "{session_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: sessionMoveChange{}, Sensitive: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: sessionMoveChanged{}},
		By:    core.CaseChoice{Value: "state"},
		Cases: core.Cases{
			"reserved": {Entry: sessionMoveStep(reserveMoveRow(s), "reservation", sessionMoveReserveInput{}, sessionMoveAnswer{}, (&Server{Server: s}).putSessionMoveReservation)},
			"assigned": {Entry: sessionMoveStep(assignMoveRow(s), "assignment", sessionMoveAssignment{}, sessionMoveAssigned{}, (&Server{Server: s}).assignSessionMove)},
			"consumed": {Entry: sessionMoveStep(consumeMoveRow(s), "consumption", sessionMoveConsumption{}, sessionMoveConsumed{}, (&Server{Server: s}).consumeSessionMove)},
		},
		NoSession: true,
	}
})

func sessionMoveStep(row core.RouteRow, step string, body, answer any, handler http.HandlerFunc) core.RouteRow {
	row.Method, row.Pattern, row.Resource, row.Kind = http.MethodPut, "/session-moves/{session_id}/"+step, step, routing.KindSingleton
	row.Body.Type, row.Handler = body, handler
	row.Shape = core.RouteShape{Status: http.StatusOK, Response: answer}
	return row
}
