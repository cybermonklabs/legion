package going

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/going-requests/{id}/cancellation", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, OnRequestPool: true,
		OwnerRules:  []store.OwnerRule{store.OwnerReadsOwnAnswer, store.OwnerEndsOwnAnswer},
		Description: "Stop an answer owned by the calling credential. Once a project is private, another personal token of the same person is another caller, and a credential that lists a private project which it doesn't see gets 404 GOING_REQUEST_NOT_FOUND for a question of no project, because the answer can hold that project's words. A limited member is held to this while every project is public too. Omit reason or use stopped for Stop. Use superseded when another question replaces it. A repeat returns the original cancellation time and keeps the first ending.",
		Handler:     (&Server{Server: s}).cancelGoingRequest,
		Resource:    "cancellation", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: goingCancelInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusOK, Response: goingCancellation{}},
		Scope: routing.ScopeSession,
		IDs:   &routing.IDRoute{Reason: "a going request's id, resolved only for its author"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, goingRequestMissingRefusal,
			{Condition: apicode.GoingCancelReasonInvalid, Code: apicode.InvalidBody},
		},
	}
})
