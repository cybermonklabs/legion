package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/events"), "At a cut the route pages only the events written at or before the cut, "+
			"total counts those, and the log's last seq is that of then. "+core.AsOfEventLogAtACut),
		Description: "Page a project document's event log. " + core.OwnerLogText + " " + core.EventDocumentsText +
			" 404 ARTIFACT_NOT_FOUND for a document that " +
			"does not exist; a document of an issue is 400 ARTIFACT_LINKED, its events being its issue's log, and a file of " +
			"an agent's conversation 400 ARTIFACT_AGENT_OWNED." + issuekit.LimitedEventAudience,
		Handler:  (&Server{Server: s}).listArtifactEventsV2,
		Resource: "events", Kind: routing.KindLog, Position: core.SeqPosition,
		Query:        artifactEventsV2Query{},
		List:         routing.ListBounds{Default: core.MaxEventPage, Max: core.MaxEventPage},
		Shape:        core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ScopedEvent]{}},
		IDs:          &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		AbsentFields: asof.EventLogFields("/items/*"),
		Refusals:     core.ListRefusals(core.ProjectDocumentRefusals(core.PositionRefusal, core.EventIDsPastCapRefusal, core.EventTypesInvalidRefusal)...),
	}
})
