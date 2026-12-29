package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

var _ = declareRoute(routeDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/artifacts/{id}/events",
	Caller:  callerRule{Kind: callerSignedIn},
	Sight:   sightPath,
	Description: "Page a document's event log as an issue's is paged (after, before, ids, order, limit, exclude_types); after and before are positions in its event sequence from 0 to 2147483647 (the largest the store holds), and any other is 400 INVALID_QUERY. exclude_types is at most 50 comma-separated event types the page leaves out before limit counts it; a blank exclude_types leaves out none, and an unknown type or an empty item in the list is 400 INVALID_QUERY." +
		" The event log is for a document that does not belong to an issue or to an agent conversation. " + eventDocumentsText + limitedEventAudience,
	Handler:      (*server).listArtifactEvents,
	Successor:    successorIs(http.MethodGet, "/artifacts/{id}/events"),
	ID:           &idRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
	Read:         readEntry{Writes: readWritesNothing, AsOf: asOfAnswers, AtACut: "At a cut the route pages only the events written at or before the cut. " + asOfEventLogAtACut},
	Shape:        routeShape{Status: http.StatusOK, Response: []scopedEvent{}, Params: eventListQuery{}},
	AbsentFields: asof.EventLogFields(),
})
