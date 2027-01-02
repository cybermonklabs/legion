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
		Method: http.MethodPost, Pattern: "/sessions/owner-record", Caller: routing.Caller{Kind: routing.CallerSessionMoveConsumer}, Versions: routing.OnlyV2,
		Sight:      routing.SightOpenOnly,
		OwnerRules: []ownerrule.Rule{store.OwnerRecordsOwnerSessionRecord},
		Description: "Keep the record of a session as the owner of its actor holds it. The token's service-account subject and " +
			"issuer must match an entry in DISPATCH_SESSION_MOVE_CONSUMERS. The body holds every field: session_id; person, the " +
			"canonical full login <login>@<domain>; atespace, actor_uid and host_label, none of them empty; title, at most 512 " +
			"characters, empty allowed; state, suspended, running or ended; suspended_since, an RFC 3339 UTC timestamp where " +
			"state is suspended and null where state is running or ended; projects, an array of project keys, [] where the " +
			"token names none; and generation, an RFC 3339 UTC timestamp with up to nine fractional digits, the time of the " +
			"owner's saved change. Dispatch reads generation as Unix nanoseconds, never as text, keeps one record for each " +
			"session_id, and keeps a write only where its generation is strictly greater than that of the record it holds. It " +
			"answers 200 either way, with stored true where it kept the write, and stored false with the state and generation " +
			"of the record it holds where that is as great or greater, never 409, so an owner that sends again until Dispatch " +
			"answers stops. A body that breaks one of these rules is 400 INVALID_BODY, which the owner takes as final; Dispatch " +
			"answers no body problem with 401, 403, 404, 429 or 5xx. A suspended record lists the session as suspended where " +
			"the Envoy listener lists it unresponsive or no longer lists it, under the same session_id, to the session's own " +
			"person, and to another reader only where projects names at least one project, every project it names exists, " +
			"and the reader sees each of them. A record with projects [] is listed to its person alone. A running record " +
			"lists nothing. An ended record lists nothing and stays, with its generation, so that an older write that comes " +
			"late does not list the session again; the owner deletes its own record once Dispatch answered 200.",
		Handler: (&Server{Server: s}).recordOwnerSession, Resource: "owner-record", Kind: routing.KindCollection,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: ownerRecordInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: ownerRecordAnswer{}},
		Scope: routing.ScopeSession, NoRequestKey: true, NoSession: true,
		NoCommand: "program-only:session-watch",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, {Condition: apicode.OwnerRecordInputInvalid, Code: apicode.InvalidBody}, sessionMoveConsumerRefusal},
	}
})
