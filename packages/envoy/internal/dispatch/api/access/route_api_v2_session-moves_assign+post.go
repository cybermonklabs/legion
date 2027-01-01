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
		Method: http.MethodPost, Pattern: "/session-moves/assign", Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerManagesSessionMoves},
		Description: "Record the next Sandbox for a session. The token's service-account subject and issuer must match " +
			"an entry in DISPATCH_SESSION_MOVE_CONSUMERS. Use the generation from the watch record, not the request time. " +
			"A different Sandbox requires a strictly later generation. For a regular move without a reservation or " +
			"assignment, Dispatch verifies the recorded owner in Envoy. " +
			"Set legacy_source_sandbox_uid only for a stopped legacy source, and send the canonical full login. " +
			"Only the configured central watch can assign a legacy move. The stopped registration must be untagged " +
			"and keyless, or have a key for the configured legacy service. A source session that still has an Envoy " +
			"registration (live, unresponsive or gone but not yet removed) is refused with 409 SESSION_MOVE_SOURCE_REGISTERED; " +
			"repeat the assignment once the listener removes it. " +
			"A legacy receipt includes both Sandbox UIDs and the generation, with prior_registration only for a " +
			"keyed legacy service. " +
			"An exact retry of the current legacy assignment returns the stored receipt without reading Envoy.",
		Handler: (&Server{Server: s}).assignSessionMove, Resource: "assign", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: sessionMoveAssignInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: sessionMoveAssigned{}},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.AskInvalidRefusal, sessionMoveConsumerRefusal, sessionMoveAssignedRefusal,
			sessionMoveOwnerRefusal, sessionMoveStaleRefusal,
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.SessionMoveRegistrationUnsupported, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacyWatchRequired, Code: apicode.SessionMoveConsumerRequired},
			{Condition: apicode.SessionMoveLegacyRegistryUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacySourceRegistered, Code: apicode.SessionMoveSourceRegistered},
			{Condition: apicode.SessionMoveLegacyRegistrationConflict, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveLegacyBoxReserved, Code: apicode.AlreadyActioned},
		},
		RefusalForm: routing.RefusalProblem,
	}
})
