package checkins

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	recovery := core.RecoverableWrite[core.CommentRecovery]{
		Write: (&Server{Server: s}).recordCheckInReport, Replay: conversationkit.Of(s).ReplayComment,
	}.On(s)
	recovery.Keyed.ReadsRow = (&Server{Server: s}).canReplayCheckInReport
	return core.RouteRow{
		Method: http.MethodPost, Pattern: "/issues/{key}/check-in/reports", Caller: routing.Caller{Kind: routing.CallerBearer, Refusal: apicode.CheckInOtherSession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, TargetsPathIssue: true,
		OwnerRules: []ownerrule.Rule{store.OwnerFiltersTimelinePulls},
		Description: "Write the agent session's report at the check-in: a comment in the check-in's thread whose text Dispatch " +
			"writes from fields, and which stays a comment like any other. check_in_id names the check-in of the issue in the path. " +
			"Under a bearer credential, by the named session alone: it names itself in actor where its credential proves none, and a " +
			"person's cookie or another session is 403 CHECK_IN_OTHER_SESSION. The report counts for the due time of the newest " +
			"reminder to the session, and before its first reminder for the next due time; a check-in has one report for each due " +
			"time, and a second is 409 CHECK_IN_REPORTED, whose body names the report in comment_id. A report that names in " +
			"due_at the due time it answers, as the report form gave it, is 409 CHECK_IN_DUE_MOVED where the check-in is due at " +
			"another time by then, and the body's due_at holds that one; a report without due_at counts for the due time " +
			"whatever it is. A paused check-in takes a " +
			"report. 400 INVALID_INPUT, naming each part, for an empty overall line, a task under way with neither a line nor a " +
			"blocked item, a doing with no item that says something while a task is under way, a blocked item with no " +
			"cause, and a line or a blocked item that names a task not every reader of the issue sees. A report names and " +
			"counts only the tasks that every reader of the issue sees by the steps route's rule. finished, doing and from_you are lists of short texts: one item stands after its label in the text, and two " +
			"or more stand as a list under it. Answers 201 with the comment, " +
			"whose check_in_report holds the check-in, the due time and the fields as its text reads back, and with " +
			"advice.check_in_report, what the report could say better. 409 CHECK_IN_REMOVED for a removed check-in, or one moved to " +
			"another thread, 409 ISSUE_CLOSED while its issue is closed. 404 CHECK_IN_NOT_FOUND for an id the issue does not have. " +
			"404 ISSUE_NOT_FOUND for an issue that does not exist or that the credential cannot read. An Idempotency-Key's " +
			"kept answer is given again only while the check-in names the session and the credential reads the issue.",
		Recovery: recovery,
		Resource: "reports", Kind: routing.KindCollection, Key: "{key}",
		Body: routing.RequestBody{Kind: routing.BodyJSON, Type: checkInReportInput{}},
		Shape: core.RouteShape{
			Status: http.StatusCreated, Response: core.CommentWriteResponse{}, Advice: displaymodel.WriteAdvice{},
			Refusals: []routing.StatusBody{
				{Status: http.StatusConflict, Body: checkInReportedBody{}},
				{Status: http.StatusConflict, Body: checkInDueMovedBody{}},
			},
		},
		Scope: routing.ScopeSession,
		Refusals: []apicode.Refusal{
			documentkit.IssueMissingRefusal,
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, checkInReportIDUnknownRefusal, checkInReportOtherSessionRefusal,
			checkInReportRemovedRefusal, core.IssueClosedRefusal, checkInReportedRefusal, checkInReportDueMovedRefusal, checkInReportFieldsRefusal,
		},
	}
})
