package access

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/unsubscribe-requests", Caller: routing.Caller{Kind: routing.CallerNamedSession}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, Read: core.ReadNoHistory,
		Description: "The open unsubscribe requests of the session the path names, the oldest first by requested_at, " +
			"then by event id: event_id, the id the request's message has on Envoy (dispatch-<number>), topics, the " +
			"topics whose follow the session's own program is asked to end, and requested_at. A request stays open " +
			"until the program reports it with PUT .../{event_id}/report, which takes it out of the list and moves the " +
			"later ones up, so a program reads every page before its first report. A credential that proves the session " +
			"reads its requests of every project, those the credential does not name and private ones it cannot see " +
			"included, so topics can name such a project. To a credential that proves no session, a session that " +
			"Dispatch's records place in a private project the caller may not read answers an empty page, as a session " +
			"with no request does, and the list leaves out a request about an issue or a document of such a project, unless " +
			"that session now acts for the caller's own person. " +
			"To a limited member the same holds for every issue and document that they may not read, and for every session " +
			"that is not their own agent. A personal token is refused every Legion daemon's session, known or not, " +
			"with 403 ACTOR_SESSION_MISMATCH. " +
			"Under a bearer credential, for the session itself alone: a credential that proves another " +
			"session and a person's cookie are 403 SESSION_SCOPE. A credential that proves no session reads as the " +
			"session the path names, and is 403 SESSION_SCOPE where session= names another. Where the credential " +
			"proves the session, a session= that names another is 403 ACTOR_SESSION_MISMATCH. limit 1 to 200 " +
			"(default 50) and offset. A session_id that is no session id is 400 INVALID_SESSION_ID.",
		Handler:  (&Server{Server: s}).listUnsubscribeRequestsV2,
		Resource: "unsubscribe-requests", Kind: routing.KindCollection, Key: "{event_id}", TimeFields: []string{"requested_at"},
		Query:     unsubscribeRequestsV2Query{},
		Shape:     core.RouteShape{Status: http.StatusOK, Response: core.Page[unsubscribeRequest]{}},
		NoCommand: "program-only:unsubscribe-requests",
		Refusals: core.ListRefusals(core.SessionIDMalformedRefusal, unsubscribeRequestNotTheSessionRefusal,
			core.ActingSessionMismatchRefusal),
	}
})
