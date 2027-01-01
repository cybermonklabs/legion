package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/session-moves/consume", Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesSessionMoves},
		Description: "Consume a live session move reservation for a Sandbox uid. Send the expected session id and owner label or full login. " +
			"Dispatch checks both against the reservation before consuming it. A retry for the current Sandbox returns the assignment unchanged. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_SESSION_MOVE_CONSUMERS names " +
			"(the session watch) consumes one. An unlisted verified service-account token gets 401 UNAUTHORIZED, even with the list empty. " +
			"Other authenticated callers get 403 SESSION_MOVE_CONSUMER_REQUIRED (a restricted member gets 403 RESTRICTED_MEMBER) before the reservation is read. An absent reservation or one that expired without " +
			"being consumed is 404 SESSION_MOVE_NOT_FOUND. A mismatched session or owner is 403 NOT_AUTHOR. A reservation or assignment superseded by a later assignment is 409 ALREADY_ACTIONED.",
		Handler: (&Server{Server: s}).consumeSessionMove, Resource: "consume", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: sessionMoveConsumeInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: sessionMoveConsumed{}},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveUnheldRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveSessionMismatch, Code: apicode.NotAuthor},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
