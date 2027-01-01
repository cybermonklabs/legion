package checkins

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/agents/{session_id}/check-ins", Caller: routing.Caller{Kind: routing.CallerNamedSession, NativeSessionID: true}, Versions: routing.OnlyV2,
		Sight: routing.SightOwn, Read: core.ReadNoHistory,
		Description: "The check-ins that name the session the path names and are not removed, the oldest first: each one's " +
			"issue_key, thread_id and thread_url (dispatch://<issue_key>/comment/<thread_id>), state (active or paused), " +
			"issue_open, interval_hours, the check-in's prompt and next_due_at, which is null while the check-in is paused or " +
			"its issue is closed. now is Dispatch's check-in clock at the read: the session waits next_due_at - now " +
			"and then records with POST /api/v2/issues/{key}/check-in/reminders, using issue_key in the path and id " +
			"as check_in_id in the body. The list includes only check-ins of issues the credential can read. Under a " +
			"bearer credential, for the session itself alone: a credential that proves another session and a person's " +
			"cookie are 403 SESSION_SCOPE. A credential that proves no session reads as the session the path names and is 403 SESSION_SCOPE where session= " +
			"names another. To such a credential, a session that Dispatch's records place in a private project the caller may " +
			"not read answers an empty list, as a session with no check-in does, unless a secrets-broker token proved that " +
			"session last for the caller's own person. Where the credential proves the " +
			"session, a session= that names another is 403 ACTOR_SESSION_MISMATCH. A session_id that is no session id " +
			"is 400 INVALID_SESSION_ID.",
		Handler:  (&Server{Server: s}).listSessionCheckIns,
		Resource: "check-ins", Kind: routing.KindReport,
		Shape:     core.RouteShape{Status: http.StatusOK, Response: sessionCheckInsView{}},
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, core.SessionIDMalformedRefusal, checkInsOfAnotherSession, core.ActingSessionMismatchRefusal},
	}
})
