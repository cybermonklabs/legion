package access

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/agents/{session_id}/unsubscribe-requests/{event_id}/report", Caller: core.CallerRule{Kind: core.CallerNamedSessionForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Description: "The session's own program reports that it carried out one unsubscribe request, so the request is " +
			"open no longer: event_id is the one GET /api/v2/agents/{session_id}/unsubscribe-requests answers. Appends " +
			"subscription.removed with reported true on the issue or the document the request is about, which the " +
			"browser feed gets and no session is sent. 204, and 204 again for the same report, which writes nothing. " +
			"A credential that proves the session reports its requests of any project, one it does not name and a private " +
			"one it cannot see included. Under a bearer credential, for the session itself alone: a credential that proves no session " +
			"names it in actor (400 ACTOR_KIND otherwise), and another session and a person's cookie are 403 " +
			"SESSION_SCOPE. A credential that proves no session reports only the requests of the issues and documents " +
			"it sees, and any other answers as an unknown event_id; a repeat under the report's own Idempotency-Key still " +
			"gets its first 204, which tells nothing about the request. 404 UNSUBSCRIBE_REQUEST_NOT_FOUND for an event_id " +
			"that is malformed or unknown, of another session, or of an event that is no unsubscribe request. A " +
			"session_id that is no session id is 400 INVALID_SESSION_ID.",
		Handler:  (&Server{Server: s}).putUnsubscribeRequestReportV2,
		Resource: "report", Kind: core.KindSingletonForAPI, Key: "{event_id}",
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusNoContent},
		Scope: core.ScopeSessionForAPI, SessionPath: "session_id",
		NoCommand: "program-only:unsubscribe-requests",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.SessionIDMalformedRefusal, unsubscribeRequestMissingRefusal,
			unsubscribeRequestNotTheSessionRefusal,
		},
	}
})
