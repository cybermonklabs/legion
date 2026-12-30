package api

import (
	"context"

	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveDocuments "github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func documentRowOf(route core.ApiRoute) routing.ProjectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", apiaccess.HoldsSegments(route.Pattern, "/artifacts/{id}"):
		return routing.ProjectPathArtifact
	case apiaccess.HoldsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return routing.ProjectPathMarkedDocument
	}
	return routing.ProjectPathNone
}

// withinSeenDocument holds a route the sight gate admits every full member to while no statement
func (s *server) withinSeenDocument(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentRowOf(route)
	if route.Sight != routing.SightUntilPrivate || of == routing.ProjectPathNone {
		return handler
	}
	resolve, _ := s.resolverOf(of)
	hidden := s.hiddenDocumentAnswer(route, of, handler)
	return func(w http.ResponseWriter, r *http.Request) {
		if r, ok := s.readsDocumentProjectOf(w, r, resolve, hidden); ok {
			handler(w, r)
		}
	}
}

// hiddenDocumentAnswer is what route answers a request withinSeenDocument finds naming a document
func (s *server) hiddenDocumentAnswer(route core.ApiRoute, of routing.ProjectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route)
	if !readsDocumentByID(route, of) {
		return missing
	}
	return apiaccess.MarkedByID(handler, missing)
}

func readsDocumentByID(route core.ApiRoute, of routing.ProjectPath) bool {
	return of == routing.ProjectPathMarkedDocument || of == routing.ProjectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
}

// or as a mark's target, the paths withinSeenDocument holds: the 404 the route gives an id that
func (s *server) missingDocumentAnswer(route core.ApiRoute) http.HandlerFunc {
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

func (s *server) seenDocumentSocket(socket apiMoveDocuments.DocumentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, judged := r.Context().Value(apiMoveDocuments.DocumentSocketReaderKey{}).(apiMoveDocuments.DocumentSocketReader)
		if !judged {
			core.WriteError(w, r, apicode.DocSocketCredentialRefused, core.DocSocketCredentialRefusal)
			return
		}
		if apiform.CanonicalUUID(r.PathValue("room")) && !s.roomReadBy(r, reader.Actor) {
			if !s.refusedBySocketCheck(w, r) {
				socket.RefuseHiddenDocument(w)
			}
			return
		}
		ctx := r.Context()
		actor := reader.Actor
		if read, ok := ctx.Value(apiaccess.LiveSocketReadKey{}).(core.LiveSocketRead); ok {
			actor.Viewer = read.Viewer
			if read.Epoch != s.SocketAccess.Epoch() {
				viewer, err := s.ViewerOf(ctx, actor)
				if err != nil {
					if s.refusedBySocketCheck(w, r) {
						return
					}
					s.Log().Error("dispatch: renew the document socket's reader before admission", "error", err)
					socket.RefuseHiddenDocument(w)
					return
				}
				actor.Viewer = &viewer
			}
			ctx = model.WithSocketReader(ctx, actor)
		} else {
			ctx = apiaccess.WithSocketRequestReader(ctx, actor)
		}
		if s.refusedBySocketCheck(w, r) {
			return
		}
		reader.HandOff.At = s.Clock().Now()
		close(reader.HandOff.Done)
		socket.ServeHTTP(w, r.WithContext(ctx))
	}
}

func (s *server) refusedBySocketCheck(w http.ResponseWriter, r *http.Request) bool {
	ended := apiaccess.SocketCheckEndOf(r)
	if ended == nil {
		return false
	}
	s.WriteAuthenticationError(w, r, apiaccess.SocketCheckRefusal(ended))
	return true
}

func (s *server) roomReadBy(r *http.Request, reader model.Actor) bool {
	room := r.PathValue("room")
	project, _, err := artifactProject(r.Context(), s.Deps.Store.Pool, room)
	if err == nil && project == "" {
		return true
	}
	if err == nil {
		var reads bool
		if reads, err = s.callerReads(r.Context(), reader, project); err == nil {
			return reads
		}
	}
	s.Log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
	return false
}

func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	return viewer.Reads(project), nil
}
