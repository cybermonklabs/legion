package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Going:       goingapi.Declared{LeftOut: "it is the command bar's own route"},
		Sight:       core.SightOwnForAPI,
		Description: "Stop an answer owned by the calling credential. Once a project is private, another personal token of the same person is another caller, and a credential that lists a private project which it doesn't see gets 404 GOING_REQUEST_NOT_FOUND for a question of no project, because the answer can hold that project's words. A limited member is held to this while every project is public too. Omit reason or use stopped for Stop. Use superseded when another question replaces it. A repeat returns the original cancellation time and keeps the first ending.",
		Handler:     (&Server{Server: s}).cancelGoingRequest,
		Resource:    "cancellation", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: goingCancelInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: goingCancellation{}},
		Scope: core.ScopeSessionForAPI,
		IDs:   &core.IdRoute{Reason: "a going request's id, resolved only for its author"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, goingRequestMissingRefusal,
			{Condition: apicode.GoingCancelReasonInvalid, Code: apicode.InvalidBody},
		},
	}
})
