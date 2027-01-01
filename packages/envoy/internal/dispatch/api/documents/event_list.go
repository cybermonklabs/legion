package documents

import (
	"net/http"

	"github.com/jackc/pgx/v5"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// ArtifactEventsEntry is the case of GET /api/v2/events for the events of one document of a project.
func ArtifactEventsEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/artifacts/{id}/event-list", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/artifacts/{id}/events"),
			"At a cut the route pages only the events written at or before the cut. "+core.AsOfEventLogAtACut),
		AbsentFields: asof.EventLogFields("/items/*"),
		Description: core.OwnerEventListText + "404 ARTIFACT_NOT_FOUND for a document that does not exist; a document of an issue is 400 ARTIFACT_LINKED, " +
			"its events being its issue's log, and a file of an agent's conversation 400 ARTIFACT_AGENT_OWNED." + issuekit.LimitedEventAudience,
		Handler:  (&Server{Server: s}).listArtifactEventList,
		Resource: "events", Kind: routing.KindLog, Position: core.EventIDPosition,
		Query:  core.OwnerEventListQuery{},
		List:   routing.ListBounds{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Orders: core.EventListOrders, OwnPage: core.EventListOwnPage,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.EventList{}},
		IDs:         &routing.IDRoute{Kind: "artifact", NotFound: apicode.ArtifactNotFound},
		Refusals:    core.OwnerEventListRefusals(core.ProjectDocumentRefusals()...),
		RefusalForm: routing.RefusalProblem,
	}
}

func (s *Server) listArtifactEventList(w http.ResponseWriter, r *http.Request) {
	var rows core.EventRows
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := apiaccess.SeenDocumentV2(r.Context(), tx, r)
		if err != nil {
			return err
		}
		r = r.WithContext(ctx)
		_, owner, err := s.DocumentOwnerFromRequest(ctx, tx, r, core.ReadsDeleted)
		if err != nil {
			return err
		}
		read, err := core.OwnerEventListReadOf(r)
		if err != nil {
			return err
		}
		rows, err = s.ReadOwnerEventRows(r, tx, owner, read)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	page, err := s.EventListOf(r, rows, texttrees.Wanted(r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if _, limited := core.RestrictedPersonViewer(r.Context()); limited {
		w.Header().Set("Cache-Control", "private, no-store")
	}
	core.WriteTreesJSON(w, r, page)
}
