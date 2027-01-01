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
		Method: http.MethodPost, Pattern: "/session-moves", Caller: routing.Caller{Kind: routing.CallerBoxSession}, Versions: routing.OnlyV2,
		Sight:      routing.SightOwn,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesSessionMoves},
		Description: "Reserve the move of this session's own id onto the Sandbox a move staged for it, so the session watch " +
			"records that id on the Sandbox and the pod runs under it: asks, claims, subscriptions and messages stay with the id. " +
			"Only the session's own box sign-in token, which the secrets broker minted from its box's Google identity, may " +
			"reserve, and only while Envoy lists the session live, its current registration uses that token's key, and " +
			"registration_proof matches the proof Envoy returned to that registration. A missing or wrong proof, a pod's " +
			"token, or an empty DISPATCH_SESSION_MOVE_CONSUMERS list is 403 NOT_AUTHOR. Keep the list empty until " +
			"every Envoy listener that writes known-session records runs this build. The source session must register " +
			"through an upgraded listener before reserving a move. A reservation can be consumed once, within 15 minutes, " +
			"for that Sandbox uid alone. A session's live reservation is not replaced, and a Sandbox is reserved for one session.",
		Handler: (&Server{Server: s}).createSessionMove, Resource: "session-moves", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: sessionMoveReserveInput{}, Sensitive: true},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: sessionMoveAnswer{}},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-move",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskInvalidRefusal, core.NotAuthorRefusal, core.EnvoyUnreachableRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.JSONBodyNotJSON, Code: apicode.JSONContentType},
			core.JSONBodyInvalidRefusal,
			{Condition: apicode.BodyTooLarge, Code: apicode.RequestTooLarge},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
