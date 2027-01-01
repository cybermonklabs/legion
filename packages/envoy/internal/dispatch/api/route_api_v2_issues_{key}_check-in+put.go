package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/check-in", Caller: core.CallerRule{Kind: core.CallerPersonForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Description: "Turn on, change, move, pause or resume the issue's check-in, with a person's credential: the named agent " +
			"session is due the prompt every interval_hours in one comment thread of the issue, and an issue has one check-in " +
			"that is not removed. thread_id names a comment of the issue, and the check-in takes the thread that holds it. " +
			"With no check-in, the body names thread_id and session_id and the write turns one on (201): the caller becomes " +
			"its owner and takes part in the thread, where a post that was unread stays unread, and a check-in with no prompt or interval_hours " +
			"takes the default prompt and comes every 2 hours. With a check-in, only its owner writes; anyone else is 403 " +
			"CHECK_IN_NOT_OWNER, also a person whose turn-on another person's turn-on at the same moment beat. Dispatch " +
			"checks the body before the owner, so a body that is 400 CHECK_IN_INPUT for the owner is 400 CHECK_IN_INPUT " +
			"for anyone else too, and checks thread_id after the owner, so a thread_id that is 400 CHECK_IN_THREAD_KIND " +
			"for the owner is 403 CHECK_IN_NOT_OWNER for anyone else. A thread_id " +
			"of another thread moves the check-in (201): the check-in of the old thread is removed and keeps its reminders " +
			"there, and a new one starts in the new thread with the session, prompt, interval_hours and state the body " +
			"gives, else the old ones, its next due time one interval after the move, and no former reminder counted " +
			"toward its silence. Any other body changes session_id, prompt, interval_hours or state (200): a resume starts " +
			"a new interval from now, and a change of the session, prompt or interval keeps the start of the interval, so " +
			"the next due time moves with the interval. session_id names a session Dispatch knows from its roster or history, " +
			"or one the Envoy listener lists now, else 400 CHECK_IN_INPUT; a session the caller may not see answers as one nobody " +
			"knows. Each change appends one check_in.changed (created, " +
			"moved, agent, settings, paused or resumed); a body that changes nothing writes nothing. 400 " +
			"CHECK_IN_THREAD_KIND where thread_id names no comment of the issue, a comment of an ask's thread, of a " +
			"thread with no first comment, or of a thread whose first comment is deleted, where no answer can be posted. " +
			"A delete of the first comment of the check-in's thread removes the check-in. 404 ISSUE_NOT_FOUND for an issue that does not exist or that the caller may " +
			"not read.",
		Going: goingapi.Declared{
			Row: "Set the agent check-in on", Example: "have the release session check in here every 4 hours",
			Records: map[string]string{"session_id": "GET /agents", "thread_id": "GET /issues/{key}/comments"},
			Words: map[string]string{
				"interval_hours": "hours between check-ins", "prompt": "prompt", "session_id": "agent session",
				"state": "state", "thread_id": "comment thread",
			},
		},
		Handler:  (&server{Server: s}).putCheckIn,
		Resource: "check-in", Kind: core.KindSingletonForAPI,
		Body:  core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: checkInInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: checkInView{}, Also: []core.RouteAnswer{{Status: http.StatusOK, Body: checkInView{}}}},
		Going: goingapi.Declared{Row: "Set the check-in of", Words: map[string]string{
			"interval_hours": "hours between reminders", "prompt": "prompt", "session_id": "agent session", "state": "state", "thread_id": "comment thread",
		}, Example: "have the release session check in on this thread every 4 hours"},
		Scope: core.ScopeProjectForAPI, ProjectOf: core.ProjectPathIssueForAPI, HidesRow: missingCheckInIssue,
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, checkInThreadKindRefusal, checkInOffAnIssueRefusal,
			checkInInputRefusal, checkInNotOwnerRefusal,
		},
	}
})
