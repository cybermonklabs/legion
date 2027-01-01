package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/check-in/reminders", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read the newest 200 reminders Dispatch recorded for the issue, including reminders of removed " +
			"check-ins and former threads. The list is oldest first and each reminder names its thread and gives " +
			"the prompt as text. Any reader of the issue may call it. 404 ISSUE_NOT_FOUND for an issue that does not " +
			"exist or that the caller may not read.",
		Handler:   (&server{Server: s}).getIssueCheckInReminders,
		Resource:  "reminders",
		Kind:      core.KindCollectionForAPI,
		Key:       "{key}",
		Shape:     core.RouteShape{Status: http.StatusOK, Response: issueCheckInRemindersView{}},
		NoCommand: "program-only:check-ins",
		Refusals:  []apicode.Refusal{core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal},
	}
})
