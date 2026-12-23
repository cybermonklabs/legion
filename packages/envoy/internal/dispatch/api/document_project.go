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

// withinSeenDocument holds a route the sight gate admits every full member to while no statement
// holds its rows (sightUntilPrivate) and whose path names one document (documentRowOf) - a person's
// read state of a document and a mark of one - to the projects its caller reads
// (readsDocumentProjectOf). A document of a project the caller does not read now answers exactly as
// a document that does not exist - the status, every byte of the body and every header - by
// construction: the route, whose handler reads the document by the id its path names
// (readsDocumentByID), reaches its handler for a hidden document too, marked with that document's id
// (markedByID), and the handler's read of the document by its id answers the marked id as an id no
// document has (loadArtifactRowByID), so every refusal the handler makes before that read, of the
// credential, the body or the input, is the one a missing id gets, and the 404 is the missing id's
// own. Every other route whose path names a document is sightPath on that document's row, where the
// gate is the document's one rule and answers a hidden document and a missing one alike before any
// key is claimed or any body decoded; the census of every route that names a document
// (documentCheckFaults) holds the table to that.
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
// (readsDocumentByID), the handler, with the request marked, or where the mark cannot read the
// path's {id}, the answer of a document that does not exist, so the check fails closed (markedByID);
// for any other, the answer of a document that does not exist (missingDocumentAnswer).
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

// missingDocumentAnswer writes what route answers a document that does not exist, named by its id
// or as a mark's target, the paths withinSeenDocument holds: the 404 the route gives an id that
// names none (idRoute.NotFound, else ARTIFACT_NOT_FOUND), in the route's own words where it
// declares them (idRoute.NotFoundMessage). The answer is chosen from the route's facts at mount,
// so the closure holds no apiRoute.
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

// seenDocumentSocket holds the document socket to the rule withinSeenDocument holds the document
// routes to, for the credential that admitted the socket: the person a sign-in names, read as that
// person's browser, or a broker-issued token's caller as the upgrade decided it, with the token's
// credential and its list (documentSocketReaderKey, which the credential rule and the token's
// caller (decideDocumentSocketCaller) put on the request beside the caller they hand the
// service). It asks whether that credential reads the room's document (roomReadBy). A room it
// reads is handed to the service, which takes the caller handed on the request and reads no
// credential of its own; one it does not read is refused as the service refuses a room no
// document has (docs.Service.RefuseHiddenDocument), so the access log names the same caller for
// both refusals. A room the service refuses by its spelling (no id as Dispatch writes it) goes on
// to the service, which refuses it before it reads anything. A request that reaches this with no
// credential judged, which the mounted chain never sends, is refused as a credential the socket
// does not admit, so the service opens no socket the check did not judge. What that credential
// sees was resolved by the sight gate in front of this (documentSocketViewer) and is carried on
// the request. If it expires while the room guard runs, admission reads as the renewed viewer.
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
		_, _, _ = artifactProject(r.Context(), s.deps.Store.Pool, r.PathValue("room"))
		ctx := r.Context()
		if read, ok := ctx.Value(liveSocketReadKey{}).(liveSocketRead); ok {
			reader.Viewer = read.viewer
			if read.epoch != s.socketAccess.Epoch() {
				viewer, err := s.viewerOf(ctx, reader)
				if err != nil {
					s.log().Error("dispatch: renew the document socket's reader before admission", "error", err)
					socket.RefuseHiddenDocument(w)
					return
				}
				reader.Viewer = &viewer
			}
			ctx = model.WithSocketReader(ctx, reader)
		} else {
			ctx = withSocketRequestReader(ctx, reader)
		}
		socket.ServeHTTP(w, r.WithContext(ctx))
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
