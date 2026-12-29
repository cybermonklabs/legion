package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

func documentRowOf(route core.ApiRoute) routing.ProjectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", holdsSegments(route.Pattern, "/artifacts/{id}"):
		return routing.ProjectPathArtifact
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return routing.ProjectPathMarkedDocument
	}
	return routing.ProjectPathNone
}

func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

func holdsHiddenDocuments(route core.ApiRoute) bool {
	return route.Sight == routing.SightUntilPrivate && documentRowOf(route) != routing.ProjectPathNone
}

// withinSeenDocument holds a route the sight gate admits every full member to while no statement
func (s *server) withinSeenDocument(route core.ApiRoute, handler http.HandlerFunc) http.HandlerFunc {
	if !holdsHiddenDocuments(route) {
		return handler
	}
	of := documentRowOf(route)
	resolve, _ := s.resolverOf(of)
	if hook := route.Hooks.DocumentOwner; hook != nil {
		resolve = hookResolver(hook)
	}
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
	return markedByID(handler, missing)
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

type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}

func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, judged := r.Context().Value(documentSocketReaderKey{}).(documentSocketReader)
		if !judged {
			core.WriteError(w, r, apicode.DocSocketCredentialRefused, core.DocSocketCredentialRefusal)
			return
		}
		if canonicalUUID(r.PathValue("room")) && !s.roomReadBy(r, reader.actor) {
			if !s.refusedBySocketCheck(w, r) {
				socket.RefuseHiddenDocument(w)
			}
			return
		}
		ctx := r.Context()
		actor := reader.actor
		if read, ok := ctx.Value(liveSocketReadKey{}).(core.LiveSocketRead); ok {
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
			ctx = withSocketRequestReader(ctx, actor)
		}
		if s.refusedBySocketCheck(w, r) {
			return
		}
		reader.handOff.at = s.Clock().Now()
		close(reader.handOff.done)
		socket.ServeHTTP(w, r.WithContext(ctx))
	}
}

func (s *server) refusedBySocketCheck(w http.ResponseWriter, r *http.Request) bool {
	ended := socketCheckEndOf(r)
	if ended == nil {
		return false
	}
	s.WriteAuthenticationError(w, r, socketCheckRefusal(ended))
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

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.ViewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	return core.ViewerReads(viewer, project), nil
}

func (s *server) callerReadsIssue(ctx context.Context, caller model.Actor, key string) (bool, error) {
	project, _, err := core.IssueProject(asof.WithoutCut(ctx), s.Deps.Store.Pool, key)
	if err != nil || project == "" {
		return err == nil, err
	}
	return s.callerReads(ctx, caller, project)
}

const documentProjectsByID = `select id::text, project_key from public.artifacts where id = any($1::uuid[]) and project_key is not null`

func (s *server) hiddenDocuments(ctx context.Context, documents []string) (map[string]bool, error) {
	if len(documents) == 0 {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	rows, err := s.Deps.Store.Pool.Query(ctx, documentProjectsByID, documents)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the documents a request names: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Key, Project string }])
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	reads, err := s.RequestViewer(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, object := range projects {
		if !core.ViewerReads(reads, object.Project) {
			hidden[object.Key] = true
		}
	}
	return hidden, nil
}
