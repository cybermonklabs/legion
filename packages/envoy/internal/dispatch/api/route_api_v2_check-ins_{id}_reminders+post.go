package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/check-ins/{id}/reminders", Caller: core.CallerRule{Kind: core.CallerBearerForAPI, Refusal: apicode.CheckInOtherSession}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightOwnForAPI,
		Description: "Record that the agent session the check-in names gave itself the check-in's prompt for the due time that " +
			"came. Under a bearer credential, by that session alone: it names itself in actor where its credential proves " +
			"none, and a person's cookie or another session is 403 CHECK_IN_OTHER_SESSION. The record takes the due time, " +
			"one interval after the start of the interval, and the prompt as text, and starts the next interval at now, " +
			"Dispatch's check-in clock: a session that starts after three due times passed gets one reminder, and the next " +
			"due time is one interval after it. It appends check_in.reminded, which reaches no subscriber and is a record " +
			"of the issue that no issue owns (issue_key null, payload.issue), so it moves no unread mark and no update " +
			"time of the issue, and writes no comment, so the owner's thread stays as it was. Answers 201 with the " +
			"reminder (id, due_at, recorded_at and message, the whole text for the agent, which Dispatch composes and " +
			"the session gives unchanged; GET /api/v2/issues/{key}/check-in answers the prompt alone as the reminder's text), next_due_at and now. Before the due time, 409 CHECK_IN_NOT_DUE, " +
			"whose body has due_at and now as members: a second record at one due time is early. 409 CHECK_IN_REMOVED for " +
			"a removed check-in, 409 ISSUE_CLOSED while its issue is closed, 409 CHECK_IN_PAUSED while it is paused. 404 " +
			"CHECK_IN_NOT_FOUND for an id no check-in has, and the same 404 for a check-in of a project the caller " +
			"cannot see, unless the credential proves the session the check-in names.",
		Handler:  (&server{Server: s}).recordCheckInReminder,
		Resource: "reminders", Kind: core.KindCollectionForAPI, Key: "{id}",
		Body: core.RequestBodyForAPI{Kind: core.BodyJSONForAPI, Type: core.ActorInput{}, Optional: true},
		Shape: core.RouteShape{Status: http.StatusCreated, Response: recordedCheckInReminder{},
			Refusals: []core.RouteAnswer{{Status: http.StatusConflict, Body: checkInNotDueBody{}}}},
		Scope: core.ScopeSessionForAPI,
		KeyedFor: func(*http.Request) (core.KeyedRoute, bool) {
			return core.KeyedRoute{ReadsRow: (&server{Server: s}).canReplayCheckInReminder}, true
		},
		IDs:       &core.IdRoute{Reason: "a check-in's id, which the handler reads for the session it names"},
		NoCommand: "program-only:check-ins",
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, checkInIDUnknownRefusal, checkInOtherSessionRefusal, checkInRemovedRefusal,
			core.IssueClosedRefusal, checkInPausedRefusal, checkInNotDueRefusal,
		},
	}
})
