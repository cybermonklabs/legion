package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/session-moves/consume", Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesSessionMoves},
		Description: "Consume a live session move reservation for a Sandbox uid. Send the expected session id and owner label or full login. " +
			"Dispatch checks both against the reservation before consuming it. A retry for the current Sandbox returns the assignment unchanged. " +
			"Only a verified service-account token whose subject and issuer an entry of DISPATCH_SESSION_MOVE_CONSUMERS names " +
			"(the session watch) consumes one; while the setting lists any entry, an unlisted service-account token is " +
			"401 UNAUTHORIZED here as on every route, and every other caller with a credential, any broker token among them, " +
			"is 403 SESSION_MOVE_CONSUMER_REQUIRED (a restricted member 403 RESTRICTED_MEMBER) before anything is read. An absent reservation or one that expired without " +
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
