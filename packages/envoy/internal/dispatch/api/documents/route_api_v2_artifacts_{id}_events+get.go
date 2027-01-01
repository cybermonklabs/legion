package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/events", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read:  s.DeclaredRead("GET /api/v1/artifacts/{id}/events"),
		Description: "Page a project document's event log. " + core.OwnerLogText + " " + core.EventDocumentsText +
			" 404 ARTIFACT_NOT_FOUND for a document that " +
			"does not exist; a document of an issue is 400 ARTIFACT_LINKED, its events being its issue's log, and a file of " +
			"an agent's conversation 400 ARTIFACT_AGENT_OWNED." + issuekit.LimitedEventAudience,
		Handler:  (&Server{Server: s}).listArtifactEventsV2,
		Resource: "events", Kind: routing.KindLog, Position: core.SeqPosition,
		Query:       core.OwnerEventsV2Query{},
		List:        routing.ListBounds{Default: core.MaxEventPage, Max: core.MaxEventPage},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[core.ScopedEvent]{}},
		IDs:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals:    core.ListRefusals(core.ProjectDocumentRefusals(core.PositionRefusal, core.EventIDsPastCapRefusal, core.EventTypesInvalidRefusal)...),
		RefusalForm: routing.RefusalProblem,
	}
})
