package checkins

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/check-in/reminders", Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.CheckInOtherSession}, Versions: routing.OnlyV2,
		Sight:      routing.SightPath,
		OwnerRules: []ownerrule.Rule{store.OwnerFiltersTimelinePulls},
		Description: "Record that the agent session gave itself the check-in's prompt for the due time that came. " +
			"check_in_id names the check-in of the issue in the path. Under a bearer credential, by the named session alone: " +
			"it names itself in actor where its credential proves none, and a person's cookie or another session is 403 CHECK_IN_OTHER_SESSION. The record takes the due time, " +
			"one interval after the start of the interval, and the prompt as text, and starts the next interval at now, " +
			"Dispatch's check-in clock: a session that starts after three due times passed gets one reminder, and the next " +
			"due time is one interval after it. It appends check_in.reminded, which reaches no subscriber and is a record " +
			"of the issue that no issue owns (issue_key null, payload.issue), so it moves no unread mark and no update " +
			"time of the issue, and writes no comment, so the owner's thread stays as it was. Answers 201 with the " +
			"reminder (id, due_at, recorded_at and message, the whole text for the agent, which Dispatch composes and " +
			"the session gives unchanged; GET /api/v2/issues/{key}?include=check_in_reminders gives the prompt alone as the reminder's text), next_due_at and now. Before the due time, 409 CHECK_IN_NOT_DUE, " +
			"whose body has due_at and now as members: a second record at one due time is early. 409 CHECK_IN_REMOVED for " +
			"a removed check-in, 409 ISSUE_CLOSED while its issue is closed, 409 CHECK_IN_PAUSED while it is paused. 404 " +
			"CHECK_IN_NOT_FOUND for an id the issue does not have. 404 ISSUE_NOT_FOUND for an issue that does not exist " +
			"or that the credential cannot read.",
		Handler:  (&Server{Server: s}).recordCheckInReminder,
		Resource: "reminders", Kind: routing.KindCollection, Key: "{key}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: recordCheckInReminderInput{}},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: recordedCheckInReminder{},
			Refusals: []routing.StatusBody{{Status: http.StatusConflict, Body: checkInNotDueBody{}}}},
		Scope: routing.ScopeSession,
		KeyedFor: func(*http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{ReadsRow: (&Server{Server: s}).canReplayCheckInReminder}, true
		},
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			documentkit.IssueMissingRefusal,
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, checkInIDUnknownRefusal, checkInOtherSessionRefusal, checkInRemovedRefusal,
			core.IssueClosedRefusal, checkInPausedRefusal, checkInNotDueRefusal,
		},
	}
})
