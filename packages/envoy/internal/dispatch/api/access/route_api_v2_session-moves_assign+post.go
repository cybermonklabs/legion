package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/session-moves/assign", Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer}, Versions: routing.OnlyV2,
		Sight: routing.SightOpenOnly,
		Description: "Record the next Sandbox for a session. Only a verified service-account token whose subject " +
			"and issuer DISPATCH_SESSION_MOVE_CONSUMERS lists can record an assignment. Send the generation from the watch's " +
			"record, not the report's send time. The person must match the recorded owner. Without a reservation or prior " +
			"assignment, Dispatch verifies the owner from the live Envoy registration or the authenticated record of a " +
			"stopped session. If Envoy cannot confirm the owner, retry after 503 ENVOY_UNAVAILABLE. A confirmed registration " +
			"that is neither a person nor a service is a final 403 NOT_AUTHOR, not the service-only 403 SESSION_MOVE_NON_PERSON. " +
			"A retry of the current assignment returns it unchanged. " +
			"A different Sandbox requires a strictly later generation.",
		Handler: (&Server{Server: s}).assignSessionMove, Resource: "assign", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: sessionMoveAssignInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.SessionMoveRegistrationUnsupported, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
