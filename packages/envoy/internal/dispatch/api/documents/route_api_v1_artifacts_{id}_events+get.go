package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/events",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath,
	Description: "Page a document's event log as an issue's is paged (after, before, ids, order, limit, exclude_types); after and before are positions in its event sequence from 0 to 2147483647 (the largest the store holds), and any other is 400 INVALID_QUERY. exclude_types is at most 50 comma-separated event types the page leaves out before limit counts it; a blank exclude_types leaves out none, and an unknown type or an empty item in the list is 400 INVALID_QUERY." +
		" The event log is for a document that does not belong to an issue or to an agent conversation. " + core.EventDocumentsText + issuekit.LimitedEventAudience,
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listArtifactEvents(arg0, arg1)
	},
	Successor:     core.SuccessorIs(http.MethodGet, "/artifacts/{id}/events"),
	ID:            &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:          routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut. " + core.AsOfEventLogAtACut},
	OnRequestPool: true,
	OwnerRules:    []store.OwnerRule{store.OwnerReadsOwnLog, store.OwnerReadsAskOpenings, store.OwnerCountsAskMentions, store.OwnerReadsPostMarks},
	Shape:         core.RouteShape{Status: http.StatusOK, Response: []core.ScopedEvent{}, Params: core.EventListQuery{}},
	AbsentFields:  asof.EventLogFields(),
})
