package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/sessions/{host_ref}/{id}/activity", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI,
		Read:  core.ReadNoHistory,
		Description: "Read one session's activity inside a window, through the issues of one project that the caller reads. " +
			"The path names the session by host_ref and id together, since an id alone can name sessions of two host " +
			"references; host_ref is an opaque, stable string that names no machine, and a page carries it only to address " +
			"the session again. " +
			"project, from and to are required, and to is at most 7 days after from. " +
			"The session is read when a link of an issue of the project ties it, or when a stage visit of such an issue " +
			"names it; reach says which. " +
			"include names the parts to read: tool_calls, intervals, compactions and transcript. A part the query does not " +
			"name is null, and every figure the store cannot prove carries null beside an unknown that says why, never 0. " +
			"The views give the sessions this reader may show. " +
			"transcript is the only part that holds content: it holds at most limit entries, 1 to 200 and 50 by default, " +
			"and transcript_next is the after of the next page. " +
			"404 PROJECT_NOT_FOUND for a project the caller does not read, also where the caller loses it during the read; " +
			"404 NOT_FOUND, in the same words, for a session that does not exist, one of another project, one the caller " +
			"reaches through no issue it reads, and one the views do not give.",
		Handler:  (&server{Server: s}).getSessionActivityV2,
		Resource: "sessions", Kind: core.KindItemForAPI, Key: "{id}",
		Query: SessionActivityQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: activitytimeline.SessionDetail{}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			{Condition: apicode.ActivityWindowInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.ActivityCursorInvalid, Code: apicode.InvalidQuery},
			{Condition: apicode.ActivityLimitInvalid, Code: apicode.InvalidLimit},
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ActivitySessionMissing, Code: apicode.NotFound},
			{Condition: apicode.ActivityStoreUnreadable, Code: apicode.ActivityStoreUnavailable},
		},
	}
})
