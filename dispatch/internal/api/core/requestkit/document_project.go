package requestkit

import (
	"context"

	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/access"
	"github.com/cybermonklabs/legion/dispatch/internal/accesslog"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"

	"github.com/cybermonklabs/legion/dispatch/internal/model"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
)

func ReadsDocumentByID(route core.ApiRoute, of routing.ProjectPath) bool {
	return of == routing.ProjectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
}

func (s *Server) MissingDocumentAnswer(route core.ApiRoute) http.HandlerFunc {
	code, message := apicode.ArtifactNotFound, "artifact not found"
	if route.IDs != nil && !route.IDs.NotFound.IsZero() {
		code = route.IDs.NotFound
	}
	if route.IDs != nil && route.IDs.NotFoundMessage != "" {
		message = route.IDs.NotFoundMessage
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.WriteHandlerError(w, r, core.Errorf(code, "%s", message))
	}
}

func (s *Server) RoomReadBy(w http.ResponseWriter, r *http.Request, reader model.Actor) bool {
	room := r.PathValue("room")
	reads, err := s.callerReadsRoom(r.Context(), reader, room)
	if err != nil && !accesslog.ClosedByClient(w, err) {
		s.Log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
	}
	return reads
}

func (s *Server) callerReadsRoom(ctx context.Context, caller model.Actor, room string) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	project, _, err := artifactProject(ctx, s.Deps.Store.Pool, room)
	if err != nil {
		return false, err
	}
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	if project != "" {
		return viewer.Reads(project), nil
	}
	if access.SeesEveryRow(viewer) {
		return true, nil
	}
	_, reads, err := core.ReadSightRow(ctx, s.Deps.Store.Pool, core.ProjectPathArtifact, core.StepPath{"id": room}, viewer)
	return reads, err
}
