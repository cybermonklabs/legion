package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// documentRowOf is the one document a route's path names: by its id (projectPathArtifact), or as
// the target of a mark (projectPathMarkedDocument).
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

// withinSeenDocument holds a route whose path names one document (documentRowOf) and whose
// sight gate admits full members without holding the row (sightUntilPrivate). It answers a
// hidden document exactly as a missing one. A handler that reads by id receives the hidden id
// marked (markedByID), so its lookup finds no document and its earlier checks run as usual.
// The sight gate itself holds routes declared sightPath to the named row before the handler.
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
// of a project its caller does not read: for a route whose handler reads the document by its id
// (readsDocumentByID), the handler with the request marked (markedByID). If the path's {id}
// cannot be marked, or the handler does not read by id, it gives the route's missing answer.
func (s *server) hiddenDocumentAnswer(route apiRoute, of projectPath, handler http.HandlerFunc) http.HandlerFunc {
	missing := s.missingDocumentAnswer(route)
	if !readsDocumentByID(route, of) {
		return missing
	}
	return markedByID(handler, missing)
}

// readsDocumentByID is whether route's handler reads the document its path names, of, by the id
// the path names it by (loadArtifactRowByID): a route under /artifacts/{id} whose {id} is a stored
// artifact's (idRoute.Kind), and the mark of a document, which its handler holds to exist by its
// id (requireMarkTarget). A test hook's {id} that names a live room rather than a stored document
// (idRoute.Reason) is read by no such read.
func readsDocumentByID(route apiRoute, of projectPath) bool {
	return of == projectPathMarkedDocument || of == projectPathArtifact && route.IDs != nil && route.IDs.Kind == "artifact"
}

// missingDocumentAnswer is the route's 404 for a missing document or document mark, in the
// route's own words where it declares them. The closure holds only the answer, not the route.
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

// documentSocket is the document service as the document socket's chain hands it a socket
// (documentSocketHandler): ServeHTTP, which takes the caller the chain decided
// (docs.WithSocketCaller), and the refusal of a room whose project that caller does not read.
type documentSocket interface {
	ServeHTTP(http.ResponseWriter, *http.Request)
	RefuseHiddenDocument(http.ResponseWriter)
}

// seenDocumentSocket holds the room to the sight of the admitted browser or broker credential
// (documentSocketReaderKey). The upgrade carries that credential's viewer for the room check
// (roomReadBy); the document service reads no credential of its own. A hidden room is refused
// as a missing one, and an invalid room spelling is left to the service. No credential verdict
// means no upgrade.
func (s *server) seenDocumentSocket(socket documentSocket) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		reader, judged := r.Context().Value(documentSocketReaderKey{}).(model.Actor)
		if !judged {
			writeError(w, r, apicode.DocSocketCredentialRefused, docSocketCredentialRefusal)
			return
		}
		if canonicalUUID(r.PathValue("room")) && !s.roomReadBy(r, reader) {
			socket.RefuseHiddenDocument(w)
			return
		}
		socket.ServeHTTP(w, r)
	}
}

// roomReadBy is whether reader, a document socket's credential as seenDocumentSocket reads it,
// reads the project of the document r's room names (callerReads). A document of no project reads
// to everyone. A read that fails is logged and answered no, so the socket stays shut.
func (s *server) roomReadBy(r *http.Request, reader model.Actor) bool {
	room := r.PathValue("room")
	project, _, err := artifactProject(r.Context(), s.deps.Store.Pool, room)
	if err == nil && project == "" {
		return true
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

// callerReads answers whether caller, a request's credential as optionalActor resolves it, reads
// project now (viewerReads), its viewer read as viewerOf reads it (viewerAt): the one the sight
// gate resolved for the request where it carried one, so a request resolves its caller once, and
// today's, whatever cut the request reads at.
func (s *server) callerReads(ctx context.Context, caller model.Actor, project string) (bool, error) {
	viewer, err := s.viewerAt(ctx, caller)
	if err != nil {
		return false, err
	}
	return viewerReads(viewer, project), nil
}

func (s *server) callerReadsIssue(ctx context.Context, caller model.Actor, key string) (bool, error) {
	project, _, err := issueProject(asof.WithoutCut(ctx), s.deps.Store.Pool, key)
	if err != nil || project == "" {
		return err == nil, err
	}
	return s.callerReads(ctx, caller, project)
}

// unreadAsMissing is err, or pgx.ErrNoRows, the answer of a row that is not there, where err is nil
// and caller does not read project now (callerReads): for a read that found the row of an object of
// project, which an object of no project ("") is read by everyone.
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

// The statements hiddenFromCaller reads the projects of a request's documents by: by their address
// or by their id.
const (
	documentProjectsByAddress = `select ref_key, project_key from public.artifacts where ref_key = any($1::text[]) and project_key is not null`
	documentProjectsByID      = `select id::text, project_key from public.artifacts where id = any($1::uuid[]) and project_key is not null`
)

// hiddenDocumentRefs is, at the index of each of references, whether it names a document, or a
// block of one, that hiddenFromCaller answers hidden from the caller ctx carries; nil where none
// is.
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

// hiddenFromCaller is the documents of keys, read by statement (documentProjectsByAddress or
// documentProjectsByID), that belong to a project the caller does not read now (viewerReads), its
// projects the ones ctx carries (requestViewer). A key no document holds and a document of no
// project, a file of an agent's conversation, are not hidden. The documents are read in one
// statement, as they stand now (asof.WithoutCut), since nothing moves one between projects, and the
// caller's projects are read only where one of them belongs to a project.
func (s *server) hiddenFromCaller(ctx context.Context, statement string, keys []string) (map[string]bool, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	ctx = asof.WithoutCut(ctx)
	rows, err := s.deps.Store.Pool.Query(ctx, statement, keys)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the objects a request names: %w", err)
	}
	projects, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Key, Project string }])
	if err != nil || len(projects) == 0 {
		return nil, err
	}
	reads, err := s.requestViewer(ctx)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, object := range projects {
		if !viewerReads(reads, object.Project) {
			hidden[object.Key] = true
		}
	}
	return hidden, nil
}
