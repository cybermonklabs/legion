package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/events"), "At a cut the route pages only the events written at or before the cut: total counts those the filters keep, "+
			"and an after above the log's last seq at the cut is 400 POSITION_INVALID. For callers from whom nothing is hidden, the ETag covers the cut and the answer's own bytes. "+
			core.AsOfEventLogAtACut+" An issue made after the cut is 404 ISSUE_NOT_FOUND."),
		Description: "Page an issue's event log. " + core.OwnerLogText + " For callers from whom nothing is hidden, the ETag covers the issue's event " +
			"sequence, the query, the caller and what decides the documents the page's texts resolve against. For every other caller the server recomputes the filtered page and tags the response bytes. " +
			"If-None-Match answers 304 on a match. An event's actor carries proven: true when the write's " +
			"credential proved it (a browser's person, a broker-issued token's session), and no proven when the request " +
			"only named it. " + core.EventDocumentsText + " 404 ISSUE_NOT_FOUND for an issue that does not exist." + issuekit.LimitedEventAudience + childEventFeedDescription + " exclude_types takes such a row under that type alone.",
		Handler:  (&Server{Server: s}).listIssueEventsV2,
		Resource: "events", Kind: routing.KindLog, Position: core.SeqPosition,
		Query:        issueEventsV2Query{},
		List:         routing.ListBounds{Default: core.MaxEventPage, Max: core.MaxEventPage},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ScopedEvent]{}},
		AbsentFields: asof.EventLogFields("/items/*"),
		Refusals:     core.ListRefusals(core.PositionRefusal, documentkit.IssueMissingRefusal, core.EventIDsPastCapRefusal, core.EventTypesInvalidRefusal),
	}
})
