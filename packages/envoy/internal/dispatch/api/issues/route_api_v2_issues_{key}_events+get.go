package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		OwnerRules: []store.OwnerRule{store.OwnerReadsOwnLog, store.OwnerReadsAskOpenings, store.OwnerCountsAskMentions, store.OwnerReadsPostMarks},
		Read:       s.DeclaredRead("GET /api/v1/issues/{key}/events"),
		Description: "Page an issue's event log. " + core.OwnerLogText + " For callers who are not limited members, the ETag covers the issue's event " +
			"sequence, the query, the caller and what decides the documents the page's texts resolve against. For a limited member the server recomputes the filtered page and tags the response bytes. " +
			"If-None-Match answers 304 on a match. An event's actor carries proven: true when the write's " +
			"credential proved it (a browser's person, a broker-issued token's session), and no proven when the request " +
			"only named it. " + core.EventDocumentsText + " 404 ISSUE_NOT_FOUND for an issue that does not exist." + issuekit.LimitedEventAudience + childEventFeedDescription + " exclude_types takes such a row under that type alone.",
		Handler:  (&Server{Server: s}).listIssueEventsV2,
		Resource: "events", Kind: routing.KindLog, Position: core.SeqPosition,
		Query:    core.OwnerEventsV2Query{},
		List:     routing.ListBounds{Default: core.MaxEventPage, Max: core.MaxEventPage},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ScopedEvent]{}},
		Refusals: core.ListRefusals(core.PositionRefusal, documentkit.IssueMissingRefusal, core.EventIDsPastCapRefusal, core.EventTypesInvalidRefusal),
	}
})
