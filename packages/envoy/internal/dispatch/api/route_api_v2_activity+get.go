package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/activity", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightFiltered, OnRequestPool: true,
		Read: core.ReadNoHistory,
		Description: "The activity of one project in a window, a row for each issue of the scope. project names the " +
			"project, by the grouping: issue or experiment. This server holds three readers: by=issue with state=open, " +
			"by=issue with view=hours, and by=experiment while the server's setting DISPATCH_ACTIVITY_EXPERIMENTS is on. " +
			"Every other combination of by, state and view that Dispatch knows, and by=experiment while the setting is " +
			"off, is 404 NOT_FOUND and reads nothing; a value that is no value of its member is 400 INVALID_INPUT naming " +
			"that member. from and to are RFC 3339 " +
			"times, both required: the window is half-open, from included and to excluded, from before to and at most " +
			activity.MaxWindowText + " long, and a window that breaks one of these is 400 INVALID_INPUT naming the member. " +
			"root=<issue key> takes as the scope the issue itself and the issues that are in its tree now, also for a " +
			"window in the past, and no root every issue of the project. state and view each select the rows, and a request names at most one of the two. " +
			"A project the caller does not read is 404 PROJECT_NOT_FOUND, also when the caller stops reading it during " +
			"the read, with no row of it; a root that is no issue of the project, or one the caller may not see, is " +
			"404 ISSUE_NOT_FOUND with the same words. " +
			"state=open answers every open issue of the scope, each in the first group it fits, in this order: " +
			"late (its due date passed), person (an open ask whose turn is a person's), blocked (a blocker that is " +
			"not done, in a project the caller reads; a blocker in another project is no blocker of the row, and " +
			"nothing in the answer names or counts it), moving (a record on the issue, on a pull request credited to " +
			"it, or of an agent session that holds its claim or one of its roles within " +
			fmt.Sprintf("%g hours", activity.MovingWithin.Hours()) + " of the cut, unless it is close), close (every " +
			"child issue done, or in testing, review or retro), still (in progress or claimed) and not_started; then " +
			"finished, each issue whose status changed to done in the window. The cut is the earlier of to and the " +
			"request's clock. Each row's open gives its group, its state in a few words with their tone, when it last " +
			"moved, its due date, its open questions for a person and its blockers. The answer's open gives the cut, " +
			"the root, the issues below the root and how many are done, the counts of the scope and of each group, " +
			"the not-started issues by status, the facts the records lack and a digest of the whole list and its " +
			"counts before limit and offset, which leaves out the cut, so every page of one unchanged list has the " +
			"same digest. Every figure of state=open comes from Dispatch's own records. " +
			"view=hours answers the chart: the answer's hours names the whole UTC hours the window touches, from the " +
			"hour that holds from to the hour that holds the cut, and each row's hours gives the agents at work at once " +
			"in each of those hours (the work time, model and tool_work, of the issue's agent sessions in the hour " +
			"over the hour, the hour that holds the request's clock over its part before the clock), their peak, the " +
			"agent hours, the same per hour and in hours for the waiting part (message_wait, parked, poll_loop) and " +
			"the unknown part (unknown_tool_kind, unknown_async, unknown_input and any state the reader does not " +
			"name), which a page draws as its own band and never counts as work; stalled, interrupted, " +
			"outside_classifier and no_spans count in no part; the end of the last hour with work, the agents at work " +
			"now (with work time in the hours that touch the last " +
			fmt.Sprintf("%g hours", activity.HoursNowSpan.Hours()) + " before the cut; waiting or unknown time alone is not work) by role, and the merges, closes " +
			"and asks of the issue in the window as marks. hours.scope gives the same agent figures for the whole " +
			"scope, each session counted once, with the agent hours of each role. The agent figures come from the " +
			"event store. A session counts on an issue through a span tie of the store, or through a claim of the " +
			"issue that Dispatch's records show the session held: Dispatch passes the claims of the scope's issues " +
			"with their periods, and a claim counts only the part of each hour inside it. Each (issue, session, hour) " +
			"and each (session, hour) of the scope counts once however many ties and claims cover it, in proportion " +
			"to the part of the hour they cover together. One store read passes at most " +
			fmt.Sprintf("%d", activity.MaxClaimsPerRead) + " claims; a part of the window with more is read again in " +
			"halves like a part the store refuses for its size, never with a part of its claims, and one hour with " +
			"more is named in hours.missing_hours. An issue with no agent data there has each of them null beside the reason no_agent_data, " +
			"and a private project, a store the deployment lacks or a store that refused a read makes every one " +
			"null beside its reason; a store that refused a read (such as a store that lacks the view), or gave no " +
			"hour of the chart, also names every hour of the chart in hours.missing_hours. A part of the window whose answer passes the store's limit on result rows is " +
			"read again in halves, down to one hour, with at most 48 store reads in all, the newest hours first; an " +
			"hour the store does not give is null in each agents list and named in hours.missing_hours, now is null " +
			"when such an hour touches its span, last_work_at when one comes after it, an issue with no hour row in " +
			"the hours read has the reason hours_missing instead of no_agent_data, and the other figures count the " +
			"hours the store gave. A page draws a gap at each hour of hours.missing_hours, never a 0, and beside each figure " +
			"that leaves those hours out says how many hours are missing. hours.coverage is always listed_sessions, " +
			"whatever the scope, the reader or the data, and a page shows it as \"not all agents are counted\". " +
			"view=hours lists each open issue of the scope and each issue with agent data in the window, the most " +
			"agent hours first. " +
			"by=experiment lists each experiment label (experiment:<id>) that an issue of the project carries, a row " +
			"for each with its issues; label, include and change_at go with by=experiment alone. label=experiment:<id>, " +
			"once or twice with two labels, selects those experiments, and a label no issue of the project carries is " +
			"404 NOT_FOUND. include=numbers, with a label, adds each experiment's numbers in the window: merged pull " +
			"requests, cost, agent time by role and part, tool time and the hourly rows, and the comparison of the two " +
			"experiments, or with change_at, the exact middle of the window and one label, of the window's halves; a " +
			"comparison window is at most 168 hours. The agent figures come from the event store, and a figure it " +
			"cannot give, for a private project, a store that refuses, a session the viewer may not see or a window " +
			"before the store's complete rows, is null beside the reason. include=sessions is 404 NOT_FOUND. " +
			"limit 1 to 200 (default 50) and offset page the rows in the page's order; total counts every row of the " +
			"scope, and is null beside total_unknown when an issue may be missing: with view=hours, when the scope " +
			"holds a done issue that is not listed while any hour is named in hours.missing_hours (its agent data may " +
			"lie only in that hour) or while no agent figure is known (not_configured, private_project or " +
			"store_refused).",
		Handler:  (&server{Server: s}).readActivity,
		Query:    activityQuery{},
		List:     routing.ListBounds{Default: routing.DefaultListLimit, Max: routing.MaxListLimit},
		Resource: "activity", Kind: routing.KindReport,
		Shape: core.RouteShape{
			Status: http.StatusOK, Response: activity.Page[activity.IssueRow]{},
			NoETag: "Each answer reads its rows as of the request's own clock, so two reads a moment apart differ " +
				"with nothing written between them.",
		},
		Refusals: core.ListRefusals(core.ValueInvalidRefusal, core.ProjectMissingRefusal, documentkit.IssueMissingRefusal,
			apicode.Refusal{Condition: apicode.ThingMissing, Code: apicode.NotFound}),
	}
})
