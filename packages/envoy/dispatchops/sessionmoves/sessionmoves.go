// Package sessionmoves declares the calls that record on which Sandbox a session runs: a box reserves
// the move of its own session, and the session watch writes that the session has moved. They are two
// operations, since two programs make them, each with its own rule of who may call. Package access of
// internal/dispatch/api holds the handlers (SessionMoveOperations).
package sessionmoves

import (
	"net/http"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// OwnerManagesSessionMoves reserves the verified live session's own move, or reads and changes
// assignments for a configured session-watch credential after its capability checks.
const OwnerManagesSessionMoves ownerrule.Rule = "manage a verified session's Sandbox move"

// Operations is the module's set.
var Operations = routing.NewSet("sessionmoves", routing.Policy{
	Versions:     routing.OnlyInternal,
	Resource:     "session-moves",
	Kind:         routing.KindItem,
	Key:          "{session_id}",
	NoSession:    true,
	CacheControl: NotStored,
})

// NotStored is the Cache-Control of every answer of a session move.
const NotStored = "no-store"

// The states that the session watch writes.
const (
	Assigned = "assigned"
	Consumed = "consumed"
)

var (
	valueInvalid  = apicode.Refusal{Condition: apicode.ValueInvalid, Code: apicode.InvalidInput}
	undeclaredKey = apicode.Refusal{Condition: apicode.QueryKeyUndeclared, Code: apicode.QueryKeyUnknown}
)

// Reserve is the box's call.
var Reserve = routing.Declare(Operations, routing.Operation[ReserveInput, ReserveAnswer]{
	Huma: huma.Operation{
		Method:        http.MethodPut,
		Path:          "/session-moves/{session_id}",
		DefaultStatus: http.StatusCreated,
		Description: "Reserve the move of this session's own id onto the Sandbox that a move staged for it, so that the session watch " +
			"records the id on the Sandbox and the pod runs under it: asks, claims, subscriptions and messages stay with the id. " +
			"Only the session's own box sign-in token, which the secrets broker minted from its box's Google identity, may " +
			"reserve, and only while Envoy lists the session live, its current registration uses that token's key, and " +
			"registration_proof matches the proof that Envoy returned to that registration. Another session's id in the path, an empty or " +
			"wrong proof, a pod's token and an empty DISPATCH_SESSION_MOVE_CONSUMERS list are 403 NOT_AUTHOR. " +
			"The watch consumes a reservation once, within 15 minutes, for that Sandbox alone. A reservation that still holds is not replaced: " +
			"a second one of the session is 403 NOT_AUTHOR, and so is one for a Sandbox that has a move already. " +
			"The body holds a secret, so a body that does not fit is refused in words that say nothing of it.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerBoxSession},
		Sight:  routing.SightOwn, OnRequestPool: true,
		Scope: routing.ScopeSession, NoRequestKey: true,
		OwnerRules: []ownerrule.Rule{OwnerManagesSessionMoves},
		Programs:   []routing.Program{routing.TheoremSession},
		NoCommand:  "program-only:session-move",
		Refusals: []apicode.Refusal{
			valueInvalid, undeclaredKey,
			{Condition: apicode.NotTheAuthor, Code: apicode.NotAuthor},
			{Condition: apicode.EnvoyUnreachable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
		},
	},
	Body: routing.BodyForm{Sensitive: true},
})

// Record is the session watch's call.
var Record = routing.Declare(Operations, routing.Operation[RecordInput, RecordAnswer]{
	Huma: huma.Operation{
		Method: http.MethodPatch,
		Path:   "/session-moves/{session_id}",
		Description: "Write that a session has moved onto a Sandbox. state is consumed for a move that the session's box reserved, and assigned for a move " +
			"between Sandboxes, which nobody reserves. Only a verified service-account token whose subject and issuer an entry of " +
			"DISPATCH_SESSION_MOVE_CONSUMERS names may write it. " +
			"consumed: Dispatch checks the session and person, an owner label or a full login, against the reservation of sandbox_uid before it consumes it. " +
			"A repeat for the current Sandbox answers the same and changes nothing. A reservation that is absent, or that expired before it was " +
			"consumed, is 404 SESSION_MOVE_NOT_FOUND. Another session or owner is 403 NOT_AUTHOR. A move that a later one superseded is 409 ALREADY_ACTIONED. " +
			"assigned: generation is the time of the watch record that moved the session, not of the request, and another Sandbox needs a strictly later one. " +
			"A repeat with the current Sandbox and its generation answers the same and changes nothing. For a session with no move yet, Dispatch takes the owner from Envoy. " +
			"Set legacy_source_sandbox_uid only for a stopped legacy source, and send the canonical full login. " +
			"Only the configured central watch can assign such a move. The stopped registration must be untagged and keyless, or " +
			"have a key for the configured legacy service. A source session that still has an Envoy registration (live, unresponsive " +
			"or gone but not yet removed) is 409 SESSION_MOVE_SOURCE_REGISTERED: repeat the assignment once the listener removes it. " +
			"The answer then also holds both Sandbox uids and the generation, with prior_registration only for a keyed legacy service, " +
			"and an exact repeat of it is answered without a read of Envoy.",
	},
	Policy: routing.Policy{
		Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer},
		Sight:  routing.SightOpenOnly, OnRequestPool: true,
		Scope: routing.ScopeSession, NoRequestKey: true,
		OwnerRules: []ownerrule.Rule{OwnerManagesSessionMoves},
		Programs:   []routing.Program{routing.SessionWatch},
		NoCommand:  "program-only:session-watch",
		Refusals: []apicode.Refusal{
			valueInvalid, undeclaredKey,
			{Condition: apicode.CallerConsumesNoSessionMoves, Code: apicode.SessionMoveConsumerRequired},
			{Condition: apicode.SessionMoveUnheld, Code: apicode.SessionMoveNotFound},
			{Condition: apicode.SessionMoveSandboxHeld, Code: apicode.AlreadyActioned},
			{Condition: apicode.SessionMoveStale, Code: apicode.AlreadyActioned},
			{Condition: apicode.SessionMoveOwnerConflict, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveSessionMismatch, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationNonPerson, Code: apicode.SessionMoveNonPerson},
			{Condition: apicode.SessionMoveRegistrationUnsupported, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveRegistrationUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacyWatchRequired, Code: apicode.SessionMoveConsumerRequired},
			{Condition: apicode.SessionMoveLegacyRegistryUnavailable, Code: apicode.EnvoyUnavailable},
			{Condition: apicode.SessionMoveLegacySourceRegistered, Code: apicode.SessionMoveSourceRegistered},
			{Condition: apicode.SessionMoveLegacyRegistrationConflict, Code: apicode.NotAuthor},
			{Condition: apicode.SessionMoveLegacyBoxReserved, Code: apicode.AlreadyActioned},
		},
	},
})

type ReserveInput struct {
	routing.Chain
	SessionID string `path:"session_id" doc:"The caller's own session."`
	Body      NewReservation
}

type NewReservation struct {
	SandboxUID        string `json:"sandbox_uid" required:"true" format:"uuid" doc:"The uid of the Sandbox that the move staged for this session, in lower case."`
	RegistrationProof string `json:"registration_proof" required:"true" doc:"The proof that its current Envoy registration returned to this session. Send it in the body only."`
}

type ReserveAnswer struct {
	CacheControl string `header:"Cache-Control" doc:"no-store"`
	Body         Reservation
}

type Reservation struct {
	SessionID  string    `json:"session_id" doc:"The session whose id the Sandbox is to run under."`
	SandboxUID string    `json:"sandbox_uid" format:"uuid" doc:"The Sandbox that the reservation names."`
	ExpiresAt  time.Time `json:"expires_at" doc:"When the reservation can no longer be consumed."`
}

type RecordInput struct {
	routing.Chain
	SessionID string `path:"session_id" pattern:"^\\S+$" doc:"The session that moved."`
	Body      MoveRecord
}

type MoveRecord struct {
	State                  string  `json:"state" required:"true" enum:"assigned,consumed"`
	SandboxUID             string  `json:"sandbox_uid" required:"true" format:"uuid" doc:"The uid of the Sandbox that the session moved onto, in lower case."`
	Person                 string  `json:"person" required:"true" pattern:"\\S" doc:"The session's owner, as a label or a full login. A legacy move needs the canonical full login."`
	Generation             *string `json:"generation,omitempty" format:"date-time" pattern:"^\\d{4}-\\d{2}-\\d{2}T\\d{2}:\\d{2}:\\d{2}(\\.\\d{1,9})?(Z|\\+00:00)$" doc:"With assigned alone, which requires it: an RFC 3339 time in UTC, with up to nine fractional digits."`
	LegacySourceSandboxUID *string `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" doc:"With assigned alone: the stopped source Sandbox of a legacy move."`
}

type RecordAnswer struct {
	CacheControl string `header:"Cache-Control" doc:"no-store"`
	Body         Move
}

type Move struct {
	SessionID              string                         `json:"session_id"`
	Person                 string                         `json:"person" doc:"The full login of the session's owner."`
	SandboxUID             string                         `json:"sandbox_uid,omitempty" format:"uuid" doc:"For a legacy move, the Sandbox that the session moved onto."`
	LegacySourceSandboxUID string                         `json:"legacy_source_sandbox_uid,omitempty" format:"uuid" doc:"For a legacy move, the source Sandbox."`
	Generation             string                         `json:"generation,omitempty" format:"date-time" doc:"For a legacy move, the recorded generation in UTC."`
	PriorRegistration      *cipheroauth.PriorRegistration `json:"prior_registration,omitempty" doc:"For a legacy move of a keyed legacy service alone."`
}
