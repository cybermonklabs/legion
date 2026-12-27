package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func documentRowOf(route apiRoute) projectPath {
	switch {
	case route.IDs != nil && route.IDs.Kind == "artifact", holdsSegments(route.Pattern, "/artifacts/{id}"):
		return projectPathArtifact
	case holdsSegments(route.Pattern, "/marks/{kind}/{id}"):
		return projectPathMarkedDocument
	}
	return projectPathNone
}

func holdsSegments(pattern, part string) bool {
	return strings.Contains(pattern+"/", part+"/")
}

// withinSeenDocument holds a route the sight gate admits every full member to while no statement
func (s *server) withinSeenDocument(route apiRoute, handler http.HandlerFunc) http.HandlerFunc {
	of := documentRowOf(route)
	if route.Sight != sightUntilPrivate || of == projectPathNone {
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
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route)
	if !readsDocumentByID(route, of) {
		return missing
	}
	return markedByID(handler, missing)
}

func readsDocumentByID(route apiRoute, of projectPath) bool {
	return of == projectPathMarkedDocument || of == projectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
}

// or as a mark's target, the paths withinSeenDocument holds: the 404 the route gives an id that
func (s *server) missingDocumentAnswer(route apiRoute) http.HandlerFunc {
	code, message := apicode.ArtifactNotFound, "artifact not found"
	if route.IDs != nil && !route.IDs.NotFound.IsZero() {
		code = route.IDs.NotFound
	}
	if route.IDs != nil && route.IDs.NotFoundMessage != "" {
		message = route.IDs.NotFoundMessage
	}
	return func(w http.ResponseWriter, r *http.Request) {
		s.writeHandlerError(w, r, errorf(code, "%s", message))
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
			writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
			return
		}
<<<<<<< 05a4f6ee
		if !canonicalUUID(r.PathValue("room")) {
			socket.ServeHTTP(w, r)
			return
		}
		if !s.roomReadBy(r, reader.actor) {
			socket.RefuseHiddenDocument(w)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		if canonicalUUID(r.PathValue("room")) && !s.roomReadBy(r, reader.actor) {
			socket.RefuseHiddenDocument(w)
=======
		if canonicalUUID(r.PathValue("room")) && !s.roomReadBy(r, reader.actor) {
			if !s.refusedBySocketCheck(w, r) {
				socket.RefuseHiddenDocument(w)
			}
>>>>>>> origin/legion/i19-e812
			return
		}
		ctx := r.Context()
		actor := reader.actor
		if read, ok := ctx.Value(liveSocketReadKey{}).(liveSocketRead); ok {
			actor.Viewer = read.viewer
			if read.epoch != s.socketAccess.Epoch() {
				viewer, err := s.resolveSocketViewer(ctx, actor)
				if err != nil {
					if s.refusedBySocketCheck(w, r) {
						return
					}
					s.log().Error("dispatch: renew the document socket's reader before admission", "error", err)
					socket.RefuseHiddenDocument(w)
					return
				}
				actor.Viewer = &viewer
			}
			ctx = model.WithSocketReader(ctx, actor)
		} else {
			ctx = withSocketRequestReader(ctx, actor)
		}
<<<<<<< 05a4f6ee
		allowed, err := s.documentRoomReads(ctx, reader, r.PathValue("room"))
		if err != nil || !allowed {
			if err != nil {
				s.log().Error("dispatch: verify the document socket's protected row before admission", "error", err)
			}
			socket.RefuseHiddenDocument(w)
			return
		}
		if record, held := ctx.Value(socketAdmissionKey{}).(*socketAdmissionRecord); held {
			record.admitted = admissionOf(pageCaller{caller: reader.actor})
			close(record.recorded)
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		if record, held := ctx.Value(socketAdmissionKey{}).(*socketAdmissionRecord); held {
			record.admitted = admissionOf(pageCaller{caller: reader.actor})
			close(record.recorded)
=======
		if s.refusedBySocketCheck(w, r) {
			return
>>>>>>> origin/legion/i19-e812
		}
<<<<<<< 05a4f6ee
		socket.ServeHTTP(&documentPrivacyWriter{
			ResponseWriter: w, server: s, reader: reader, room: r.PathValue("room"), ctx: ctx,
		}, r.WithContext(ctx))
||||||| d853902591c6066fe414bd7f2036c97f2a665487
		socket.ServeHTTP(w, r.WithContext(ctx))
=======
		reader.handOff.at = s.clock().Now()
		close(reader.handOff.done)
		socket.ServeHTTP(w, r.WithContext(ctx))
>>>>>>> origin/legion/i19-e812
	}
}

func (s *server) refusedBySocketCheck(w http.ResponseWriter, r *http.Request) bool {
	ended := socketCheckEndOf(r)
	if ended == nil {
		return false
	}
	s.writeAuthenticationError(w, r, socketCheckRefusal(ended))
	return true
}

func (s *server) roomReadBy(r *http.Request, reader model.Actor) bool {
	room := r.PathValue("room")
	project, _, found, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
	if err == nil && (!found || project == "") {
		return found
	}
	if err == nil {
		var reads bool
		if reads, err = s.callerReads(r.Context(), reader, project); err == nil {
			return reads
		}
	}
	s.log().Error("dispatch: read the project of a document socket's room", "room", room, "error", err)
	return false
}

func canonicalUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id.String() == value
}

func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.viewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	return viewerReads(viewer, project), nil
}

func (s *server) callerReadsIssue(ctx context.Context, caller model.Actor, key string) (bool, error) {
	project, _, found, err := issueProject(asof.WithoutCut(ctx), s.deps.Store.Pool, key)
	if err != nil || !found {
		return false, err
	}
	return s.callerReads(ctx, caller, project)
}

func (s *server) unreadAsMissing(ctx context.Context, caller model.Actor, project string, err error) error {
	if err != nil || project == "" {
		return err
	}
	reads, err := s.callerReads(ctx, caller, project)
	if err == nil && !reads {
		return pgx.ErrNoRows
	}
	return err
}

func documentAddressOf(ref text.Ref) (string, bool) {
	switch {
	case ref.Kind == "artifact":
		return text.TargetID(ref), true
	case ref.Kind == "block" && ref.Item == "":
		document := ref
		document.Kind, document.Block, document.Pin = "artifact", "", 0
		return text.TargetID(document), true
	}
	return "", false
}

const (
	documentProjectsByAddress = `select ref_key from public.artifacts where ref_key = any($1::text[])`
	documentProjectsByID      = `select id::text from public.artifacts where id = any($1::uuid[])`
)

func (s *server) hiddenDocumentRefs(ctx context.Context, references []text.Ref) ([]bool, error) {
	addresses := make([]string, 0, len(references))
	for _, ref := range references {
		if address, named := documentAddressOf(ref); named {
			addresses = append(addresses, address)
		}
	}
	hiddenAt, err := s.hiddenFromCaller(ctx, documentProjectsByAddress, addresses)
	if err != nil || len(hiddenAt) == 0 {
		return nil, err
	}
	hidden := make([]bool, len(references))
	for index, ref := range references {
		address, named := documentAddressOf(ref)
		hidden[index] = named && hiddenAt[address]
	}
	return hidden, nil
}

func (s *server) hiddenFromCaller(ctx context.Context, statement string, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil || viewerSeesEveryRow(viewer) {
		return nil, err
	}
	ctx = asof.WithoutCut(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, statement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the objects a request names: %w", err)
	}
	visible, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, key := range keys {
		if !slices.Contains(visible, key) {
			hidden[key] = true
		}
	}
	return hidden, nil
}
