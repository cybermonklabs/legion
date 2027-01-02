package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activitytimeline"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/sessions/{id}/activity", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightFilteredForAPI, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "Read one session's activity inside a window, through the issues of one project that the caller reads. " +
			"project, from and to are required, and to is at most 7 days after from; cut, when given, is the instant " +
			"every figure is read through and must not be after the request. " +
			"An issue of the project reaches the session when Dispatch's record ties the session to it (the session " +
			"wrote on it before the window's end, holds its claim at the cut and did not first write on it after the " +
			"window's end, or held one of its roles inside the window) or one of the " +
			"session's spans in the window names it. A past holder of a role is known from the issue's changes of " +
			"its role holders, which name one session for each role, so a second session of one role that has " +
			"since given it up is not. Every figure of work comes from the session's spans, which the store keeps once each step has ended: " +
			"last_step is the newest step that ended, never one that still runs. spans_unknown is set, with every " +
			"figure of work null or empty, where the spans could not be read, the deployment reads none, or the " +
			"store gives no span of the session in the window (no_spans): the session may have none there, or the " +
			"store may not show it. A subagent's parent is the session of the span its " +
			"first span names as its parent; subagents lists every session below this one, each with its parent. " +
			"A session the caller may not know by name is read as if it did not exist: it is no parent and no " +
			"subagent, and its spans place no other session. " +
			"events are the events of the project's issues that the session wrote, newest first. " +
			"404 PROJECT_NOT_FOUND for a project the caller does not read, also where the caller loses it during the " +
			"read; 404 NOT_FOUND, in the same words, for a session that does not exist, one of another project, one " +
			"no issue the caller reads reaches and one the caller may not know by name.",
		Handler:  (&server{Server: s}).getSessionActivityV2,
		Resource: "sessions", Kind: core.KindItemForAPI, Key: "{id}",
		IDs:   &routing.IDRoute{Reason: "a session id, which the reader looks up whole in Dispatch's record and the store's spans"},
		Query: SessionActivityQuery{},
		Shape: core.RouteShape{Status: http.StatusOK, Response: activitytimeline.SessionDetail{},
			NoETag: "Each answer carries observed_at, the request's own clock, and reads the spans stored by then, so two reads a moment apart differ with nothing written between them.",
			Also:   []routing.StatusBody{{Status: http.StatusNotFound}}},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal,
			core.ValueInvalidRefusal,
			{Condition: apicode.ProjectMissing, Code: apicode.ProjectNotFound},
			{Condition: apicode.ThingMissing, Code: apicode.NotFound},
		},
	}
})
