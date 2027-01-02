package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/agents/{session_id}/unsubscribe-requests/{event_id}/report", Caller: routing.Caller{Kind: routing.CallerNamedSession}, Versions: routing.OnlyV2,
		Internal: core.InternalAddress{Programs: []core.Program{core.AgentPlugin}},
		Sight:    routing.SightOwn,
		Description: "The session's own program reports that it carried out one unsubscribe request, so the request is " +
			"open no longer: event_id is the one GET /api/v2/agents/{session_id}/unsubscribe-requests answers. Appends " +
			"subscription.removed with reported true on the issue or the document the request is about, which the " +
			"browser feed gets and no session is sent. 204, and 204 again for the same report, which writes nothing. " +
			"Where the credential proves the session, the request can be of any project, one the credential does not " +
			"name and a private one it cannot see included. Under a bearer credential, for the session itself alone: a " +
			"credential that proves no session names it in actor (400 ACTOR_KIND otherwise), and another session and a " +
			"person's cookie are 403 SESSION_SCOPE. 404 UNSUBSCRIBE_REQUEST_NOT_FOUND for an event_id that is malformed " +
			"or unknown, of another session, or of an event that is no unsubscribe request, and, to a credential that " +
			"proves no session, for a request about an issue or a document of a private project the caller may not read " +
			"and for every event_id of a session that Dispatch's records place in such a project, unless " +
			"that session now acts for the caller's own person. " +
			"To a limited member the same holds for every issue and document that they may not read, and for every session " +
			"that is not their own agent. A personal token is refused every Legion daemon's session, known or not, " +
			"with 403 ACTOR_SESSION_MISMATCH. A " +
			"session_id that is no session id is 400 INVALID_SESSION_ID.",
		Handler:  (&Server{Server: s}).putUnsubscribeRequestReportV2,
		Resource: "report", Kind: routing.KindSingleton, Key: "{event_id}",
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: routing.ScopeSession, SessionPath: "session_id",
		NoCommand: "program-only:unsubscribe-requests",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, core.SessionIDMalformedRefusal, unsubscribeRequestMissingRefusal,
			unsubscribeRequestNotTheSessionRefusal,
		},
	}
})
