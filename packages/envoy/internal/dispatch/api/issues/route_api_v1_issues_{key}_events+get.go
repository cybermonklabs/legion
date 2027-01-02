package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:      http.MethodGet,
	Pattern:     "/api/v1/issues/{key}/events",
	Caller:      routing.Caller{Kind: routing.CallerSignedIn},
	Sight:       routing.SightPath,
	Description: "Page an issue's event log (after, before, ids, order, limit, exclude_types); after and before are positions in its event sequence from 0 to 2147483647 (the largest the store holds), and any other is 400 INVALID_QUERY. exclude_types is at most 50 comma-separated event types the page leaves out before limit counts it; it takes a row of type event.withheld under that type alone. A blank exclude_types leaves out none, and an unknown type or an empty item in the list is 400 INVALID_QUERY. For callers who are not limited members, the answer carries an ETag over the issue's event sequence, the paging query, the caller and what decides the documents the page's texts resolve against; If-None-Match answers 304. An event's actor carries proven: true when the write's credential proved it (a browser's person, a broker-issued token's session), and no proven when the request only named it. " + core.EventDocumentsText + issuekit.LimitedEventAudience + childEventFeedDescription,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listIssueEvents(arg0, arg1)
	},
	Successor:     core.SuccessorIs(http.MethodGet, "/issues/{key}/events"),
	Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut. For callers who are not limited members, the ETag covers the cut and the answer's own bytes. " + core.AsOfEventLogAtACut},
	OnRequestPool: true,
	OwnerRules:    []store.OwnerRule{store.OwnerReadsOwnLog, store.OwnerReadsAskOpenings, store.OwnerCountsAskMentions, store.OwnerReadsPostMarks},
	Shape:         core.RouteShape{Status: http.StatusOK, Response: []core.ScopedEvent{}, Params: core.EventListQuery{}},
	AbsentFields:  asof.EventLogFields(),
})
